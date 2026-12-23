package framesvc

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/nicois/prox/pkg/capture"
	"github.com/stretchr/testify/require"

	"foxesslocal/internal/frame"
	"foxesslocal/internal/policy"
)

// synEchoBytes is the wire form of the echo the scenarios expect for
// pduWriteWM: the request's device with the response bit set, the
// six-byte PDU echo, the session envelope fn.
func synEchoBytes(t *testing.T) []byte {
	t.Helper()
	return mkFrame(t, startC2S, [4]byte{devS2C[0] | 0x80, devS2C[1], devS2C[2], devS2C[3]}, envFnS2C, pduWriteWM[:6])
}

// TestSynAckEchoesDroppedWrite: with the window open, a telemetry-mode
// write still reaches nowhere toward the inverter, but draws its
// six-byte echo toward the cloud so the push sequence continues
// (profile §5: abort-on-missing-ACK hides every block behind the drop).
func TestSynAckEchoesDroppedWrite(t *testing.T) {
	r := newRig(t, policy.Posture{Mode: policy.ModeTelemetryOnly})
	write := mkFrame(t, startS2C, devS2C, envFnS2C, pduWriteWM)
	echo := synEchoBytes(t)
	synctest.Test(t, func(t *testing.T) {
		upRelayEnd, upCloudEnd := chanpipePair(t)
		fl := r.startFlow(t, cloudPort, upRelayEnd, upCloudEnd)
		_, err := fl.client.Write(keepaliveFrame(t))
		require.NoError(t, err)
		r.rec.waitOpens(t, 1)
		require.NoError(t, r.svc.Open(time.Minute, "test"))
		_, err = upCloudEnd.Write(write)
		require.NoError(t, err)
		r.endFlow(t, fl, upCloudEnd, int64(keepaliveBytes)+int64(len(echo)))
		require.Contains(t, string(fl.upBytes), string(echo), "the echo rides the c2s wire")
	})
	r.st.Flush()
	inj, err := r.st.AuditFrames(decInjected, capture.DirC2S)
	require.NoError(t, err)
	require.Len(t, inj, 1, "one injected echo row")
	require.Equal(t, frame.KindMbecho, inj[0].Class)
	require.Equal(t, decInjected, string(inj[0].Decision))
	drops, err := r.st.AuditFrames(decDropped, capture.DirS2C)
	require.NoError(t, err)
	require.Len(t, drops, 1, "the write is still dropped toward the inverter")
	require.Contains(t, drops[0].Reason, reasonTelemetryDeny)
}

// TestSynAckInactiveStaysSilent: without the window, a dropped write
// draws nothing — the pre-existing behaviour, unchanged.
func TestSynAckInactiveStaysSilent(t *testing.T) {
	r := newRig(t, policy.Posture{Mode: policy.ModeTelemetryOnly})
	write := mkFrame(t, startS2C, devS2C, envFnS2C, pduWriteWM)
	synctest.Test(t, func(t *testing.T) {
		upRelayEnd, upCloudEnd := chanpipePair(t)
		fl := r.startFlow(t, cloudPort, upRelayEnd, upCloudEnd)
		_, err := fl.client.Write(keepaliveFrame(t))
		require.NoError(t, err)
		r.rec.waitOpens(t, 1)
		_, err = upCloudEnd.Write(write)
		require.NoError(t, err)
		r.endFlow(t, fl, upCloudEnd, keepaliveBytes)
	})
	r.st.Flush()
	inj, err := r.st.AuditFrames(decInjected, capture.DirC2S)
	require.NoError(t, err)
	require.Empty(t, inj, "no echo without the window")
}

// TestSynAckExpires: the window ends at its deadline — a write after
// the expiry draws silence again (virtual time, C-004).
func TestSynAckExpires(t *testing.T) {
	r := newRig(t, policy.Posture{Mode: policy.ModeTelemetryOnly})
	write := mkFrame(t, startS2C, devS2C, envFnS2C, pduWriteWM)
	synctest.Test(t, func(t *testing.T) {
		upRelayEnd, upCloudEnd := chanpipePair(t)
		fl := r.startFlow(t, cloudPort, upRelayEnd, upCloudEnd)
		_, err := fl.client.Write(keepaliveFrame(t))
		require.NoError(t, err)
		r.rec.waitOpens(t, 1)
		require.NoError(t, r.svc.Open(time.Second, "test"))
		time.Sleep(2 * time.Second) // virtual
		_, err = upCloudEnd.Write(write)
		require.NoError(t, err)
		r.endFlow(t, fl, upCloudEnd, keepaliveBytes)
	})
	r.st.Flush()
	inj, err := r.st.AuditFrames(decInjected, capture.DirC2S)
	require.NoError(t, err)
	require.Empty(t, inj, "an expired window echoes nothing")
}

// TestSynAckWindowState: the state getters answer the API seam —
// inactive nulls, then active with the deadline, then expired.
func TestSynAckWindowState(t *testing.T) {
	r := newRig(t, policy.Posture{Mode: policy.ModeTelemetryOnly})
	synctest.Test(t, func(t *testing.T) {
		require.False(t, r.svc.Active())
		require.True(t, r.svc.OpenedAt().IsZero())
		require.NoError(t, r.svc.Open(time.Minute, "test"))
		require.True(t, r.svc.Active())
		require.False(t, r.svc.ExpiresAt().IsZero())
		require.NoError(t, r.svc.Close("test"))
		require.False(t, r.svc.Active())
		require.ErrorIs(t, r.svc.Close("test"), ErrSynAckNotActive)
		require.ErrorIs(t, r.svc.Open(time.Hour, "test"), ErrSynAckTooLong)
	})
}
