#!/bin/sh
# foxess-local installer for OpenWrt (procd, firewall4/nftables, apk or
# opkg). The OpenWrt counterpart of installer.sh, which needs systemd.
#
# Usage (as root on the router, from a checkout or a copy of deploy/):
#   sh deploy/openwrt/installer-openwrt.sh check
#   sh deploy/openwrt/installer-openwrt.sh install --inverter-ip 192.168.2.50 \
#       [--inverter-mac aa:bb:cc:dd:ee:ff] [--binary ./foxess-local_linux_arm64] \
#       [--forward-mode off|telemetry_only|full] [--gateway-ip 192.168.2.1] \
#       [--jail] [--no-conntrack] [--no-start]
#   sh deploy/openwrt/installer-openwrt.sh uninstall [--purge]
#
# What it does (each step idempotent; re-running keeps config, data and
# tokens):
#   - installs the packages the gate needs: bash, ip-full, kmod-nft-tproxy,
#     kmod-nft-socket, procd-ujail (capabilities), and conntrack unless
#     --no-conntrack
#   - creates the unprivileged foxess user
#   - puts the app's state in /opt/foxess-local (on OpenWrt /var is RAM)
#   - installs the gate scripts, the procd init scripts (app, gate,
#     boot-time drop), the capabilities file and a 5-minute cron check
#   - keeps every file it installs across sysupgrade (/etc/sysupgrade.conf)
#   - mints the first installer token (printed once)
set -eu

LIB=/usr/local/lib/foxess-local
ETC=/etc/foxess-local
STATE=/opt/foxess-local
CRON=/etc/crontabs/root
CRON_LINE="*/5 * * * * $LIB/apply-gate.sh configured 2>/dev/null && STATUS_DIR=/var/run/foxess-gate $LIB/check-gate.sh"
CAPS=/etc/capabilities/foxess-local.json

HERE="$(cd "$(dirname "$0")" && pwd)"
DEPLOY="$(cd "$HERE/.." && pwd)"
REPO="$(cd "$DEPLOY/.." && pwd)"

say() { printf '  %s\n' "$*"; }
die() { printf 'installer-openwrt: %s\n' "$*" >&2; exit 1; }

usage() {
	sed -n '5,13p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
}

CMD="${1:-}"
[ -n "$CMD" ] || usage
shift
INVERTER_IP="" INVERTER_MAC="" GATEWAY_IP="" BIN="" FORWARD_MODE="" JAIL=0 CONNTRACK=1 START=1 PURGE=0
while [ $# -gt 0 ]; do
	case "$1" in
	--inverter-ip) INVERTER_IP="${2:-}"; shift 2 ;;
	--inverter-mac) INVERTER_MAC="${2:-}"; shift 2 ;;
	--gateway-ip) GATEWAY_IP="${2:-}"; shift 2 ;;
	--binary) BIN="${2:-}"; shift 2 ;;
	--forward-mode) FORWARD_MODE="${2:-}"; shift 2 ;;
	--jail) JAIL=1; shift ;;
	--no-conntrack) CONNTRACK=0; shift ;;
	--no-start) START=0; shift ;;
	--purge) PURGE=1; shift ;;
	-h | --help) usage ;;
	*) die "unknown option: $1" ;;
	esac
done

# ---- package manager: apk (OpenWrt 25.12+) or opkg (24.10 and older) ----
pkg_installed() {
	if command -v apk >/dev/null 2>&1; then
		apk info -e "$1" >/dev/null 2>&1
	else
		opkg list-installed "$1" 2>/dev/null | grep -q "^$1 "
	fi
}
pkg_add() {
	if command -v apk >/dev/null 2>&1; then
		apk update >/dev/null && apk add "$@"
	else
		opkg update >/dev/null && opkg install "$@"
	fi
}

required_pkgs() {
	echo bash ip-full kmod-nft-tproxy kmod-nft-socket procd-ujail
	[ "$CONNTRACK" = 0 ] || echo conntrack
	command -v flock >/dev/null 2>&1 || echo flock
}

