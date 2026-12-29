package framesvc

import "foxesslocal/internal/frame"

// reasm is one direction's frame reassembler: chunks are arbitrary TCP
// boundaries (R1), so it accumulates bytes, splits complete frames with
// frame.Split, and retains at most one trailing partial frame. A bad CRC
// or terminator is never fatal (Split resynchronizes from the next byte).
// Bytes that never form a frame do not advance Split, so Feed bounds the
// residue itself: less than one maximal frame.
type reasm struct {
	buf []byte // trailing partial frame (retained between chunks)
	off int64  // bytes fully consumed: the base offset for the next Split
}

// newReasm returns an empty reassembler.
func newReasm() *reasm { return &reasm{} }

// Feed appends one chunk and returns the complete frames it contains, in
// stream order. Off is the start byte's offset in the direction stream.
func (r *reasm) Feed(chunk []byte) []frame.Frame {
	r.buf = append(r.buf, chunk...)
	frames, consumed := frame.Split(r.buf, r.off)
	// a frame still to complete starts within the last maxFrameLen-1
	// bytes; anything older belongs to none
	consumed = max(consumed, len(r.buf)-(maxFrameLen-1))
	r.off += int64(consumed)
	// Rebound the buffer to the retained residue so a large chunk (a
	// multi-MiB burst) does not pin its backing array for the flow's
	// lifetime.
	if rem := len(r.buf) - consumed; rem == 0 {
		r.buf = nil
	} else {
		r.buf = append([]byte(nil), r.buf[consumed:]...)
	}
	return frames
}

// maxFrameLen is the longest frame the 16-bit payload length allows.
const maxFrameLen = frameHeaderLen + 0xffff + frameTailLen

// Frame start markers (7e7e / 7f7f).
const (
	markE = 0x7e
	markF = 0x7f
)

// Settled is the stream offset before which no retained byte can belong
// to a frame still to complete: the first possible start marker in the
// residue (a marker pair, or a lone marker byte at the very end). The
// bytes before it are not a frame and never will be.
func (r *reasm) Settled() int64 {
	b := r.buf
	for i := range b {
		if b[i] != markE && b[i] != markF {
			continue
		}
		if i == len(b)-1 || b[i+1] == b[i] {
			return r.off + int64(i)
		}
	}
	return r.off + int64(len(b))
}

// Residue returns the trailing partial frame retained after the last
// chunk, and the stream offset where the retained bytes start.
func (r *reasm) Residue() ([]byte, int64) {
	return r.buf, r.off
}
