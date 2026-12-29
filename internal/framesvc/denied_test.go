package framesvc

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDeniedFrameDoesNotShapeOurWrites: the envelope function and device
// field of this app's own writes are learned from the cloud's frames,
// but only from ones policy lets through.
func TestDeniedFrameDoesNotShapeOurWrites(t *testing.T) {
	r := newRig(t, telemetryOnlyPosture())
	fl := &flow{c2s: newReasm(), s2c: newReasm(), quit: make(chan struct{})}
	write := mkFrame(t, startS2C, [4]byte{0x12, 9, 9, 9}, 0x77, []byte{1, 6, 0xc0, 0x33, 0, 1})
	res := r.svc.onDataS2C("c", fl, write)
	require.Empty(t, res.Data, "telemetry_only drops the write")
	require.False(t, fl.fnSet)
	require.False(t, fl.devSet)
	r.svc.onDataS2C("c", fl, mbreadS2C(t))
	require.True(t, fl.fnSet)
	require.EqualValues(t, envFnS2C, fl.envFn)
	require.Equal(t, devS2C, fl.dev)
}
