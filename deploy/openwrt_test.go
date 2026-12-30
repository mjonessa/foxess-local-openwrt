package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// openwrtScripts are the OpenWrt port's shell files (deploy/openwrt).
var openwrtScripts = []string{
	"openwrt/installer-openwrt.sh", "openwrt/run.sh",
	"openwrt/foxess-local.init", "openwrt/foxess-gate.init", "openwrt/foxess-gate-early.init",
}

// TestOpenWrtScriptsParse: every OpenWrt script is valid POSIX sh (the
// router's shell is busybox ash; bash is only installed for the gate
// scripts) — checked with busybox when present, else sh.
func TestOpenWrtScriptsParse(t *testing.T) {
	shell := []string{"sh"}
	if p, err := exec.LookPath("busybox"); err == nil {
		shell = []string{p, "sh"}
	}
	for _, f := range openwrtScripts {
		args := append(append([]string{}, shell[1:]...), "-n", f)
		if out, err := exec.Command(shell[0], args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed files
			t.Errorf("%s: %v\n%s", f, err, out)
		}
	}
}

// TestOpenWrtInstallerInstallsWhatExists: every file the installer copies
// from deploy/ is in the repository.
func TestOpenWrtInstallerInstallsWhatExists(t *testing.T) {
	for _, f := range []string{
		"apply-gate.sh", "check-gate.sh", "upgrade-guard.sh", "gate.nft", "gate-revision",
		"openwrt/run.sh", "openwrt/foxess-local.capabilities.json",
		"openwrt/foxess-local.init", "openwrt/foxess-gate.init", "openwrt/foxess-gate-early.init",
		filepath.Join("..", "config.example.toml"),
	} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("installer-openwrt.sh needs %s: %v", f, err)
		}
	}
}

// TestOpenWrtPaths: the init scripts, launcher and installer agree on
// the paths the app reads (state on persistent storage, not /var).
func TestOpenWrtPaths(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile(f) //nolint:gosec // G304: fixed files
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	inst, run, app := read("openwrt/installer-openwrt.sh"), read("openwrt/run.sh"), read("openwrt/foxess-local.init")
	for name, s := range map[string]string{"installer": inst, "run.sh": run, "init": app} {
		if !strings.Contains(s, "/opt/foxess-local") {
			t.Errorf("%s does not use /opt/foxess-local", name)
		}
		if strings.Contains(s, "/var/lib/foxess-local") {
			t.Errorf("%s names /var/lib/foxess-local (RAM on OpenWrt)", name)
		}
	}
	if !strings.Contains(run, "upgrade-guard.sh") {
		t.Error("run.sh does not run the upgrade guard before the app")
	}
	if !strings.Contains(inst, "STATUS_DIR=/var/run/foxess-gate") {
		t.Error("the cron check does not write where the app reads on OpenWrt (/var/run/foxess-gate)")
	}
	// procd applies the capabilities file only through ujail: the app
	// must always run jailed or it lacks CAP_NET_ADMIN (found on the
	// first router install, 2026-12-15)
	if !strings.Contains(app, `[ "$JAIL" = 1 ] || procd_add_jail foxess-local`) {
		t.Error("the init script must always start the app through ujail (procd grants capabilities only there)")
	}
	// a router is also the inverter's DHCP server: the gate must let the
	// dongle's DHCP through, or its lease expires and it drops off the
	// network (found on the first router install, 2026-12-16)
	if nft := read("gate.nft"); !strings.Contains(nft, "ether saddr @INVERTER_MAC@ udp sport 68 udp dport 67") ||
		!strings.Contains(nft, "ip saddr @INVERTER_IP@ udp sport 68 udp dport 67") {
		t.Error("gate.nft must accept the inverter's DHCP to this machine (by MAC for discovers, by IP for renewals)")
	}
	if !strings.Contains(app, "respawn 3600 5 0") {
		t.Error("procd must never stop respawning: the upgrade guard counts failed starts")
	}
}

// TestOpenWrtInstallerFollowsUpstream: what installer.sh does on a new
// install and on a re-run, installer-openwrt.sh does too.
func TestOpenWrtInstallerFollowsUpstream(t *testing.T) {
	b, err := os.ReadFile("openwrt/installer-openwrt.sh")
	if err != nil {
		t.Fatal(err)
	}
	inst := string(b)
	// a re-run rewrites gate.env: the owner's opt-ins must survive it
	for _, k := range []string{"ALLOW_NTP", "ALLOW_DNS"} {
		if !strings.Contains(inst, `echo "`+k+`=$`+k+`"`) {
			t.Errorf("the installer drops %s from gate.env on a re-run", k)
		}
	}
	if !strings.Contains(inst, `print "public_read_only = false"`) {
		t.Error("a new install must need a token to read, as with installer.sh")
	}
	// without the stamp the app warns forever that the gate files are old
	if !strings.Contains(inst, `put "$DEPLOY/gate-revision" "$LIB/gate-revision" 0644`) {
		t.Error("the installer does not stamp the gate revision")
	}
	// a restart's stop leaves the inverter unfiltered for a moment
	if strings.Contains(inst, "/etc/init.d/foxess-gate restart") {
		t.Error("the installer must start (atomically re-apply) the gate, never restart it")
	}
}
