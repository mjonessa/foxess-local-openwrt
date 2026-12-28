package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"foxesslocal/internal/api"
	"foxesslocal/internal/config"
	"foxesslocal/internal/platform"
)

// applyGate is the installed gate script (its show mode is read-only).
const applyGate = "/usr/local/lib/foxess-local/apply-gate.sh"

// doctorTimeout bounds each HTTP request doctor makes; doctorMaxBody
// bounds a response it reads.
const (
	doctorTimeout = 5 * time.Second
	doctorMaxBody = 1 << 20
)

// unitActive is systemd's ActiveState of a running (or exited
// RemainAfterExit) unit.
const unitActive = "active"

// doctorEnv is what doctor reads: the config file, commands (systemctl,
// the gate script), the app's HTTP surface, and whether it runs as root.
type doctorEnv struct {
	cfgPath string
	url     string // the app's base URL; "" = from the config's http_listen
	token   string // FOXESS_TOKEN: the readiness details need one
	root    bool
	// kind is the service manager (systemd or OpenWrt's procd).
	kind platform.Kind
	// run runs a command: its output, exit code, and an error when it
	// could not run at all.
	run func(name string, args ...string) (string, int, error)
	// get fetches url with an optional bearer token.
	get func(url, token string) (int, []byte, error)
}

