package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/quirks"

	"foxesslocal/internal/config"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/settings"
	"foxesslocal/internal/socest"
)

const (
	pathSettings      = "/api/v1/settings"
	pathSetup         = "/api/v1/setup"
	pathClockSet      = "/api/v1/clock/set"
	pathSetupComplete = "/api/v1/setup/complete"
)

// withSettings wires live settings into the harness (defaults: public
// access on, forward mode telemetry_only, capacity unset).
func withSettings(t *testing.T, h *harness) *settings.Settings {
	t.Helper()
	cfg := &config.Config{}
	cfg.Access.PublicReadOnly = true
	cfg.Forward.Mode = policy.ModeTelemetryOnly
	set, err := settings.New(h.st, cfg, h.clk.get)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.info.Settings = set
	return set
}

type settingsBody struct {
	Settings []struct {
		Key    string `json:"key"`
		Value  any    `json:"value"`
		Source string `json:"source"`
	} `json:"settings"`
}

func (b settingsBody) find(key string) (any, string) {
	for _, s := range b.Settings {
		if s.Key == key {
			return s.Value, s.Source
		}
	}
	return "missing", ""
}

// TestSettingsGetPut (F12): the effective settings with their sources;
// an installer sets and resets them; the API reflects them live.
func TestSettingsGetPut(t *testing.T) {
	h := newHarness(t)
	withSettings(t, h)
	var b settingsBody
	decode(t, h.do(t, httpGet, pathSettings, RoleReadOnly, nil), &b)
	if v, src := b.find(settings.KeyCapacityWh); v != nil || src != string(settings.SourceDefault) {
		t.Fatalf("capacity before: %v %s", v, src)
	}

	rr := h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{
		settings.KeyCapacityWh: 41930, settings.KeyPublicAllPages: true,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rr.Code, rr.Body.String())
	}
	decode(t, rr, &b)
	if v, src := b.find(settings.KeyCapacityWh); v != float64(41930) || src != string(settings.SourceUI) {
		t.Fatalf("capacity after: %v %s", v, src)
	}
	var cfgView map[string]any
	decode(t, h.do(t, httpGet, "/api/v1/config", RoleReadOnly, nil), &cfgView)
	if cfgView["public_all_pages"] != true {
		t.Fatalf("/config does not follow the setting: %v", cfgView["public_all_pages"])
	}

	// null resets to the file / default
	decode(t, h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyCapacityWh: nil}), &b)
	if v, _ := b.find(settings.KeyCapacityWh); v != nil {
		t.Fatalf("capacity after reset: %v", v)
	}
}

// TestSettingsPutRefused: invalid values and forward mode (which has its
// own endpoint) are refused with the field named; nothing changes.
func TestSettingsPutRefused(t *testing.T) {
	h := newHarness(t)
	set := withSettings(t, h)
	for _, body := range []map[string]any{
		{settings.KeyCapacityWh: -5},
		{settings.KeyCapacityWh: "lots"},
		{settings.KeyForwardMode: "full"},
		{"nonsense": 1},
		{settings.KeyCapacityWh: 41930, settings.KeyPublicReadOnly: "yes"},
	} {
		p := checkProblem(t, h.do(t, httpPut, pathSettings, RoleInstaller, body), http.StatusBadRequest, "invalid_value")
		if len(p.Errors) == 0 {
			t.Fatalf("%v: no field named", body)
		}
	}
	if set.Get().CapacityWh != 0 {
		t.Fatal("a refused request changed a setting")
	}
}

type setupBody struct {
	Completed bool `json:"completed"`
	Checks    []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Detail string `json:"detail"`
		Fix    string `json:"fix"`
	} `json:"checks"`
	Battery struct {
		Modules    *int `json:"modules"`
		CapacityWh *int `json:"capacity_wh"`
	} `json:"battery"`
}

func (b setupBody) status(id string) string {
	for _, c := range b.Checks {
		if c.ID == id {
			return c.Status
		}
	}
	return "missing"
}

