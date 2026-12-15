package platform

import (
	"strings"
	"testing"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		env     string
		release bool
		want    Kind
	}{
		{"", false, Systemd},
		{"", true, OpenWrt},
		{"systemd", true, Systemd},
		{"openwrt", false, OpenWrt},
		{"bogus", true, OpenWrt},
	}
	for _, c := range cases {
		if got := detect(c.env, c.release); got != c.want {
			t.Errorf("detect(%q, %v) = %s, want %s", c.env, c.release, got, c.want)
		}
	}
}

func TestHintsComplete(t *testing.T) {
	for _, k := range []Kind{Systemd, OpenWrt} {
		h := For(k)
		for name, v := range map[string]string{
			"AppLogs": h.AppLogs, "AppCrashLogs": h.AppCrashLogs, "RestartApp": h.RestartApp,
			"StartGate": h.StartGate, "RestartGate": h.RestartGate, "GateLogs": h.GateLogs,
			"StartGateCheck": h.StartGateCheck, "Reinstall": h.Reinstall, "InstallWithIP": h.InstallWithIP,
			"ClockSync": h.ClockSync, "GateStatusPath": h.GateStatusPath,
		} {
			if v == "" {
				t.Errorf("%s: %s is empty", k, name)
			}
		}
	}
	if o := For(OpenWrt); strings.Contains(o.AppLogs+o.RestartApp+o.GateLogs, "systemctl") ||
		strings.Contains(o.AppLogs+o.GateLogs, "journalctl") {
		t.Errorf("OpenWrt hints name systemd tools: %+v", o)
	}
}
