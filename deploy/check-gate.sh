#!/usr/bin/env bash
# foxess gate rule-loss check — deploy/check-gate.sh (install:
# /usr/local/lib/foxess-local/check-gate.sh, run by
# foxess-gate-check.timer every 5 min, root) — DEF-003
#
# Live since stage 1a (2026-11-15; the 1a.0 inventory is done). The IPv6
# table is checked too when gate.env sets INVERTER_MAC (2026-11-17).
#
# The named risk: the gateway host reboots, the rules do not re-apply, the
# inverter's egress silently reverts to default-allow — it reaches the
# real cloud unfiltered with no signal to the local side.
#
# Two checks; a failure logs an ALERT-level
# "foxess-gate: RULE-LOSS <detail>" journal line (the DEF-001 hook) and
# re-applies the gate (apply-gate.sh up):
#   (a) the ruleset is live — the table exists and the fwmark routing
#       (rule + local route) exists;
#   (b) no inverter flow to a disallowed destination — conntrack scan:
#       dport 14431 (tproxied; conntrack shows the original tuple) is
#       allowed, and with ALLOW_NTP=1 / ALLOW_DNS=1 in gate.env 123 and
#       53 -> the local resolver; anything else is rule
#       loss or a new channel — either way, alert. (New channels that
#       get dropped never reach conntrack; they surface in the drop log,
#       reviewed from the journal.)
#
# The gate table missing while the boot-time drop (foxess_gate_boot) is
# still loaded is not rule loss: `up` never ran or failed, and the
# inverter is blocked — no cloud, but no data for the app either. It
# logs "foxess-gate: NOT-APPLIED <detail>", re-applies the gate, and is
# reported as result=not-applied (DEF-012: three power cuts were each
# reported as "the inverter was unfiltered").
#
# Each run leaves its result in $STATUS_DIR/status (default
# /run/foxess-gate/status, world-readable: ts=<unix>,
# result=ok|rule-loss|not-applied, detail=<the first problem>,
# reapply=ok|failed|<empty: not attempted>) — the app reads it to notify
# the owner and for its readiness check (F2). A failed repair is
# reapply=failed: the app never reports it as a recovery.
#
# Requires: nftables. Optional: the conntrack tool (conntrack /
# conntrack-tools package) — without it (b) is skipped and only (a)
# runs; a healthy gate still passes.
#
# (b) parses conntrack's one-line-per-flow rendering — lowercase
# `src=`/`dst=`/`dport=`, the original tuple first, then the reply tuple
# (verified on the gateway host 2026-11-17; TestGateCheckConntrackTuples carries
# the captured line). A different rendering would match zero flows and
# pass silently — re-check it on a new distribution.

set -uo pipefail

# INVERTER_IP: the environment, else /etc/foxess-local/gate.env (the
# installer seeds it from --inverter-ip). There is no default.
gate_env_value() {
    local f="${GATE_ENV:-/etc/foxess-local/gate.env}"
    [ -f "$f" ] && sed -n "s/^$1=//p" "$f" | tail -1
}
INVERTER_IP="${INVERTER_IP:-$(gate_env_value INVERTER_IP)}"
INVERTER_MAC="${INVERTER_MAC:-$(gate_env_value INVERTER_MAC)}"
if [ -z "$INVERTER_IP" ]; then
    echo "$(basename "$0"): INVERTER_IP is not set (add it to /etc/foxess-local/gate.env)" >&2
    exit 2
fi
ALLOW_DNS="${ALLOW_DNS:-$(gate_env_value ALLOW_DNS)}"
ALLOW_NTP="${ALLOW_NTP:-$(gate_env_value ALLOW_NTP)}"
TPROXY_PORT="${TPROXY_PORT:-14431}"
MARK=1
ROUTE_TABLE=100
RULE_PRIORITY=3000
TABLE="foxess_gate"
APPLY="${APPLY:-/usr/local/lib/foxess-local/apply-gate.sh}"
CONNTRACK="${CONNTRACK:-conntrack}"
GATEWAY_IP="${GATEWAY_IP:-$(ip -4 route get "$INVERTER_IP" 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | tail -1)}"

fail=0
first_problem=""
result=ok
reapply=""
STATUS_DIR="${STATUS_DIR:-/run/foxess-gate}"