arch_suffix() {
	case "$(uname -m)" in
	aarch64) echo arm64 ;;
	armv7l | armv7*) echo armv7 ;;
	x86_64) echo amd64 ;;
	*) echo "" ;;
	esac
}

cmd_check() {
	bad=0
	echo "foxess-local OpenWrt requirements:"
	if [ -f /etc/openwrt_release ]; then
		# shellcheck disable=SC1091
		. /etc/openwrt_release
		say "ok    OpenWrt ${DISTRIB_RELEASE:-?} (${DISTRIB_TARGET:-?})"
	else
		say "FAIL  not OpenWrt (use installer.sh on a systemd machine)"; bad=1
	fi
	a="$(arch_suffix)"
	if [ -n "$a" ]; then say "ok    CPU $(uname -m) -> foxess-local_linux_$a"; else say "FAIL  unsupported CPU $(uname -m)"; bad=1; fi
	if command -v fw4 >/dev/null 2>&1 && command -v nft >/dev/null 2>&1; then
		say "ok    firewall4 / nftables"
	else
		say "FAIL  no firewall4/nftables (OpenWrt 22.03 or newer is needed; GL.iNet stock 21.02 firmware is too old)"; bad=1
	fi
	for p in $(required_pkgs); do
		if pkg_installed "$p"; then say "ok    $p"; else say "add   $p (install adds it)"; fi
	done
	[ "$(id -u)" = 0 ] || { say "FAIL  run as root"; bad=1; }
	if [ -e /var ] && [ "$(readlink /var 2>/dev/null)" != "" ]; then
		say "note  /var -> $(readlink /var): app state goes to $STATE instead"
	fi
	free_kb="$(df -k /overlay 2>/dev/null | awk 'NR==2 {print $4}')"
	[ -z "$free_kb" ] || say "ok    $((free_kb / 1024)) MB free on /overlay (needs ~300 MB with the 200 MB guard)"
	return "$bad"
}

# ---- the foxess user (OpenWrt has no useradd unless shadow-useradd) ----
ensure_user() {
	if grep -q '^foxess:' /etc/passwd; then
		return
	fi
	uid=200
	while cut -d: -f3 /etc/passwd | grep -qx "$uid" || cut -d: -f3 /etc/group | grep -qx "$uid"; do
		uid=$((uid + 1))
	done
	grep -q '^foxess:' /etc/group || echo "foxess:x:$uid:" >>/etc/group
	echo "foxess:x:$uid:$uid:foxess-local:$STATE:/bin/false" >>/etc/passwd
	[ ! -f /etc/shadow ] || grep -q '^foxess:' /etc/shadow || echo "foxess:*:0:0:99999:7:::" >>/etc/shadow
	say "created user foxess (uid $uid)"
}

lan_ip_for() {
	ip -4 route get "$1" 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | tail -1
}

# put SRC DST MODE: copy a root-owned file into place (busybox may have
# no install(1))
put() {
	cp "$1" "$2.tmp" && chmod "$3" "$2.tmp" && mv -f "$2.tmp" "$2"
}

# mkd DIR OWNER MODE
mkd() {
	mkdir -p "$1" && chown "$2" "$1" && chmod "$3" "$1"
}

add_line() { # FILE LINE: append once
	touch "$1"
	grep -qxF "$2" "$1" || echo "$2" >>"$1"
}

seed_config() {
	cfg="$ETC/config.toml"
	if [ -f "$cfg" ]; then
		say "kept $cfg"
		return
	fi
	src="$REPO/config.example.toml"
	[ -f "$src" ] || src="$DEPLOY/config.example.toml"
	[ -f "$src" ] || die "config.example.toml not found next to the deploy directory"
	mode="${FORWARD_MODE:-off}"
	case "$mode" in off | telemetry_only | full) ;; *) die "--forward-mode: off, telemetry_only or full (not $mode)" ;; esac
	# state_dir on persistent storage; the first commented forward mode
	# set; reading needs a token on a new install, as with installer.sh
	awk -v sd="$STATE" -v m="$mode" '
		!s && /^# state_dir = / { print "state_dir = \"" sd "\""; s = 1; next }
		!f && /^# mode = "off"$/ { print "mode = \"" m "\""; f = 1; next }
		!p && /^# public_read_only = true$/ { print "public_read_only = false"; p = 1; next }
		{ print }
		END { if (!s || !f || !p) exit 1 }' "$src" >"$cfg.tmp" || die "could not seed $cfg from $src"
	chown root:foxess "$cfg.tmp"
	chmod 0640 "$cfg.tmp"
	mv "$cfg.tmp" "$cfg"
	say "seeded $cfg (state in $STATE, cloud: $mode; reading needs a token)"
}

