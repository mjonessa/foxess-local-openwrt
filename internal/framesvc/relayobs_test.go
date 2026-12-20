package framesvc

import (
	"testing"

	"github.com/nicois/prox/pkg/capture"
	"github.com/nicois/prox/pkg/hooks"
	"github.com/stretchr/testify/require"
)

// A relay event is an audit row, not just a journal line: the upstream
// dial failure and the client's TLS alert are the two facts a residual
// connection-failure report needs, and neither reached any artifact
// before (prox's journal only).
func TestRelayObserverAuditsUpstreamAndAlert(t *testing.T) {
	var got [][2]string
	obs := NewRelayObserver(func(kind, detail string) { got = append(got, [2]string{kind, detail}) })
	conn := &hooks.Conn{ID: "1797523123569-1"}

	obs.OnEvent(conn, hooks.Event{Kind: hooks.UpstreamConnectFailed, Detail: "dial tcp 8.209.116.72:14431: i/o timeout"})
	obs.OnEvent(conn, hooks.Event{Kind: hooks.TLSAlert, Dir: capture.DirC2S, Detail: "remote error: tls: access denied"})
	// lifecycle noise stays out of the audit log
	obs.OnEvent(conn, hooks.Event{Kind: hooks.HoldWatermark})
	obs.OnEvent(conn, hooks.Event{Kind: hooks.UpstreamClose, Detail: "io.EOF"})
	obs.OnEvent(conn, hooks.Event{Kind: hooks.ClientClose, Detail: "io.EOF"})
	obs.OnEvent(conn, hooks.Event{Kind: hooks.Drain})

	require.Len(t, got, 2)
	require.Equal(t, [2]string{"upstream-fail", "1797523123569-1 dial tcp 8.209.116.72:14431: i/o timeout"}, got[0])
	require.Equal(t, [2]string{"tls-alert", "1797523123569-1 c2s remote error: tls: access denied"}, got[1])
}