# write_status leaves this run's result for the app (atomically: a
# temporary file renamed over the old one). A failure to write it never
# fails the check itself.
# shellcheck disable=SC2329 # invoked by the EXIT trap
write_status() {
    local tmp
    mkdir -p "$STATUS_DIR" 2>/dev/null && chmod 0755 "$STATUS_DIR" 2>/dev/null || return 0
    tmp="$(mktemp "$STATUS_DIR/.status.XXXXXX" 2>/dev/null)" || return 0
    if printf 'ts=%s\nresult=%s\ndetail=%s\nreapply=%s\n' "$(date +%s)" "$result" "${first_problem//$'\n'/ }" "$reapply" >"$tmp" &&
        chmod 0644 "$tmp" && mv -f "$tmp" "$STATUS_DIR/status"; then
        return 0
    fi
    rm -f "$tmp"
}
trap write_status EXIT

# reapply_gate MESSAGE: apply the gate; on failure log MESSAGE and
# record it (one failure in a run makes the run's repair a failure).
reapply_gate() {
    if "$APPLY" up; then
        [ "$reapply" = failed ] || reapply=ok
    else
        logger -p daemon.err -t foxess-gate "$1"
        reapply=failed
    fi
}

alert() {
    logger -p daemon.alert -t foxess-gate "RULE-LOSS: $*"
    fail=1
    result=rule-loss
    [ -n "$first_problem" ] || first_problem="$*"
    reapply_gate "RULE-LOSS: re-apply failed: $*"

}

# (a) ruleset live
if ! nft list table "ip $TABLE" >/dev/null 2>&1; then
    if nft list table ip foxess_gate_boot >/dev/null 2>&1; then
        # blocked, not unfiltered: the gate never replaced the boot drop
        first_problem="the gate was not applied: the boot-time drop is still in place (the inverter is blocked; no data reaches the app)"
        result=not-applied
        fail=1
        logger -p daemon.err -t foxess-gate "NOT-APPLIED: $first_problem"
        reapply_gate "NOT-APPLIED: re-apply failed"
        exit 1
    fi
    alert "table ip ${TABLE} missing"
    exit 1 # the rest is uncheckable until the re-apply lands
fi
if [ -n "$INVERTER_MAC" ] && ! nft list table ip6 foxess_gate6 >/dev/null 2>&1; then
	alert "table ip6 foxess_gate6 missing (the IPv6 drop for ${INVERTER_MAC})"
fi
# read each listing whole, then match: `ip … | grep -q` under pipefail
# reads a present rule as missing when grep's early exit SIGPIPEs ip
# (a false rule-loss; flakehunt, 2026-12-06)
rules="$(ip rule show)" || rules=""
if ! grep -q "^${RULE_PRIORITY}:.*from all fwmark 0x${MARK} lookup ${ROUTE_TABLE}" <<<"$rules"; then
    alert "fwmark routing rule missing (fwmark ${MARK} table ${ROUTE_TABLE})"
fi
routes="$(ip route show table "$ROUTE_TABLE" 2>/dev/null)" || routes=""
if ! grep -q '^local default dev lo' <<<"$routes"; then
    alert "local route missing in table ${ROUTE_TABLE}"
fi

# (b) no off-allowlist inverter flow
if ! command -v "$CONNTRACK" >/dev/null 2>&1; then
    # optional: the rules were checked above; only the flow scan needs it
    exit "$fail"
fi
# conntrack -L lines: "tcp 6 111 ESTABLISHED src=.. dst=.. sport=.. dport=..
# src=.. dst=.. sport=.. dport=.. [ASSURED] ..." — the original tuple,
# then the reply tuple; only the first names the inverter's destination
while IFS= read -r line; do
    # bash's =~ takes the leftmost match (the original tuple); no grep -P,
    # which busybox (OpenWrt) lacks
    dport="" dst=""
    [[ "$line" =~ dport=([0-9]+) ]] && dport="${BASH_REMATCH[1]}"
    [[ "$line" =~ dst=([0-9.]+) ]] && dst="${BASH_REMATCH[1]}"
    case "$dport" in
    "$TPROXY_PORT")
        continue
        ;;
    123)
        [[ "$ALLOW_NTP" != 1 ]] || continue
        alert "off-allowlist inverter flow: $line"
        ;;
    53)
        if [[ "$ALLOW_DNS" == 1 && "$dst" == "$GATEWAY_IP" ]]; then
            continue
        fi
        alert "off-allowlist inverter flow: $line"
        ;;
    67)
        # DHCP to this machine (gate.nft accepts it: a router is also the
        # inverter's DHCP server); a broadcast renewal reaches it too
        if [[ "$dst" == "$GATEWAY_IP" || "$dst" == 255.255.255.255 ]]; then
            continue
        fi
        alert "off-allowlist inverter flow: $line"
        ;;
    *)
        alert "off-allowlist inverter flow: $line"
        ;;
    esac
done < <("$CONNTRACK" -L 2>/dev/null | grep "src=${INVERTER_IP}" || true)

exit "$fail"
