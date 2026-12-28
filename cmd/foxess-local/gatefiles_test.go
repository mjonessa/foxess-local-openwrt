package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"foxesslocal/deploy"
	"foxesslocal/internal/api"
	"foxesslocal/internal/notify"

	"gopkg.in/yaml.v3"
)

// gateFilesHost lays out a host's gate files in a temp dir: the gate
// script when script is set, and the installer's revision stamp when
// stamp is not empty.
func gateFilesHost(t *testing.T, script bool, stamp string) (scriptPath, stampPath string) {
	t.Helper()
	dir := t.TempDir()
	scriptPath, stampPath = filepath.Join(dir, "apply-gate.sh"), filepath.Join(dir, "gate-revision")
	if script {
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if stamp != "" {
		if err := os.WriteFile(stampPath, []byte(stamp), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return scriptPath, stampPath
}

// TestGateFilesCheck: gate files older than this build expects (the
// self-upgrade replaced only the binary) are a warning that says why
// and gives the command; current or newer files pass; a host without
// the gate scripts (a container, --app-only) has no such line. A
// missing or unreadable stamp is revision 0: every install from before
// the stamp existed.
func TestGateFilesCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		script     bool
		stamp      string
		want       int
		applicable bool
		status     string
	}{
		"no gate scripts":    {false, "", 1, false, ""},
		"no stamp":           {true, "", 1, true, api.CheckWarn},
		"unreadable stamp":   {true, "x\n", 1, true, api.CheckWarn},
		"older":              {true, "1\n", 2, true, api.CheckWarn},
		"current":            {true, "1\n", 1, true, api.CheckOK},
		"newer than the app": {true, "2\n", 1, true, api.CheckOK},
	} {
		script, stamp := gateFilesHost(t, tc.script, tc.stamp)
		c, ok := gateFilesCheck(script, stamp, tc.want, "v9.9.9")
		if ok != tc.applicable || (ok && c.Status != tc.status) {
			t.Errorf("%s: %+v applicable=%v", name, c, ok)
			continue
		}
		if !ok {
			continue
		}
		if c.ID != "gate_files" {
			t.Errorf("%s: id %q", name, c.ID)
		}
		if tc.status == api.CheckWarn &&
			(!strings.Contains(c.Fix, "installer.sh install") || !strings.Contains(c.Fix, "v9.9.9") || !strings.Contains(c.Detail, "older")) {
			t.Errorf("%s: no reason or command: %+v", name, c)
		}
	}
}

// TestGateFilesWhy: the warning names what the newer files change, so
// the owner can judge the re-run. A missing reason reads as "".
func TestGateFilesWhy(t *testing.T) {
	script, stamp := gateFilesHost(t, true, "")
	c, _ := gateFilesCheck(script, stamp, 1, "v9.9.9")
	if !strings.Contains(c.Detail, gateRevisionWhy[1]) {
		t.Errorf("revision 1's reason missing: %+v", c)
	}
}

// TestGateRevisionWhy: every revision up to the one this build expects
// says why the installer must be re-run for it (a bump of
// deploy/gate-revision without a reason fails here).
func TestGateRevisionWhy(t *testing.T) {
	for r := 1; r <= deploy.GateRevision(); r++ {
		if strings.TrimSpace(gateRevisionWhy[r]) == "" {
			t.Errorf("gate revision %d has no reason in gateRevisionWhy", r)
		}
	}
}

// TestGateFilesNotice: older gate files are announced once per expected
// revision — not again after a restart (last names it), and again when
// a later build expects a newer revision. Current files, and hosts
// without the gate scripts, announce nothing.
func TestGateFilesNotice(t *testing.T) {
	script, stamp := gateFilesHost(t, true, "")
	ev, key, ok := gateFilesNotice(script, stamp, 1, "v9.9.9", "")
	if !ok || ev.Type != api.SystemGateFilesOutdated || key != "1" || !strings.Contains(ev.Detail, "installer.sh install") {
		t.Fatalf("first: %+v %q %v", ev, key, ok)
	}
	if _, _, ok := gateFilesNotice(script, stamp, 1, "v9.9.9", key); ok {
		t.Fatal("announced again after a restart")
	}
	if _, key2, ok := gateFilesNotice(script, stamp, 2, "v9.9.9", key); !ok || key2 != "2" {
		t.Fatal("a newer expected revision was not announced")
	}
	current, cstamp := gateFilesHost(t, true, "1\n")
	if _, _, ok := gateFilesNotice(current, cstamp, 1, "v9.9.9", ""); ok {
		t.Fatal("current files announced")
	}
	none, nstamp := gateFilesHost(t, false, "")
	if _, _, ok := gateFilesNotice(none, nstamp, 1, "v9.9.9", ""); ok {
		t.Fatal("a host without gate scripts announced")
	}
}

// TestGateFilesOutdatedNotice: a warning, not critical — the gate still
// works; the owner should re-run the installer when convenient.
func TestGateFilesOutdatedNotice(t *testing.T) {
	n, ok := systemNotices[api.SystemGateFilesOutdated]
	if !ok || n.sev != notify.Warning || !strings.Contains(n.title, "installer") {
		t.Fatalf("notice %+v (notified %v)", n, ok)
	}
}

// the Gate files line is part of GET /setup, so its id is in the spec's
// Setup.checks[].id enum: a client that validates responses accepts it.
func TestGateFilesCheckInSpec(t *testing.T) {
	b, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas struct {
				Setup struct {
					Properties struct {
						Checks struct {
							Items struct {
								Properties struct {
									ID struct {
										Enum []string `yaml:"enum"`
									} `yaml:"id"`
								} `yaml:"properties"`
							} `yaml:"items"`
						} `yaml:"checks"`
					} `yaml:"properties"`
				} `yaml:"Setup"` //nolint:tagliatelle // the spec's own schema name
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "apply-gate.sh")
	if err := os.WriteFile(script, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, ok := gateFilesCheck(script, filepath.Join(dir, "gate-revision"), 1, "v9.9.9")
	if !ok {
		t.Fatal("no Gate files line with apply-gate.sh present")
	}
	if enum := doc.Components.Schemas.Setup.Properties.Checks.Items.Properties.ID.Enum; !slices.Contains(enum, c.ID) {
		t.Fatalf("check id %q is not in Setup.checks[].id's enum %v", c.ID, enum)
	}
}
