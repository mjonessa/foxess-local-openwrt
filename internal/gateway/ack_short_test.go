package gateway

import (
	"errors"
	"testing"

	"foxesslocal/internal/frame"
)

// A one-byte payload passes the unit check but has no fn byte: ackEchoLocked
// must reject it, not index p[1].
func TestAckEchoLockedShortPayload(t *testing.T) {
	g := &Gateway{clock: fixedNow}
	rt := &rtCommand{id: "cmd-1", done: make(chan struct{})}
	err := g.ackEchoLocked(rt, frame.Frame{Device: invDev, Fn: defaultEnvFn, Payload: []byte{fnUnit}})
	if !errors.Is(err, ErrEchoMismatch) {
		t.Fatalf("err = %v, want ErrEchoMismatch", err)
	}
	if err := g.ackEchoLocked(rt, frame.Frame{Device: invDev, Fn: defaultEnvFn, Payload: nil}); !errors.Is(err, ErrEchoMismatch) {
		t.Fatalf("nil payload err = %v, want ErrEchoMismatch", err)
	}
}