// TestSetupChecklist (F12): a fresh install — nothing connected yet —
// fails the connection check with a fix, and asks for the capacity;
// with data flowing and the capacity set, those checks pass.
func TestSetupChecklist(t *testing.T) {
	h := newHarness(t)
	withSettings(t, h)
	var b setupBody
	decode(t, h.do(t, httpGet, pathSetup, RoleInstaller, nil), &b)
	if b.Completed || b.status("inverter_connected") != checkFail || b.status("battery_capacity") != checkFail {
		t.Fatalf("fresh install: %+v", b)
	}
	for _, c := range b.Checks {
		if c.Status == checkFail && c.Fix == "" {
			t.Fatalf("check %s fails without a fix", c.ID)
		}
	}

	h.seedFullState()
	h.seedFrame(testBase, dirC2S, "snap01", decisionForwarded, snap01Fixture("1.73", "1.03", "1.71", "0.00"), nil)
	h.st.Flush()
	h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyCapacityWh: 41930})
	var after setupBody
	decode(t, h.do(t, httpGet, pathSetup, RoleInstaller, nil), &after)
	if after.status("battery_capacity") != "ok" || after.status("identified") != "ok" || after.status("verified") != "ok" {
		t.Fatalf("after data and capacity: %+v", after)
	}
	for _, c := range after.Checks {
		if c.Status == "ok" && c.Fix != "" {
			t.Fatalf("check %s passes but carries a fix", c.ID)
		}
	}
	if after.Battery.CapacityWh == nil || *after.Battery.CapacityWh != 41930 {
		t.Fatalf("battery: %+v", after.Battery)
	}
}

// TestSetupComplete: completion is recorded and reported.
func TestSetupComplete(t *testing.T) {
	h := newHarness(t)
	withSettings(t, h)
	if rr := h.do(t, httpPost, pathSetupComplete, RoleInstaller, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("complete: %d %s", rr.Code, rr.Body.String())
	}
	var b setupBody
	decode(t, h.do(t, httpGet, pathSetup, RoleInstaller, nil), &b)
	if !b.Completed {
		t.Fatal("completion not reported")
	}
}

func decode(t *testing.T, rr interface{ Result() *http.Response }, dst any) {
	t.Helper()
	res := rr.Result()
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(res.Body).Decode(dst); err != nil {
		t.Fatalf("decode (%d): %v", res.StatusCode, err)
	}
}

// TestSettingsNotifyTargets (F2): an installer sets the notification
// URLs; "" turns a target off (over the file's value), null resets it.
// The URL is a secret: only an installer reads it back (others see that
// it is set), it never enters the audit log, and a non-http(s) value is
// refused.
func TestSettingsNotifyTargets(t *testing.T) {
	h := newHarness(t)
	set := withSettings(t, h)
	const hook = "http://ha.example:8123/api/webhook/secret-id"
	rec := h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyNotifyWebhook: hook})
	if rec.Code != http.StatusOK || set.Get().NotifyWebhook != hook {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	var b settingsBody
	decode(t, h.do(t, httpGet, pathSettings, RoleInstaller, nil), &b)
	if v, src := b.find(settings.KeyNotifyWebhook); v != hook || src != string(settings.SourceUI) {
		t.Fatalf("installer view: %v %s", v, src)
	}
	decode(t, h.do(t, httpGet, pathSettings, RoleReadOnly, nil), &b)
	if v, _ := b.find(settings.KeyNotifyWebhook); v != "(set)" {
		t.Fatalf("read-only view: %v", v)
	}
	if v, _ := b.find(settings.KeyNotifyNtfy); v != nil {
		t.Fatalf("unset ntfy: %v", v)
	}
	if rec := h.do(t, httpGet, "/api/v1/audit", RoleReadOnly, nil); strings.Contains(rec.Body.String(), "secret-id") {
		t.Fatalf("the URL reached the audit log: %s", rec.Body.String())
	}
	if rec := h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyNotifyNtfy: "ftp://x/y"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("ftp URL: %d", rec.Code)
	}
	h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyNotifyWebhook: ""})
	if set.Get().NotifyWebhook != "" {
		t.Fatalf("off: %q", set.Get().NotifyWebhook)
	}
	decode(t, h.do(t, httpGet, pathSettings, RoleInstaller, nil), &b)
	if v, src := b.find(settings.KeyNotifyWebhook); v != nil || src != string(settings.SourceUI) {
		t.Fatalf("turned off: %v %s", v, src)
	}
	h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyNotifyWebhook: nil})
	decode(t, h.do(t, httpGet, pathSettings, RoleInstaller, nil), &b)
	if _, src := b.find(settings.KeyNotifyWebhook); src != string(settings.SourceDefault) {
		t.Fatalf("reset: %s", src)
	}
}

