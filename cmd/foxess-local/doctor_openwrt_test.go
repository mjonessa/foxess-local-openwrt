package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"foxesslocal/internal/platform"
)

// openwrtHost scripts what doctor sees on an OpenWrt router.
type openwrtHost struct {
	ubus        string // `ubus call service list` output ("" = not registered)
	gateEnabled int    // /etc/init.d/foxess-gate enabled exit code (-1 = missing)
	crontab     string
}

func (o openwrtHost) env(t *testing.T) doctorEnv {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte("[server]\nhttp_listen = \"0.0.0.0:18080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return doctorEnv{
		cfgPath: cfg, root: true, kind: platform.OpenWrt,
		run: func(name string, _ ...string) (string, int, error) {
			switch {
			case name == "ubus":
				if o.ubus == "" {
					return "{}", 0, nil
				}
				return o.ubus, 0, nil
			case name == "/etc/init.d/foxess-gate":
				if o.gateEnabled < 0 {
					return "", 0, errors.New("no such file")
				}
				return "", o.gateEnabled, nil
			case name == "crontab":
				return o.crontab, 0, nil
			case strings.HasSuffix(name, "apply-gate.sh"):
				return "", 0, nil
			case name == "systemctl":
				t.Errorf("doctor ran systemctl on OpenWrt")
			}
			return "", 0, errors.New("not found: " + name)
		},
		get: func(url, _ string) (int, []byte, error) {
			if strings.HasSuffix(url, "/healthz") {
				return 200, []byte(`{"status":"ok"}`), nil
			}
			return 200, []byte(healthyReady), nil
		},
	}
}

const procdRunning = `{"foxess-local":{"instances":{"instance1":{"running":true,"pid":1234}}}}`

func TestDoctorOpenWrtHealthy(t *testing.T) {
	var out bytes.Buffer
	code := doctor(openwrtHost{ubus: procdRunning, crontab: "*/5 * * * * /usr/local/lib/foxess-local/check-gate.sh\n"}.env(t), &out)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out.String())
	}
	s := out.String()
	for _, want := range []string{"running (procd)", "enabled at boot", "scheduled"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "systemctl") || strings.Contains(s, "journalctl") {
		t.Errorf("OpenWrt doctor output names systemd tools:\n%s", s)
	}
}

func TestDoctorOpenWrtFailures(t *testing.T) {
	var out bytes.Buffer
	code := doctor(openwrtHost{ubus: `{"foxess-local":{"instances":{"instance1":{"running":false}}}}`, gateEnabled: 1}.env(t), &out)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out.String())
	}
	s := out.String()
	for _, want := range []string{"not running", "logread -e foxess-local", "not enabled at boot", "no check-gate.sh entry", "installer-openwrt.sh"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

func TestDoctorOpenWrtNotInstalled(t *testing.T) {
	var out bytes.Buffer
	if code := doctor(openwrtHost{gateEnabled: -1}.env(t), &out); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if s := out.String(); !strings.Contains(s, "procd has no running foxess-local service") || !strings.Contains(s, "not installed") {
		t.Errorf("unexpected output:\n%s", s)
	}
}

// TestOpenWrtGateHints: the gate-files and gate-status fixes name the
// OpenWrt installer and tools, not systemd's.
func TestOpenWrtGateHints(t *testing.T) {
	h := platform.For(platform.OpenWrt)
	for _, s := range []string{gateFilesFixFor(platform.OpenWrt, "v1.2.3"), h.GateBootLogs, h.GateLogs, h.RestartGate} {
		if s == "" || strings.Contains(s, "systemctl") || strings.Contains(s, "journalctl") || strings.Contains(s, " installer.sh") {
			t.Errorf("not an OpenWrt hint: %q", s)
		}
	}
	if s := gateFilesFixFor(platform.Systemd, "v1.2.3"); !strings.Contains(s, "sudo bash installer.sh install") {
		t.Errorf("systemd fix changed: %q", s)
	}
}
