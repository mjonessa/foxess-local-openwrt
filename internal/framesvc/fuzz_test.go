package framesvc

import (
	"bytes"
	"testing"
	"time"

	"foxesslocal/internal/frame"
)

func fuzzBuildRaw(start byte, dev [4]byte, fn byte, payload []byte) []byte {
	body := make([]byte, 0, testFrameOverhead+len(payload))
	body = append(body, dev[:]...)
	body = append(body, fn, byte(len(payload)>>8), byte(len(payload))) //nolint:gosec // G115: payloads are bounded by the fuzz input
	body = append(body, payload...)
	crc := frame.CRC16(body)
	raw := make([]byte, 0, testFrameOverhead+len(payload))
	raw = append(raw, start, start)
	raw = append(raw, body...)
	raw = append(raw, byte(crc), byte(crc>>8)) //nolint:gosec // G115: crc is a uint16
	term := (start&0x0f)<<4 | start>>4
	return append(raw, term, term)
}

func FuzzReasm(f *testing.F) { //nolint:gocognit // chunking invariance checks
	stream := append(fuzzBuildRaw(startC2S, devInv, fnData, []byte{1, 2, 3}), fuzzBuildRaw(startC2S, devInv, fnData, []byte{4, 5})...)
	f.Add(stream)
	f.Add([]byte("garbage\x7e"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		// Feed whole and byte-by-byte: identical frames and residue.
		whole := newReasm()
		ws := whole.Feed(data)
		_, wholeOff := whole.Residue()
		by := newReasm()
		var gs []frame.Frame
		for _, b := range data {
			gs = append(gs, by.Feed([]byte{b})...)
		}
		res, off := by.Residue()
		if len(gs) != len(ws) {
			t.Fatalf("chunking changed frames: %d vs %d", len(gs), len(ws))
		}
		for i := range ws {
			if !bytes.Equal(gs[i].Raw, ws[i].Raw) || gs[i].Off != ws[i].Off {
				t.Fatalf("chunking changed frame %d", i)
			}
		}
		if off != wholeOff || !bytes.Equal(res, mustResidue(t, whole)) {
			t.Fatalf("residue differs by chunking: off %d vs %d", off, wholeOff)
		}
		if off < 0 || off > int64(len(data)) {
			t.Fatalf("residue offset %d out of bounds", off)
		}
		// Frame offsets lie inside the input.
		for _, fr := range ws {
			if fr.Off < 0 || fr.Off+int64(len(fr.Raw)) > int64(len(data)) {
				t.Fatalf("frame outside input")
			}
		}
	})
}

func mustResidue(t *testing.T, r *reasm) []byte {
	t.Helper()
	res, _ := r.Residue()
	return res
}

// FuzzReasmUpstream checks the cloud-bound rebuild: every input byte up
// to settled appears exactly once in the output, except top-level frames
// marked as this app's own answers, which are removed.
func expectedUpstream(data []byte, frames []frame.Frame, askers []asker, upOff int64) []byte {
	var exp []byte
	cursor := int64(0)
	var eEnd int64
	for i, fr := range frames {
		if fr.Off < eEnd {
			continue
		}
		eEnd = fr.Off + int64(len(fr.Raw))
		if askers[i] != askerLocal {
			continue
		}
		exp = append(exp, data[cursor:fr.Off]...)
		cursor = fr.Off + int64(len(fr.Raw))
	}
	return append(exp, data[cursor:upOff]...)
}

func FuzzReasmUpstream(f *testing.F) {
	stream := append(fuzzBuildRaw(startC2S, devInv, fnData, []byte{1, 2, 3, 4, 5}), fuzzBuildRaw(startC2S, devInv, fnData, []byte{6, 7})...)
	f.Add(stream)
	f.Add([]byte("junk"))
	f.Fuzz(func(t *testing.T, data []byte) {
		fl := &flow{c2s: newReasm(), s2c: newReasm(), quit: make(chan struct{})}
		fl.up = append(fl.up, data...)
		frames := fl.c2s.Feed(data)
		askers := make([]asker, len(frames))
		for i := range askers {
			if i%2 == 0 {
				askers[i] = askerLocal
			} else {
				askers[i] = askerCloud
			}
		}
		out := (&Service{}).upstreamC2S(fl, frames, askers, fl.c2s.Settled())
		// Simpler exact check: out must be a subsequence obtained by
		// deleting exactly the local top-level frames from data[:upOff].
		rebuilt, consumed := frame.Split(data, 0)
		_ = rebuilt
		_ = consumed
		if len(out) > len(data) {
			t.Fatalf("upstream output longer than input")
		}
		exp := expectedUpstream(data, frames, askers, fl.upOff)
		if !bytes.Equal(out, exp) {
			t.Fatalf("upstream rebuild mismatch:\n got %x\nwant %x", out, exp)
		}
	})
}

func FuzzRoute(f *testing.F) {
	req := fuzzBuildRaw(startS2C, [4]byte{0x11, 1, 2, 3}, envFnS2C, []byte{0x01, 0x03, 0, 0x64, 0, 1})
	ans := fuzzBuildRaw(startC2S, [4]byte{0x91, 1, 2, 3}, fnData, []byte{0x01, 0x03, 0x02, 0, 1})
	f.Add(req, ans)
	f.Add([]byte{0x7e, 0x7e}, []byte{0x01})
	f.Fuzz(func(t *testing.T, reqBytes, ansBytes []byte) {
		r := &requests{}
		now := time.Unix(1000, 0)
		if frs, _ := frame.Split(reqBytes, 0); len(frs) > 0 {
			r.add(frs[0], askerCloud, now)
		}
		if ansFrs, _ := frame.Split(ansBytes, 0); len(ansFrs) > 0 {
			_ = r.route(ansFrs[0], now)
			_ = r.route(ansFrs[0], now) // second routing must not panic
		}
		if len(r.q) > 1 {
			t.Fatalf("queue grew beyond one added request")
		}
	})
}
