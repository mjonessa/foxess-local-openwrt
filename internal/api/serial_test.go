package api

import (
	"net/http"
	"strings"
	"testing"

	"foxesslocal/internal/frame"
	"foxesslocal/internal/store"
)

const serialForTest = "60KB10EXAMPLE01"

// TestSerialNeedsAToken: the serial number identifies the installation,
// so a request without a token never gets it, on any route such a
// request reaches; every token does (Home Assistant's unique ID).
func TestSerialNeedsAToken(t *testing.T) {
	h := newHarness(t)
	p := make([]byte, 200)
	copy(p, serialForTest) // the snapshot starts with it
	h.seedFrame(h.clk.get(), "c2s", frame.KindSnap01, store.DecisionForwarded, p, nil)
	for _, role := range []Role{RoleReadOnly, RoleStandard, RoleExpert, RoleInstaller} {
		if rr := h.do(t, httpGet, "/api/v1/state", role, nil); !strings.Contains(rr.Body.String(), serialForTest) {
			t.Errorf("%s: no serial: %.200s", role, rr.Body)
		}
	}
	h.srv.info.PublicAllPages = true
	for _, route := range h.srv.routes {
		path, ok := strings.CutPrefix(route, "GET ")
		if !ok || path == pathEvents || strings.Contains(path, "{") {
			continue
		}
		rr := h.do(t, http.MethodGet, path, "", nil)
		if strings.Contains(rr.Body.String(), serialForTest) {
			t.Errorf("%s gives the serial without a token", path)
		}
	}
	ev := Event{Kind: EventConfig, Data: ConfigEvent{State: State{Identity: Identity{SN: serialForTest, Model: "KH10"}}}}
	got, _ := publicEvent(ev).Data.(ConfigEvent)
	if got.State.Identity.SN != "" || got.State.Identity.Model != "KH10" {
		t.Errorf("config event without a token: %+v", got.State.Identity)
	}
	if orig, _ := ev.Data.(ConfigEvent); orig.State.Identity.SN == "" {
		t.Error("the shared event was changed for everyone")
	}
}

// TestStreamShares: one device, and all devices without a token, leave
// room for the token holders.
func TestStreamShares(t *testing.T) {
	b := NewBus()
	b.SetMaxSubscribers(32)
	fill := func(v Viewer) (n int) {
		for ; n < 100; n++ {
			if s, _, _, _ := b.Connect(v, 0, false); s == nil {
				return n
			}
		}
		return n
	}
	if n := fill(Viewer{Addr: "a", Public: true}); n != 8 {
		t.Errorf("one device without a token got %d streams, want 8", n)
	}
	if n := fill(Viewer{Addr: "b", Public: true}) + fill(Viewer{Addr: "c", Public: true}); n != 8 {
		t.Errorf("the other devices without a token got %d, want 8 (16 in all)", n)
	}
	if n := fill(Viewer{Addr: "a"}); n != 8 {
		t.Errorf("a token on the busiest device got %d more, want 8 (16 per address)", n)
	}
	if n := fill(Viewer{Addr: "ha"}); n != 8 {
		t.Errorf("Home Assistant got %d, want the remaining 8", n)
	}
}
