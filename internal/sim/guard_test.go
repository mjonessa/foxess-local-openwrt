package sim

import (
	"crypto/md5" //nolint:gosec // G501: the cloud's login format
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"foxesslocal/internal/gateway"
)

// TestLoginNeedsTheAPIKey: the web token opens the /dew endpoints, so
// login gives it only to a caller that knows the API key.
func TestLoginNeedsTheAPIKey(t *testing.T) {
	ts := newTestServer(t, openTestStore(t), &fakeGW{})
	sum := md5.Sum([]byte(testAPIKey)) //nolint:gosec // G401: the cloud's login format
	for name, tc := range map[string]struct {
		header, password string
		ok               bool
	}{
		"nothing": {}, "wrong password": {password: "p"}, "wrong header": {header: "x"},
		"key header": {header: testAPIKey, ok: true}, "key as password": {password: testAPIKey, ok: true},
		"md5 of the key": {password: hex.EncodeToString(sum[:]), ok: true},
	} {
		b, err := json.Marshal(map[string]any{"user": "u", "password": tc.password})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/basic/v0/user/login", strings.NewReader(string(b)))
		if tc.header != "" {
			req.Header.Set("Token", tc.header)
		}
		rr := httptest.NewRecorder()
		ts.srv.Handler().ServeHTTP(rr, req)
		if got := strings.Contains(rr.Body.String(), wantWebToken); got != tc.ok || (rr.Code == http.StatusOK) != tc.ok {
			t.Errorf("%s: status %d, token given %v, want %v", name, rr.Code, got, tc.ok)
		}
	}
}

// TestSimWritesAuditedAndHeld: a schedule write is audited with its
// outcome, and refused while a schedule override is active.
func TestSimWritesAuditedAndHeld(t *testing.T) {
	gw := &fakeGW{status: gateway.StatusFailed}
	ts := newTestServer(t, openTestStore(t), gw)
	held := false
	var audits []gateway.Status
	ts.srv.cfg.OverrideHeld = func() bool { return held }
	ts.srv.cfg.Audit = func(_ string, res gateway.Result, _ error) { audits = append(audits, res.Status) }
	push := func() {
		ts.srv.submitSchedule(t.Context(), httptest.NewRecorder(), map[gateway.Param]int{})
	}
	push()
	if len(audits) != 1 || audits[0] != gateway.StatusFailed {
		t.Fatalf("audits: %v", audits)
	}
	held = true
	push()
	if n := len(gw.cmds()); n != 1 {
		t.Fatalf("%d writes reached the gateway, want only the one before the override", n)
	}
}
