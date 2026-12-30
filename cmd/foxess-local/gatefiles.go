package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"foxesslocal/deploy"
	"foxesslocal/internal/api"
	"foxesslocal/internal/platform"
)

// gateLibDir holds the gate scripts and the installer's stamp of their
// revision, gate-revision (deploy/gate-revision; root 0644).
const gateLibDir = "/usr/local/lib/foxess-local"

// gateFilesAnnounced is the store key naming the gate revision whose
// "re-run the installer" notice went out (once per revision, not again
// after a restart).
const gateFilesAnnounced = "notify.gate_files_announced"

// gateRevisionWhy says, per gate revision, what installations get by
// re-running the installer for it: the owner judges the re-run by it.
// TestGateRevisionWhy requires one for every revision.
var gateRevisionWhy = map[int]string{
	1: "the gate now loads at boot before the network has an address (older files failed there and cut the inverter off " +
		"for about 5 minutes after every power cut, DEF-012), and a re-run of the installer re-applies the gate at once",
	2: "the gate now drops connections other machines make straight to the inverter port, and the inverter's own DNS and " +
		"NTP, which it does not need (ALLOW_DNS=1 or ALLOW_NTP=1 in gate.env brings them back)",
}

// installedGateRevision reads the installer's stamp: 0 when it is
// missing or unreadable (every install from before the stamp existed).
func installedGateRevision(path string) int {
	b, err := os.ReadFile(path) //nolint:gosec // G304: a fixed path (tests pass a temp file)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return n
}

// gateFilesWhy joins the reasons for the revisions after have, up to want.
func gateFilesWhy(have, want int) string {
	var why []string
	for r := have + 1; r <= want; r++ {
		if s := gateRevisionWhy[r]; s != "" {
			why = append(why, s)
		}
	}
	return strings.Join(why, "; ")
}

// gateFilesFix is the command that brings the gate files up to date.
func gateFilesFix(ver string) string { return gateFilesFixFor(platform.Current(), ver) }

func gateFilesFixFor(k platform.Kind, ver string) string {
	if k == platform.OpenWrt {
		return fmt.Sprintf("Re-run the OpenWrt installer from a checkout that includes release %s: copy deploy/ and "+
			"config.example.toml to the router as in INSTALL-OPENWRT.md, then run %s as root "+
			"(it keeps your config and token, and re-applies the gate at once).", ver, platform.For(k).Reinstall)
	}
	return fmt.Sprintf("Re-run the installer from release %s: download installer.sh, the binary for this machine, SHA256SUMS and "+
		"SHA256SUMS.minisig from that release into one directory, verify them as in INSTALL.md, then run `sudo bash installer.sh install` "+
		"(it keeps your config and token, and re-applies the gate at once).", ver)
}

// gateFilesCheck is the readiness and setup line for the gate files:
// a warning when the installed ones are older than this build expects
// (the self-upgrade replaces only the binary; the gate files are root's
// and change only with an installer re-run). ok is false on a host
// without the gate scripts (a container, --app-only): no line.
func gateFilesCheck(scriptPath, stampPath string, want int, ver string) (api.Check, bool) {
	if _, err := os.Stat(scriptPath); err != nil {
		return api.Check{}, false
	}
	c := api.Check{ID: "gate_files", Title: "Gate files"}
	have := installedGateRevision(stampPath)
	if have >= want {
		c.Status, c.Detail = api.CheckOK, fmt.Sprintf("up to date (revision %d)", have)
		return c, true
	}
	c.Status = api.CheckWarn
	c.Detail = fmt.Sprintf("the gate files are older than this version expects (revision %d, wants %d): %s",
		have, want, gateFilesWhy(have, want))
	c.Fix = gateFilesFix(ver)
	return c, true
}

// gateFilesNotice is the one-off "re-run the installer" notice, and
// the value that marks it announced (the expected revision); ok is
// false when the files are current, the host has no gate scripts, or
// last already names this revision.
func gateFilesNotice(scriptPath, stampPath string, want int, ver, last string) (api.SystemEvent, string, bool) {
	c, ok := gateFilesCheck(scriptPath, stampPath, want, ver)
	key := strconv.Itoa(want)
	if !ok || c.Status == api.CheckOK || key == last {
		return api.SystemEvent{}, "", false
	}
	return api.SystemEvent{Type: api.SystemGateFilesOutdated, Detail: c.Detail + ". " + c.Fix}, key, true
}

// gateFilePaths are the gate script and the revision stamp in dir.
func gateFilePaths(dir string) (script, stamp string) {
	return filepath.Join(dir, "apply-gate.sh"), filepath.Join(dir, "gate-revision")
}

// gateFilesLine is the host's gate-files line, if it has one.
func (h *handle) gateFilesLine() []api.Check {
	script, stamp := gateFilePaths(h.gateLib)
	if c, ok := gateFilesCheck(script, stamp, deploy.GateRevision(), version); ok {
		return []api.Check{c}
	}
	return nil
}
