package gateway

import (
	"testing"

	"foxesslocal/internal/frame"
)

func FuzzAckEchoLocked(f *testing.F) {
	f.Add([]byte{fnUnit, fnRead, 0x02, 0, 1})
	f.Add([]byte{fnUnit})
	f.Add([]byte{})
	f.Add([]byte{fnUnit, 0x83, 0x02})
	f.Fuzz(func(_ *testing.T, p []byte) {
		g := &Gateway{clock: fixedNow}
		rt := &rtCommand{id: "cmd-1", done: make(chan struct{})}
		// Empty reads/writes: every branch must reject, never panic or
		// dereference a nil injector.
		_ = g.ackEchoLocked(rt, frame.Frame{Device: invDev, Fn: defaultEnvFn, Payload: p})
	})
}
