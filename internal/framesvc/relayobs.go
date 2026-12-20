package framesvc

import (
	"fmt"

	"github.com/nicois/prox/pkg/hooks"
)

// RelayObserver turns prox's typed lifecycle events into audit rows. The
// upstream dial failure and the client's TLS alert are the two facts a
// residual connection-failure report needs, and neither reached any
// shareable artifact before: prox's journal is not in a bundle or a
// report. Other event kinds stay out of the audit log.
type RelayObserver struct {
	audit func(kind, detail string)
}

// NewRelayObserver wires an observer whose audit sink receives
// ("upstream-fail", …) and ("tls-alert", …) rows.
func NewRelayObserver(audit func(kind, detail string)) *RelayObserver {
	return &RelayObserver{audit: audit}
}

// ---------- hooks.Hook (observe-only stubs) ----------

// Name implements hooks.Hook.
func (o *RelayObserver) Name() string { return "relay-observer" }

// Filter implements hooks.Hook: every connection — the lifecycle events
// carry their own context.
func (o *RelayObserver) Filter() hooks.Match { return hooks.Match{} }

// OnOpen implements hooks.Hook: nothing to decide.
func (o *RelayObserver) OnOpen(*hooks.Conn, *hooks.HookConn) hooks.Result { return hooks.Result{} }

// OnData implements hooks.Hook: nothing to modify.
func (o *RelayObserver) OnData(*hooks.Conn, hooks.Dir, []byte) hooks.Result { return hooks.Result{} }

// OnClose implements hooks.Hook: leg ends are audited by the frame
// service's flow-close rows already.
func (o *RelayObserver) OnClose(*hooks.Conn, string) {}

// ---------- hooks.EventObserver ----------

// OnEvent implements hooks.EventObserver: synchronous, one audit insert
// per row, no blocking beyond that.
func (o *RelayObserver) OnEvent(c *hooks.Conn, e hooks.Event) {
	switch e.Kind {
	case hooks.UpstreamConnectFailed:
		o.audit("upstream-fail", fmt.Sprintf("%s %s", c.ID, e.Detail))
	case hooks.TLSAlert:
		o.audit("tls-alert", fmt.Sprintf("%s %s %s", c.ID, e.Dir, e.Detail))
	case hooks.HoldWatermark, hooks.UpstreamClose, hooks.ClientClose, hooks.Drain:
		// lifecycle noise: the frame service's flow rows already cover it
	}
}