write_gate_env() {
	env="$ETC/gate.env"
	if [ -z "$INVERTER_IP" ] && [ -f "$env" ]; then
		INVERTER_IP="$(sed -n 's/^INVERTER_IP=//p' "$env" | tail -1)"
		[ -n "$INVERTER_MAC" ] || INVERTER_MAC="$(sed -n 's/^INVERTER_MAC=//p' "$env" | tail -1)"
		[ -n "$GATEWAY_IP" ] || GATEWAY_IP="$(sed -n 's/^GATEWAY_IP=//p' "$env" | tail -1)"
	fi
	[ -n "$INVERTER_IP" ] || die "--inverter-ip is required on the first install"
	echo "$INVERTER_IP" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}$' || die "--inverter-ip: not an IPv4 address: $INVERTER_IP"
	[ -z "$INVERTER_MAC" ] || echo "$INVERTER_MAC" | grep -Eq '^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$' || die "--inverter-mac: not a MAC address: $INVERTER_MAC"
	[ -n "$GATEWAY_IP" ] || GATEWAY_IP="$(lan_ip_for "$INVERTER_IP")"
	[ -n "$GATEWAY_IP" ] || die "cannot tell this router's address towards $INVERTER_IP: pass --gateway-ip"
	# opt-ins set by hand survive the rewrite below (default: off — the
	# inverter needs neither, and each is a way out of the gate)
	ALLOW_NTP="$(sed -n 's/^ALLOW_NTP=//p' "$env" 2>/dev/null | tail -1)"
	ALLOW_DNS="$(sed -n 's/^ALLOW_DNS=//p' "$env" 2>/dev/null | tail -1)"
	{
		echo "# foxess egress gate settings (installer-openwrt.sh)"
		echo "INVERTER_IP=$INVERTER_IP"
		echo "INVERTER_MAC=$INVERTER_MAC"
		echo "# pinned: the gate loads at boot before routes may be ready"
		echo "GATEWAY_IP=$GATEWAY_IP"
		echo "# 1 lets the inverter reach time servers / this router's resolver;"
		echo "# apply a change: /etc/init.d/foxess-gate reload"
		echo "ALLOW_NTP=$ALLOW_NTP"
		echo "ALLOW_DNS=$ALLOW_DNS"
	} >"$env.tmp"
	chmod 0644 "$env.tmp"
	mv "$env.tmp" "$env"
	say "gate: inverter $INVERTER_IP${INVERTER_MAC:+ / $INVERTER_MAC}, tproxy to $GATEWAY_IP"
}

# verify_binary: OpenWrt has no minisign package, so the signature is
# checked on the PC (INSTALL-OPENWRT.md). With SHA256SUMS next to the
# binary its checksum is checked here too, before it first runs.
verify_binary() {
	sums="$(dirname "$BIN")/SHA256SUMS"
	if [ ! -f "$sums" ]; then
		say "note  no SHA256SUMS next to $BIN: be sure you verified it on your PC"
		return
	fi
	sum="$(sha256sum "$BIN" | cut -d' ' -f1)"
	grep -qxF "$sum  foxess-local_linux_$(arch_suffix)" "$sums" ||
		die "$BIN does not match SHA256SUMS (foxess-local_linux_$(arch_suffix)): do not install it; download it again"
	say "checksum matches SHA256SUMS"
}