// doctorCmd is `foxess-local doctor` (F3, audit U4): one command that
// checks the install end to end — config, services, the gate, and the
// app's own readiness — and says how to fix what fails. It changes
// nothing. Exit 1 when a check fails.
func doctorCmd(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", config.DefaultPath(), "config file")
	url := fs.String("url", "", "the app's base URL (default: from the config's http_listen)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	client := &http.Client{Timeout: doctorTimeout}
	return doctor(doctorEnv{
		cfgPath: *cfgPath,
		url:     *url,
		token:   os.Getenv("FOXESS_TOKEN"),
		root:    os.Geteuid() == 0,
		kind:    platform.Current(),
		run: func(name string, args ...string) (string, int, error) {
			out, err := exec.Command(name, args...).CombinedOutput() //nolint:gosec // G204: fixed commands and unit names
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				return string(out), ee.ExitCode(), nil
			}
			return string(out), 0, err
		},
		get: func(url, token string) (int, []byte, error) {
			req, err := http.NewRequest(http.MethodGet, url, nil) //nolint:noctx // bounded by the client timeout
			if err != nil {
				return 0, nil, err
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := client.Do(req)
			if err != nil {
				return 0, nil, err
			}
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(io.LimitReader(resp.Body, doctorMaxBody))
			return resp.StatusCode, b, err
		},
	}, os.Stdout)
}

// doctor runs every check, prints them, and returns the exit code.
func doctor(env doctorEnv, out io.Writer) int {
	var w strings.Builder
	defer func() { _, _ = io.WriteString(out, w.String()) }()
	fmt.Fprintf(&w, "foxess-local doctor %s\n\n", appVersion())
	cfg, cfgCheck := doctorConfig(env.cfgPath)
	checks := []api.Check{cfgCheck}
	checks = append(checks, doctorServices(env)...)
	checks = append(checks, doctorGateRules(env))
	base := env.url
	if base == "" {
		base = appURL(cfg)
	}
	checks = append(checks, doctorApp(env, base)...)
	failed := false
	for _, c := range checks {
		printCheck(&w, c)
		failed = failed || c.Status == api.CheckFail
	}
	if failed {
		w.WriteString("\nSome checks fail: see each fix above.\n")
		return 1
	}
	w.WriteString("\nNo failures.\n")
	return 0
}

var statusWord = map[string]string{api.CheckOK: "ok  ", api.CheckPending: "wait", api.CheckWarn: "WARN", api.CheckFail: "FAIL"}

func printCheck(w *strings.Builder, c api.Check) {
	line := fmt.Sprintf("  %s  %s", statusWord[c.Status], c.Title)
	if c.Detail != "" {
		line += " — " + c.Detail
	}
	w.WriteString(line + "\n")
	if c.Fix != "" {
		w.WriteString("        fix: " + c.Fix + "\n")
	}
}

// doctorConfig loads the config (the defaults stand in when it fails).
func doctorConfig(path string) (*config.Config, api.Check) {
	c := api.Check{ID: "config", Title: "Configuration"}
	cfg, err := config.Load(path)
	if err != nil {
		c.Status, c.Detail = api.CheckFail, err.Error()
		c.Fix = "Correct the file, then check it with `foxess-local config -config " + path + "`."
		return nil, c
	}
	c.Status, c.Detail = api.CheckOK, path
	if n := len(cfg.Warnings); n > 0 {
		c.Status, c.Detail = api.CheckWarn, fmt.Sprintf("%s: %s", path, strings.Join(cfg.Warnings, "; "))
		c.Fix = "Remove or rename the keys named."
	}
	return cfg, c
}

// appURL is the app's base URL from http_listen (a wildcard address is
// reached over loopback).
func appURL(cfg *config.Config) string {
	listen := config.DefaultHTTPListen
	if cfg != nil && cfg.Server.HTTPListen != "" {
		listen = cfg.Server.HTTPListen
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// unitProps is `systemctl show <unit>`'s Key=Value lines (nil when
// systemctl is unavailable).
func unitProps(env doctorEnv, unit string) map[string]string {
	out, _, err := env.run("systemctl", "show", unit, "--no-pager")
	if err != nil {
		return nil
	}
	props := map[string]string{}
	for l := range strings.SplitSeq(out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			props[k] = v
		}
	}
	return props
}

// doctorServices checks the app and gate units, and the last gate check.
func doctorServices(env doctorEnv) []api.Check {
	if env.kind == platform.OpenWrt {
		return doctorServicesOpenWrt(env)
	}
	app := api.Check{ID: "service", Title: "Service (foxess-local)"}
	p := unitProps(env, "foxess-local.service")
	if p == nil || p["LoadState"] == "not-found" {
		app.Status, app.Detail = api.CheckWarn, "no foxess-local systemd unit (a container install checks the app below)"
		return []api.Check{app}
	}
	restarts, _ := strconv.Atoi(p["NRestarts"])
	switch {
	case p["ActiveState"] != unitActive:
		app.Status, app.Detail = api.CheckFail, fmt.Sprintf("%s (%s), restarted %d times", p["ActiveState"], p["SubState"], restarts)
		app.Fix = "See why: " + hints(env).AppLogs + "."
	case restarts > 0:
		app.Status = api.CheckWarn
		app.Detail = fmt.Sprintf("running, but systemd restarted it %d times since it was last started", restarts)
		app.Fix = "See why it stopped: " + hints(env).AppCrashLogs + "."
	default:
		app.Status, app.Detail = api.CheckOK, "running"
	}
	return []api.Check{app, unitCheck(env, "foxess-gate.service", "Gate (foxess-gate)",
		"Start it: "+hints(env).StartGate+"."), lastGateCheck(env)}
}

// unitCheck: a unit that should be active.
func unitCheck(env doctorEnv, unit, title, fix string) api.Check {
	c := api.Check{ID: unit, Title: title}
	p := unitProps(env, unit)
	switch {
	case p == nil || p["LoadState"] == "not-found":
		c.Status, c.Detail, c.Fix = api.CheckFail, "not installed", "Re-run "+hints(env).Reinstall+" (it keeps the config)."
	case p["ActiveState"] != unitActive:
		c.Status, c.Detail, c.Fix = api.CheckFail, p["ActiveState"], fix
	default:
		c.Status, c.Detail = api.CheckOK, unitActive
	}
	return c
}

// lastGateCheck: the 5-minute rule-loss check's timer, and its last
// result (a failure means it found RULE-LOSS or NOT-APPLIED and
// re-applied the gate).
func lastGateCheck(env doctorEnv) api.Check {
	c := unitCheck(env, "foxess-gate-check.timer", "Last gate check",
		"Start it: "+hints(env).StartGateCheck+".")
	if c.Status != api.CheckOK {
		return c
	}
	p := unitProps(env, "foxess-gate-check.service")
	switch r := p["Result"]; r {
	case "success", "":
		c.Detail = "the rules were in place at the last 5-minute check"
	default:
		c.Status = api.CheckFail
		c.Detail = "the last check failed (" + r + "): it found RULE-LOSS or the gate not applied (NOT-APPLIED), or could not re-apply it"
		c.Fix = "See " + hints(env).GateLogs + "; re-apply with " + hints(env).RestartGate + "."
	}
	return c
}

// doctorGateRules: the live ruleset (root only: nft needs it).
func doctorGateRules(env doctorEnv) api.Check {
	c := api.Check{ID: "gate_rules", Title: "Gate rules"}
	if !env.root {
		c.Status, c.Detail = api.CheckPending, "not checked: reading the firewall needs root — run `sudo foxess-local doctor` (as root on OpenWrt)"
		return c
	}
	_, code, err := env.run(applyGate, "show")
	if err == nil && code == 3 { // boot-time drop only (DEF-012)
		c.Status, c.Detail = api.CheckFail, "the gate was never applied: the boot-time drop blocks the inverter (no cloud, and no data for the app)"
		c.Fix = "See why: " + hints(env).GateBootLogs + "; apply it: " + hints(env).RestartGate + "."
		return c
	}
	if err != nil || code != 0 {
		c.Status, c.Detail = api.CheckFail, "the gate's table or routing is missing: the inverter is not filtered"
		c.Fix = "Re-apply it: " + hints(env).RestartGate + "."
		return c
	}
	c.Status, c.Detail = api.CheckOK, "table and routing present"
	return c
}

// doctorApp: the app answers, then its own readiness checks.
func doctorApp(env doctorEnv, base string) []api.Check {
	c := api.Check{ID: "app", Title: "App"}
	code, _, err := env.get(base+"/healthz", "")
	if err != nil || code != http.StatusOK {
		c.Status, c.Detail = api.CheckFail, "not answering at "+base
		c.Fix = "See why: " + hints(env).AppLogs + "."
		return []api.Check{c}
	}
	c.Status, c.Detail = api.CheckOK, "answering at "+base
	out := []api.Check{c}
	_, body, err := env.get(base+"/readyz", env.token)
	var r struct {
		Checks []api.Check `json:"checks"`
	}
	if err != nil || json.Unmarshal(body, &r) != nil {
		return append(out, api.Check{
			ID: "readyz", Title: "Readiness", Status: api.CheckFail,
			Detail: "no readiness report from " + base + "/readyz", Fix: "Upgrade: this version predates it.",
		})
	}
	out = append(out, r.Checks...)
	if env.token == "" {
		out = append(out, api.Check{
			ID: "token", Title: "Details", Status: api.CheckPending,
			Detail: "set FOXESS_TOKEN=<a token> for each check's detail and fix",
		})
	}
	return out
}

// hints are the owner-facing commands for env's platform (systemd when
// unset, as in tests that predate the OpenWrt port).
func hints(env doctorEnv) platform.Hints {
	if env.kind == "" {
		return platform.For(platform.Systemd)
	}
	return platform.For(env.kind)
}

// procdInstance is one instance in `ubus call service list`'s answer.
type procdInstance struct {
	Running bool `json:"running"`
	PID     int  `json:"pid"`
	Exit    *int `json:"exit_code"`
}

// procdService reads procd's view of an init script's instances (nil
// when ubus is missing or the service is not registered).
func procdService(env doctorEnv, name string) map[string]procdInstance {
	out, code, err := env.run("ubus", "call", "service", "list", `{"name":"`+name+`"}`)
	if err != nil || code != 0 {
		return nil
	}
	var r map[string]struct {
		Instances map[string]procdInstance `json:"instances"`
	}
	if json.Unmarshal([]byte(out), &r) != nil {
		return nil
	}
	svc, ok := r[name]
	if !ok {
		return nil
	}
	return svc.Instances
}

// doctorServicesOpenWrt checks the procd service, the gate's init
// script and the cron rule-loss check (installer-openwrt.sh).
func doctorServicesOpenWrt(env doctorEnv) []api.Check {
	h := hints(env)
	app := api.Check{ID: "service", Title: "Service (foxess-local)"}
	inst := procdService(env, "foxess-local")
	running := false
	for _, i := range inst {
		running = running || i.Running
	}
	switch {
	case inst == nil:
		app.Status, app.Detail = api.CheckFail, "procd has no running foxess-local service"
		app.Fix = "Start it: `/etc/init.d/foxess-local start`; if it will not stay up, see " + h.AppLogs + "."
	case !running:
		app.Status, app.Detail = api.CheckFail, "registered with procd but not running"
		app.Fix = "See why: " + h.AppCrashLogs + "."
	default:
		app.Status, app.Detail = api.CheckOK, "running (procd)"
	}

	gate := api.Check{ID: "foxess-gate", Title: "Gate (foxess-gate)"}
	if _, code, err := env.run("/etc/init.d/foxess-gate", "enabled"); err != nil {
		gate.Status, gate.Detail, gate.Fix = api.CheckFail, "not installed", "Re-run "+h.Reinstall+" (it keeps the config)."
	} else if code != 0 {
		gate.Status, gate.Detail, gate.Fix = api.CheckFail, "not enabled at boot", "Enable it: `/etc/init.d/foxess-gate enable && /etc/init.d/foxess-gate start`."
	} else {
		gate.Status, gate.Detail = api.CheckOK, "enabled at boot"
	}

	cron := api.Check{ID: "gate_check", Title: "Gate check (cron, every 5 minutes)"}
	tab, code, err := env.run("crontab", "-l")
	switch {
	case err != nil || code != 0:
		cron.Status, cron.Detail = api.CheckPending, "not checked: root's crontab is readable as root only"
	case !strings.Contains(tab, "check-gate.sh"):
		cron.Status, cron.Detail, cron.Fix = api.CheckFail, "no check-gate.sh entry in root's crontab", "Start it: "+h.StartGateCheck+"."
	default:
		cron.Status, cron.Detail = api.CheckOK, "scheduled (its last result is the Egress gate readiness line below)"
	}
	return []api.Check{app, gate, cron}
}
