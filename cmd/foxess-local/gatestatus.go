package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"foxesslocal/internal/api"
	"foxesslocal/internal/platform"
)

// gateStatusPath is where check-gate.sh (root, every 5 minutes) leaves
// its result (/run on systemd, /var/run on OpenWrt); world-readable, so the app (and doctor) can read it.
func gateStatusPath() string { return platform.Get().GateStatusPath }

const (
	// gateStaleAfter: a result older than this means the 5-minute check
	// has stopped running.
	gateStaleAfter = 15 * time.Minute
	// gatePollEvery is how often the app reads the result.
	gatePollEvery = time.Minute
	// gateRuleLoss is check-gate.sh's failing result.
	gateRuleLoss = "rule-loss"
	// gateNotApplied: the gate was missing but the boot-time drop still
	// blocked the inverter (DEF-012); the check applied the gate.
	gateNotApplied = "not-applied"
)

// gateEnvPath is the gate's settings (root 0644, installer-seeded).
const gateEnvPath = "/etc/foxess-local/gate.env"

// noInverter reports an install without an inverter address (installer
// --no-inverter, D-038): gate.env exists and its last INVERTER_IP is
// empty. A missing or unreadable file (a container, --app-only) is not.
func noInverter(path string) bool {
	ip, found := gateEnvValue(path, "INVERTER_IP")
	return found && ip == ""
}

// gateEnvValue is the last value of key in gate.env; found is false when
// the file or the key is missing.
func gateEnvValue(path, key string) (value string, found bool) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: a fixed path (tests pass a temp file)
	if err != nil {
		return "", false
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key+"="); ok {
			value, found = v, true
		}
	}
	return value, found
}

// warnWithoutMAC turns a passing gate line into a warning when gate.env
// has an inverter address but no MAC: the gate then works, but only for
// that address, and does not filter IPv6 at all.
func warnWithoutMAC(c api.Check, envPath string) api.Check {
	ip, _ := gateEnvValue(envPath, "INVERTER_IP")
	mac, _ := gateEnvValue(envPath, "INVERTER_MAC")
	if c.Status != api.CheckOK || ip == "" || mac != "" {
		return c
	}
	c.Status = api.CheckWarn
	c.Detail += ", but the gate knows the inverter by its address only: if that changes, or over IPv6, its traffic is not blocked"
	c.Fix = "Re-run the installer while the inverter is connected (it finds the MAC address), or give it one: " +
		platform.Get().InstallWithMAC + "."
	return c
}

// gateIdleCheck is the gate's readiness line while there is no inverter
// address: the installer leaves the gate off until one is set.
func gateIdleCheck() api.Check {
	return api.Check{
		ID: "gate", Title: "Egress gate", Status: api.CheckPending,
		Detail: "not active yet: it starts once the inverter's address is set",
	}
}

// gateStatus is one check's result.
type gateStatus struct {
	TS     time.Time
	Result string // ok | rule-loss | not-applied
	Detail string
	// Reapply is the check's own repair: ok, failed, or empty (not
	// attempted, or a check from before it was recorded).
	Reapply string
}

// reapplyFailed is the status file's reapply value for a failed repair.
const reapplyFailed = "failed"

// readGateStatus parses the status file (ts=, result=, detail= lines).
func readGateStatus(path string) (gateStatus, error) {
	f, err := os.Open(path) //nolint:gosec // G304: a fixed path (tests pass a temp file)
	if err != nil {
		return gateStatus{}, err
	}
	defer func() { _ = f.Close() }()
	var g gateStatus
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "ts":
			sec, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return gateStatus{}, fmt.Errorf("gate status: ts %q", v)
			}
			g.TS = time.Unix(sec, 0)
		case "result":
			g.Result = v
		case "detail":
			g.Detail = v
		case "reapply":
			g.Reapply = v
		}
	}
	if g.TS.IsZero() || g.Result == "" {
		return gateStatus{}, fmt.Errorf("gate status: incomplete %s", path)
	}
	return g, sc.Err()
}

// gateStatusCheck is the readiness line for the egress gate.
func gateStatusCheck(path string, now time.Time) api.Check {
	c := api.Check{ID: "gate", Title: "Egress gate"}
	g, err := readGateStatus(path)
	switch {
	case err != nil:
		c.Status = api.CheckPending
		c.Detail = "no gate check result yet (the check runs every 5 minutes; a container cannot see the host's)"
	case now.Sub(g.TS) > gateStaleAfter:
		c.Status = api.CheckWarn
		c.Detail = fmt.Sprintf("the last gate check ran %s ago: the 5-minute check has stopped", now.Sub(g.TS).Round(time.Minute))
		c.Fix = "Start it: " + platform.Get().StartGateCheck + "."
	case g.Result == gateRuleLoss && g.Reapply == reapplyFailed:
		c.Status = api.CheckFail
		c.Detail = "the last check found rule loss (" + g.Detail + ") and re-applying the gate failed"
		c.Fix = "See why: " + platform.Get().GateLogs + "; apply it: " + platform.Get().RestartGate + "."
	case g.Result == gateNotApplied && g.Reapply == reapplyFailed:
		c.Status = api.CheckFail
		c.Detail = "the gate is not applied and applying it failed: the boot-time drop still blocks the inverter, so no data reaches the app"
		c.Fix = "See why: " + platform.Get().GateBootLogs + " and " + platform.Get().GateLogs + "; apply it: " + platform.Get().RestartGate + "."
	case g.Result == gateRuleLoss:
		c.Status = api.CheckFail
		c.Detail = "the last check found rule loss (" + g.Detail + ") and re-applied the gate"
		c.Fix = "See " + platform.Get().GateLogs + "; the next check (within 5 minutes) confirms the re-apply."
	case g.Result == gateNotApplied:
		c.Status = api.CheckWarn
		c.Detail = "the last check found the gate not applied — the boot-time drop blocked the inverter, so no data reached the app — and applied it"
		c.Fix = "See why the gate service did not apply it: " + platform.Get().GateBootLogs + "; the next check (within 5 minutes) confirms the gate."
	default:
		c.Status = api.CheckOK
		c.Detail = fmt.Sprintf("the rules were in place %s ago", now.Sub(g.TS).Round(time.Minute))
	}
	return c
}

// watchGateStatus publishes each new rule-loss or not-applied result
// once (F2) until
// ctx is done. A result older than gateStaleAfter when the app starts is
// not news.
func watchGateStatus(ctx context.Context, path string, publish func(api.SystemEvent)) {
	seen := time.Now().Add(-gateStaleAfter)
	for {
		if g, err := readGateStatus(path); err == nil && g.TS.After(seen) {
			seen = g.TS
			failed := g.Reapply == reapplyFailed
			switch {
			case g.Result == gateRuleLoss && failed:
				publish(api.SystemEvent{Type: api.SystemGateRuleLoss, Detail: g.Detail + " (re-applying the gate failed)"})
			case g.Result == gateRuleLoss:
				publish(api.SystemEvent{Type: api.SystemGateRuleLoss, Detail: g.Detail + " (the gate was re-applied)"})
			case g.Result == gateNotApplied && failed:
				publish(api.SystemEvent{Type: api.SystemGateNotApplied, Detail: g.Detail + " (applying it failed: the inverter is still blocked)"})
			case g.Result == gateNotApplied:
				publish(api.SystemEvent{Type: api.SystemGateNotApplied, Detail: g.Detail + " (it has been applied now)"})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(gatePollEvery):
		}
	}
}
