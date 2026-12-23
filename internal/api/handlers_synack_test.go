package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// synAckBody mirrors the GET/POST /synthetic-ack body: the window state
// plus whether its traffic is being captured.
type synAckBody struct {
	Active     bool       `json:"active"`
	OpenedAt   *time.Time `json:"opened_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	RemainingS int64      `json:"remaining_s"`
	Capturing  bool       `json:"capturing"`
}

// TestSynAckInactive: the window starts closed — active false, identity
// fields null (the spec's null pattern).
func TestSynAckInactive(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /synthetic-ack: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Active || body.OpenedAt != nil || body.ExpiresAt != nil || body.RemainingS != 0 {
		t.Fatalf("inactive body: got %+v, want all-null", body)
	}
}

// TestSynAckOpenClose: the installer opens the window (view names the
// deadline and the remaining seconds), closes it early, and a second
// close conflicts; a read-only token may look but not open.
func TestSynAckOpenClose(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller, map[string]string{durationField: "5m"})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /synthetic-ack: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if !body.Active || body.OpenedAt == nil || body.ExpiresAt == nil || body.RemainingS != 300 {
		t.Fatalf("open body: got %+v, want active with a 300 s deadline", body)
	}

	rr = h.do(t, httpPost, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	if rr.Code == http.StatusOK {
		t.Fatalf("read-only POST: got %d, want refusal (body: %s)", rr.Code, rr.Body.String())
	}

	rr = h.do(t, httpDelete, "/api/v1/synthetic-ack", RoleInstaller, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE /synthetic-ack: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpDelete, "/api/v1/synthetic-ack", RoleInstaller, nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("second DELETE: got %d, want 409 (body: %s)", rr.Code, rr.Body.String())
	}
}

// TestSynAckDurationCap: an over-long window is refused before it opens
// (the cloud is told writes applied that never reached the inverter; the
// lie must stay short).
func TestSynAckDurationCap(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller, map[string]string{durationField: "20m"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST 20m: got %d, want 400 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Active {
		t.Fatal("a refused open left the window active")
	}
}

// TestSynAckCaptureUnavailable: capture without a capturer is a 400, not
// a silent no-op (the maintenance handler's contract), and the refused
// open leaves the window closed.
func TestSynAckCaptureUnavailable(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller, map[string]any{durationField: "5m", captureField: true})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST capture: got %d, want 400 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Active {
		t.Fatal("a refused capture left the window active")
	}
}

// TestSynAckZeroDuration: a non-positive duration is a field error, not
// a server error — a malformed body must never open the window.
func TestSynAckZeroDuration(t *testing.T) {
	h := newHarness(t)
	for _, d := range []string{"0s", "-1m"} {
		rr := h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller, map[string]string{durationField: d})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("POST %s: got %d, want 400 (body: %s)", d, rr.Code, rr.Body.String())
		}
	}
	rr := h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Active {
		t.Fatal("a refused duration left the window active")
	}
}

// TestSynAckCaptureLifecycle: the capturer is shared between the two
// windows. Closing one must not cut the other's recording; an expired
// window's claim ends at its deadline (swept on read), so nothing keeps
// recording after the false-success replies stop.
func TestSynAckCaptureLifecycle(t *testing.T) {
	h := newHarnessCap(t)
	// maintenance opens with capture: the recording belongs to it
	rr := h.do(t, httpPost, "/api/v1/maintenance", RoleInstaller,
		map[string]any{durationField: windowDuration, captureField: true})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /maintenance: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	// synthetic-ack opens without capture; closing it must leave the
	// maintenance recording alone
	rr = h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller, map[string]string{durationField: "5m"})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /synthetic-ack: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpDelete, "/api/v1/synthetic-ack", RoleInstaller, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE /synthetic-ack: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	rr = h.do(t, httpGet, "/api/v1/maintenance", RoleReadOnly, nil)
	var m maintenanceBody
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("body: %v", err)
	}
	if !m.Capturing {
		t.Fatal("closing synthetic-ack cut the maintenance recording")
	}
	// end maintenance: with no window wanting it, the capture stops
	rr = h.do(t, httpDelete, "/api/v1/maintenance", RoleInstaller, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE /maintenance: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	if h.cap.Active() {
		t.Fatal("maintenance close left the capture running")
	}
	// a short synthetic window with capture ends its recording at the
	// deadline even though nobody closes it
	rr = h.do(t, httpPost, "/api/v1/synthetic-ack", RoleInstaller,
		map[string]any{durationField: "1s", captureField: true})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST capture window: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	if !h.cap.Active() {
		t.Fatal("the capture window did not start recording")
	}
	h.clk.advance(2 * time.Second)
	rr = h.do(t, httpGet, "/api/v1/synthetic-ack", RoleReadOnly, nil)
	var body synAckBody
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Active || body.Capturing {
		t.Fatalf("expired window body: %+v, want inactive and not capturing", body)
	}
	if h.cap.Active() {
		t.Fatal("an expired window kept recording")
	}
}
