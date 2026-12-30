// Package platform names the service manager foxess-local runs under —
// systemd (Debian, Raspberry Pi OS, the OpenStick) or OpenWrt's procd —
// and the commands an owner types there. Fix hints, doctor and the gate
// status path read it, so one binary serves both.
package platform

import (
	"os"
	"sync"
)

// Kind is the service manager.
type Kind string

const (
	// Systemd is the default (and the upstream project's only) target.
	Systemd Kind = "systemd"
	// OpenWrt is procd + init scripts + busybox crond + logd.
	OpenWrt Kind = "openwrt"
)

// releaseFile marks an OpenWrt system.
const releaseFile = "/etc/openwrt_release"

// EnvVar overrides detection (tests, or an unusual image):
// FOXESS_PLATFORM=openwrt|systemd.
const EnvVar = "FOXESS_PLATFORM"

var (
	once   sync.Once
	cached Kind
)

// Current is the platform this process runs on, detected once.
func Current() Kind {
	once.Do(func() { cached = detect(os.Getenv(EnvVar), fileExists(releaseFile)) })
	return cached
}

func detect(env string, openwrtRelease bool) Kind {
	switch Kind(env) {
	case Systemd, OpenWrt:
		return Kind(env)
	}
	if openwrtRelease {
		return OpenWrt
	}
	return Systemd
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Hints are the shell commands an owner is told to run.
type Hints struct {
	AppLogs        string // the app's recent log
	AppCrashLogs   string // why it stopped
	RestartApp     string
	StartGate      string
	RestartGate    string
	GateLogs       string
	GateBootLogs   string // why the gate did not load at boot
	StartGateCheck string // the 5-minute rule-loss check
	Reinstall      string // re-run the installer (keeps the config)
	InstallWithIP  string // installer with --inverter-ip <address>
	InstallWithMAC string // installer with --inverter-mac MAC
	ClockSync      string // how to check the host's time sync
	// GateStatusPath is where check-gate.sh leaves its result.
	GateStatusPath string
}

var hints = map[Kind]Hints{
	Systemd: {
		AppLogs:        "`journalctl -u foxess-local -n 50`",
		AppCrashLogs:   "`journalctl -u foxess-local -b | grep -iE 'fatal|panic|error'`",
		RestartApp:     "`sudo systemctl restart foxess-local`",
		StartGate:      "`sudo systemctl start foxess-gate`",
		RestartGate:    "`sudo systemctl restart foxess-gate`",
		GateLogs:       "`journalctl -t foxess-gate -n 20`",
		GateBootLogs:   "`journalctl -u foxess-gate -b`",
		StartGateCheck: "`sudo systemctl enable --now foxess-gate-check.timer`",
		Reinstall:      "`sudo bash installer.sh install`",
		InstallWithIP:  "`sudo ./installer.sh install --inverter-ip <address>`",
		InstallWithMAC: "`sudo bash installer.sh install --inverter-mac MAC`",
		ClockSync:      "`timedatectl`",
		GateStatusPath: "/run/foxess-gate/status",
	},
	OpenWrt: {
		AppLogs:        "`logread -e foxess-local | tail -n 50`",
		AppCrashLogs:   "`logread -e foxess-local | grep -iE 'fatal|panic|error'`",
		RestartApp:     "`/etc/init.d/foxess-local restart`",
		StartGate:      "`/etc/init.d/foxess-gate start`",
		RestartGate:    "`/etc/init.d/foxess-gate restart`",
		GateLogs:       "`logread -e foxess-gate | tail -n 20`",
		GateBootLogs:   "`logread | grep -E 'foxess-gate|apply-gate'`",
		StartGateCheck: "`sh installer-openwrt.sh install` (it adds check-gate.sh to root's crontab) and `/etc/init.d/cron restart`",
		Reinstall:      "`sh installer-openwrt.sh install`",
		InstallWithIP:  "`sh installer-openwrt.sh install --inverter-ip <address>`",
		InstallWithMAC: "`sh installer-openwrt.sh install --inverter-mac MAC`",
		ClockSync:      "`/etc/init.d/sysntpd status` and `logread -e ntpd`",
		GateStatusPath: "/var/run/foxess-gate/status",
	},
}

// For is the hint set of a platform.
func For(k Kind) Hints { return hints[k] }

// Get is the hint set of the current platform.
func Get() Hints { return For(Current()) }
