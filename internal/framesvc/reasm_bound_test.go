package framesvc

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestReasmBoundedWithoutFrames: a stream that never forms a frame (no
// marker, or markers whose frames never check out) keeps less than one
// maximal frame, however much arrives.
func TestReasmBoundedWithoutFrames(t *testing.T) {
	for name, chunk := range map[string][]byte{
		"no marker":   make([]byte, 4096),
		"bad markers": bytes.Repeat([]byte{0x7e, 0x7e, 0, 0, 0, 0, 0, 0, 1, 9, 9, 9, 9, 9}, 300),
	} {
		r := newReasm()
		total := int64(0)
		for range 100 {
			require.Empty(t, r.Feed(chunk), name)
			total += int64(len(chunk))
			b, off := r.Residue()
			require.Less(t, len(b), maxFrameLen, name)
			require.Equal(t, total, off+int64(len(b)), "%s: the offsets still tile the stream", name)
		}
	}
}

// TestReasmLargestFrameAfterNoise: the bound never costs a real frame,
// the largest one included, arriving in small chunks after noise.
func TestReasmLargestFrameAfterNoise(t *testing.T) {
	const noise = 200_000
	raw := mkFrame(t, startC2S, devInv, fnData, make([]byte, 0xffff))
	require.Len(t, raw, maxFrameLen)
	stream := append(make([]byte, noise), raw...)
	r := newReasm()
	got := 0
	for len(stream) > 0 {
		n := min(1400, len(stream))
		for _, f := range r.Feed(stream[:n]) {
			require.Equal(t, int64(noise), f.Off)
			require.True(t, bytes.Equal(raw, f.Raw))
			got++
		}
		stream = stream[n:]
	}
	require.Equal(t, 1, got)
}