// TestSettingsExpertTuning (owner, 2026-11-18): an expert may change the
// tuning knobs (write delay, battery alerts) but not the installer's
// settings; a body mixing both is refused whole; values are range-checked.
func TestSettingsExpertTuning(t *testing.T) {
	h := newHarness(t)
	set := withSettings(t, h)
	var b settingsBody
	decode(t, h.do(t, httpGet, pathSettings, RoleReadOnly, nil), &b)
	if v, src := b.find(settings.KeyWriteDelay); v != float64(60) || src != string(settings.SourceDefault) {
		t.Fatalf("write delay: %v %s", v, src)
	}
	if v, _ := b.find(settings.KeySocPValue); v != 0.05 {
		t.Fatalf("p-value: %v", v)
	}
	rr := h.do(t, httpPut, pathSettings, RoleExpert, map[string]any{
		settings.KeyWriteDelay: 900, settings.KeySocThreshold: 25, settings.KeySocPValue: 0.01,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expert PUT: %d %s", rr.Code, rr.Body.String())
	}
	if v := set.Get(); v.SocThresholdPct != 25 || v.SocPValue != 0.01 {
		t.Fatalf("not applied: %+v", v)
	}
	if rr := h.do(t, httpPut, pathSettings, RoleExpert, map[string]any{
		settings.KeySocWindow: 10, settings.KeyCapacityWh: 1000,
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("expert setting an installer key: %d %s", rr.Code, rr.Body.String())
	}
	if set.Get().SocWindow == 10*60*1e9 {
		t.Fatal("a refused body changed something")
	}
	if rr := h.do(t, httpPut, pathSettings, RoleStandard, map[string]any{settings.KeySocWindow: 10}); rr.Code != http.StatusForbidden {
		t.Fatalf("standard: %d", rr.Code)
	}
	for k, bad := range map[string]any{settings.KeyWriteDelay: 901, settings.KeySocPValue: "x", settings.KeySocHorizon: 2.5} {
		if rr := h.do(t, httpPut, pathSettings, RoleExpert, map[string]any{k: bad}); rr.Code != http.StatusBadRequest ||
			!strings.Contains(rr.Body.String(), k) {
			t.Errorf("%s=%v: %d %s", k, bad, rr.Code, rr.Body.String())
		}
	}
}

// TestSettingsUpdateChoices (2026-11-19): the update channel, interval and
// auto-apply are installer settings.
func TestSettingsUpdateChoices(t *testing.T) {
	h := newHarness(t)
	set := withSettings(t, h)
	body := map[string]any{settings.KeyUpdateInterval: 6, settings.KeyUpdatePrerelease: true, settings.KeyUpdateAutoApply: true}
	if rr := h.do(t, httpPut, pathSettings, RoleExpert, body); rr.Code != http.StatusForbidden {
		t.Fatalf("expert: %d", rr.Code)
	}
	if rr := h.do(t, httpPut, pathSettings, RoleInstaller, body); rr.Code != http.StatusOK {
		t.Fatalf("installer: %d %s", rr.Code, rr.Body.String())
	}
	if v := set.Get(); v.UpdateInterval != 6*time.Hour || !v.UpdatePrerelease || !v.UpdateAutoApply {
		t.Fatalf("not applied: %+v", v)
	}
	if rr := h.do(t, httpPut, pathSettings, RoleInstaller, map[string]any{settings.KeyUpdateInterval: 721}); rr.Code != http.StatusBadRequest {
		t.Fatalf("721 h: %d", rr.Code)
	}
}

// TestQuirksEndpoint (2026-11-19): GET /quirks lists each known quirk
// with its default, effective state and source (read-only role); an
// expert turns one on through PUT /settings.
func TestQuirksEndpoint(t *testing.T) {
	h := newHarness(t)
	withSettings(t, h)
	get := func() quirkItem {
		t.Helper()
		rr := h.do(t, "GET", "/api/v1/quirks", RoleReadOnly, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /quirks: %d", rr.Code)
		}
		var b quirksView
		if err := json.Unmarshal(rr.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		for _, q := range b.Quirks {
			if q.ID == quirks.EPSDropouts {
				return q
			}
		}
		t.Fatalf("eps_dropouts missing: %+v", b)
		return quirkItem{}
	}
	if q := get(); q.Enabled || q.Default || q.Source != "default" || q.Title == "" {
		t.Fatalf("initial: %+v", q)
	}
	body := map[string]any{quirks.Key(quirks.EPSDropouts): true}
	if rr := h.do(t, httpPut, pathSettings, RoleExpert, body); rr.Code != http.StatusOK {
		t.Fatalf("expert PUT: %d %s", rr.Code, rr.Body.String())
	}
	if q := get(); !q.Enabled || q.Source != "ui" {
		t.Fatalf("after PUT: %+v", q)
	}
}

// TestSettingsSocEstimate (owner, 2026-11-29): battery.soc_estimate —
// what the SoC estimate makes of the battery's own figure — is shown
// (follow by default) and an expert sets it to follow, ease or full.
func TestSettingsSocEstimate(t *testing.T) {
	h := newHarness(t)
	set := withSettings(t, h)
	var b settingsBody
	decode(t, h.do(t, httpGet, pathSettings, RoleReadOnly, nil), &b)
	if v, src := b.find(settings.KeySocEstimate); v != "follow" || src != string(settings.SourceDefault) {
		t.Fatalf("soc_estimate: %v %s", v, src)
	}
	if rr := h.do(t, httpPut, pathSettings, RoleExpert, map[string]any{settings.KeySocEstimate: socest.Full}); rr.Code != http.StatusOK {
		t.Fatalf("expert PUT: %d %s", rr.Code, rr.Body.String())
	}
	if m := set.Get().SocEstimate; m != socest.Full {
		t.Fatalf("not applied: %q", m)
	}
	for _, bad := range []any{"cloud", 1, true} {
		if rr := h.do(t, httpPut, pathSettings, RoleExpert, map[string]any{settings.KeySocEstimate: bad}); rr.Code != http.StatusBadRequest ||
			!strings.Contains(rr.Body.String(), settings.KeySocEstimate) {
			t.Errorf("%v: %d %s", bad, rr.Code, rr.Body.String())
		}
	}
	if rr := h.do(t, httpPut, pathSettings, RoleStandard, map[string]any{settings.KeySocEstimate: "ease"}); rr.Code != http.StatusForbidden {
		t.Fatalf("standard: %d", rr.Code)
	}
}

// TestSetupHostChecks: the host's own setup lines (the gate files'
// revision) join the checklist — the web UI's view of the install.
func TestSetupHostChecks(t *testing.T) {
	h := newHarness(t)
	withSettings(t, h)
	WithHostSetupChecks(func() []Check {
		return []Check{{ID: "gate_files", Title: "Gate files", Status: checkWarn, Detail: "older", Fix: "re-run the installer"}}
	})(h.srv)
	var b setupBody
	decode(t, h.do(t, httpGet, pathSetup, RoleInstaller, nil), &b)
	if b.status("gate_files") != checkWarn {
		t.Fatalf("host check missing: %+v", b)
	}
}
