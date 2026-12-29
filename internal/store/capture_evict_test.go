package store

import (
	"testing"

	"github.com/nicois/prox/pkg/capture"
	"github.com/stretchr/testify/require"
)

// TestFinishedStreamsLeaveMemory: once a stream's rows are queued, the
// registry and the store's sequence counters forget it. Without it every
// closed connection stayed in memory for the life of the process.
func TestFinishedStreamsLeaveMemory(t *testing.T) {
	s := newTestStore(t)
	reg := capture.NewRegistry()
	s.AttachRegistry(reg)
	for _, id := range []string{"a", "b", "c"} {
		st := reg.Open(capture.CloseInfo{ID: id})
		st.Record(capture.Chunk{Dir: capture.DirC2S, TS: testBase, Len: 1, Decision: capture.Forwarded})
		st.Record(capture.Chunk{Dir: capture.DirC2S, TS: testBase, Len: 2, Decision: capture.Forwarded})
		st.Finish(testCauseEOF)
	}
	s.WaitStreams()
	for _, id := range []string{"a", "b", "c"} {
		require.Nil(t, reg.Get(id), id)
	}
	s.Flush()
	s.mu.Lock()
	seqs := len(s.chunkSeq)
	s.mu.Unlock()
	require.Zero(t, seqs)
	var n int
	require.NoError(t, s.db.QueryRow(`SELECT COUNT(*) FROM chunks`).Scan(&n))
	require.Equal(t, 6, n, "every chunk was persisted before the stream left")
}