install_binary() {
	dst="$STATE/bin/foxess-local"
	if [ -z "$BIN" ]; then
		a="$(arch_suffix)"
		for c in "./foxess-local_linux_$a" "$REPO/foxess-local_linux_$a" "$REPO/foxess-local"; do
			[ -f "$c" ] && { BIN="$c"; break; }
		done
	fi
	if [ -z "$BIN" ]; then
		[ -x "$dst" ] || die "no binary: pass --binary foxess-local_linux_$(arch_suffix) (verify it with minisign first, see INSTALL.md)"
		# not run here: its own user can write it, so root must not
		say "kept $dst"
		return
	fi
	[ -f "$BIN" ] || die "--binary: $BIN not found"
	verify_binary
	chmod 0755 "$BIN"
	"$BIN" version >/dev/null 2>&1 || die "$BIN does not run on this CPU ($(uname -m))"
	mkd "$STATE/bin" foxess:foxess 0700
	[ ! -f "$dst" ] || cp -p "$dst" "$dst.prev"
	cp "$BIN" "$dst.tmp"
	chown foxess:foxess "$dst.tmp"
	chmod 0755 "$dst.tmp"
	mv "$dst.tmp" "$dst"
	say "installed $dst ($("$dst" version 2>/dev/null || echo '?'))"
}

cmd_install() {
	[ "$(id -u)" = 0 ] || die "run as root"
	[ -f /etc/openwrt_release ] || die "this is the OpenWrt installer; use installer.sh on a systemd machine"
	command -v fw4 >/dev/null 2>&1 || die "firewall4 (nftables) is required: OpenWrt 22.03 or newer"
	for f in apply-gate.sh check-gate.sh upgrade-guard.sh gate.nft gate-revision; do
		[ -f "$DEPLOY/$f" ] || die "missing $DEPLOY/$f (run from a checkout of the repository)"
	done
	echo "Installing foxess-local for OpenWrt"

	missing=""
	for p in $(required_pkgs); do pkg_installed "$p" || missing="$missing $p"; done
	if [ -n "$missing" ]; then
		say "adding packages:$missing"
		# shellcheck disable=SC2086
		pkg_add $missing >/dev/null || die "could not install:$missing"
	fi
	modprobe nft_tproxy 2>/dev/null || true
	modprobe nft_socket 2>/dev/null || true

	ensure_user
	for d in "$LIB" "$ETC" /etc/capabilities; do mkd "$d" root:root 0755; done
	mkd "$STATE" foxess:foxess 0700
	mkd "$STATE/bin" foxess:foxess 0700

	for f in apply-gate.sh check-gate.sh upgrade-guard.sh; do
		put "$DEPLOY/$f" "$LIB/$f" 0755
	done
	put "$HERE/run.sh" "$LIB/run.sh" 0755
	put "$DEPLOY/gate.nft" "$ETC/gate.nft" 0644
	# the revision of the gate files just written: the app asks for a
	# re-run of the installer when it expects a newer one
	put "$DEPLOY/gate-revision" "$LIB/gate-revision" 0644
	put "$HERE/foxess-local.capabilities.json" "$CAPS" 0644
	for s in foxess-local foxess-gate foxess-gate-early; do
		put "$HERE/$s.init" "/etc/init.d/$s" 0755
	done
	say "installed the gate scripts, init scripts and $CAPS"

	write_gate_env
	seed_config
	if [ "$JAIL" = 1 ]; then
		echo "JAIL=1" >"$ETC/openwrt.env"
		say "jail on: the app sees a read-only root and writes only $STATE"
	elif [ ! -f "$ETC/openwrt.env" ]; then
		echo "JAIL=0" >"$ETC/openwrt.env"
	fi
	install_binary

	add_line "$CRON" "$CRON_LINE"
	/etc/init.d/cron enable >/dev/null 2>&1 || true
	/etc/init.d/cron restart >/dev/null 2>&1 || true
	say "gate check every 5 minutes (root's crontab)"

	for p in "$STATE/" "$ETC/" "$LIB/" "$CAPS" /etc/init.d/foxess-local /etc/init.d/foxess-gate /etc/init.d/foxess-gate-early; do
		add_line /etc/sysupgrade.conf "$p"
	done
	say "kept across sysupgrade (packages are not: re-run this installer after a firmware upgrade)"

	TOKEN=""
	if [ ! -s "$STATE/tokens.json" ]; then
		/etc/init.d/foxess-local stop >/dev/null 2>&1 || true
		MINT="$("$STATE/bin/foxess-local" tokens create -config "$ETC/config.toml" -name installer -role installer 2>&1 || true)"
		TOKEN="$(echo "$MINT" | grep -Eo 'fl_[0-9a-f]+' | head -1 || true)"
		[ -n "$TOKEN" ] || die "could not create the first installer token:
$MINT"
	fi
	chown -R foxess:foxess "$STATE"

	for s in foxess-gate-early foxess-gate foxess-local; do
		/etc/init.d/$s enable
	done
	if [ "$START" = 1 ]; then
		# start, never restart: `up` replaces a running gate in one atomic
		# transaction; a restart's stop would leave the inverter unfiltered
		/etc/init.d/foxess-gate start
		"$LIB/apply-gate.sh" show >/dev/null || die "the gate did not come up: see logread -e foxess-gate"
		say "gate up"
		/etc/init.d/foxess-local restart
		sleep 3
		if wget -q -O /dev/null "http://127.0.0.1:18080/healthz" 2>/dev/null; then
			say "app answering on :18080"
		else
			say "app not answering yet: see logread -e foxess-local"
		fi
		STATUS_DIR=/var/run/foxess-gate "$LIB/check-gate.sh" || true
	fi

	echo
	echo "Done. Open http://$GATEWAY_IP:18080"
	if [ -n "$TOKEN" ]; then
		echo
		echo "Installer token (shown once, keep it in a password manager):"
		echo "  $TOKEN"
	fi
	echo
	echo "Next: give the inverter's dongle a fixed address ($INVERTER_IP) with this router"
	echo "as its gateway (a DHCP reservation does it), then power-cycle the dongle so its"
	echo "cloud connection starts afresh through the gate. Check: foxess-local doctor"
	echo "($STATE/bin/foxess-local doctor -config $ETC/config.toml)."
}

