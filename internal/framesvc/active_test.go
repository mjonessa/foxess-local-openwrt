package framesvc

import (
	"testing"
	"time"

	"foxesslocal/internal/gateway"
)

// TestActiveFlowNeedsInverter (DEF-011): a connection to the inverter
// port that never sends a well-formed frame (a probe, a stray client) must not
// take the poller's session; when the active session closes, the
// service falls back to the inverter session still open. Before the
// fix, the newest connection became active at once and its close left
// no active flow while the inverter's session stayed up — no polls,
// "offline" until the inverter reconnected.
func TestActiveFlowNeedsInverter(t *testing.T) {
	const invID, inv2ID, strayID = "inv", "inv2", "stray"
	t0 := time.Date(2026, 12, 13, 0, 24, 0, 0, time.UTC)
	var svc *Service
	gw := gateway.New(&svcInjector{p: &svc}, time.Now)
	svc = &Service{flows: map[string]*flow{}, gw: gw}
	open := func(id string) {
		svc.mu.Lock()
		svc.flows[id] = &flow{}
		svc.mu.Unlock()
		svc.flowReady(id)
	}
	active := func() string {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.active
	}

	open(invID)
	if a := active(); a != "" {
		t.Fatalf("active %q before its first frame", a)
	}
	svc.flowFrame(invID, t0)
	if a := active(); a != invID || !gw.HasFlow() {
		t.Fatalf("inverter session not active after its first frame: %q", a)
	}

	open(strayID)
	if a := active(); a != invID {
		t.Fatalf("a connection with no frame took the session: %q", a)
	}
	svc.dropFlow(strayID)
	if a := active(); a != invID {
		t.Fatalf("closing the stray connection lost the session: %q", a)
	}

	// a reconnecting inverter takes over once it sends a frame …
	open(inv2ID)
	svc.flowFrame(inv2ID, t0.Add(time.Minute))
	if a := active(); a != inv2ID {
		t.Fatalf("the newer inverter session not active: %q", a)
	}
	// … and when it closes, the older session still open is polled again
	svc.dropFlow(inv2ID)
	if a := active(); a != invID || !gw.HasFlow() {
		t.Fatalf("no fallback to the open inverter session: %q", a)
	}
	svc.dropFlow(invID)
	if a := active(); a != "" || gw.HasFlow() {
		t.Fatalf("active %q after every session closed", a)
	}
}