cmd_uninstall() {
	[ "$(id -u)" = 0 ] || die "run as root"
	for s in foxess-local foxess-gate foxess-gate-early; do
		if [ -x "/etc/init.d/$s" ]; then
			"/etc/init.d/$s" stop >/dev/null 2>&1 || true
			"/etc/init.d/$s" disable >/dev/null 2>&1 || true
			rm -f "/etc/init.d/$s"
		fi
	done
	[ ! -x "$LIB/apply-gate.sh" ] || "$LIB/apply-gate.sh" down || true
	if [ -f "$CRON" ]; then
		grep -vF "$LIB/check-gate.sh" "$CRON" >"$CRON.tmp" || true
		mv "$CRON.tmp" "$CRON"
		/etc/init.d/cron restart >/dev/null 2>&1 || true
	fi
	rm -rf "$LIB" "$CAPS"
	say "removed the gate, the services and the cron check"
	if [ "$PURGE" = 1 ]; then
		rm -rf "$STATE" "$ETC"
		sed -i '/^foxess:/d' /etc/passwd /etc/group
		[ ! -f /etc/shadow ] || sed -i '/^foxess:/d' /etc/shadow
		for p in "$STATE/" "$ETC/" "$LIB/" "$CAPS" /etc/init.d/foxess-local /etc/init.d/foxess-gate /etc/init.d/foxess-gate-early; do
			grep -vxF "$p" /etc/sysupgrade.conf >/etc/sysupgrade.conf.tmp || true
			mv /etc/sysupgrade.conf.tmp /etc/sysupgrade.conf
		done
		say "purged config, data, tokens and the foxess user"
	else
		say "kept $ETC and $STATE (--purge removes them)"
	fi
	echo "The router stays the inverter's gateway; with the gate gone its traffic is routed as normal."
}

case "$CMD" in
check) cmd_check ;;
install) cmd_install ;;
uninstall) cmd_uninstall ;;
*) usage ;;
esac
