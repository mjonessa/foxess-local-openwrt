package frame

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func fuzzRaw(_ testing.TB, start byte, dev [4]byte, fn byte, payload []byte) []byte {
	body := make([]byte, 0, frameOverhead+len(payload))
	body = append(body, dev[:]...)
	body = append(body, fn, byte(len(payload)>>8), byte(len(payload))) //nolint:gosec // G115: payloads are bounded by the fuzz input
	body = append(body, payload...)
	crc := CRC16(body)
	raw := make([]byte, 0, frameOverhead+len(payload))
	raw = append(raw, start, start)
	raw = append(raw, body...)
	raw = append(raw, byte(crc), byte(crc>>8)) //nolint:gosec // G115: crc is a uint16
	term := termByte(start)
	return append(raw, term, term)
}

func checkSplitFrame(t *testing.T, data []byte, fr Frame) {
	t.Helper()
	{
		if fr.Off < 1000 || fr.Off+int64(len(fr.Raw)) > 1000+int64(len(data)) {
			t.Fatalf("frame off %d raw %d outside input", fr.Off, len(fr.Raw))
		}
		if !bytes.Equal(fr.Raw, data[fr.Off-1000:fr.Off-1000+int64(len(fr.Raw))]) {
			t.Fatalf("frame raw does not match input at offset")
		}
		if len(fr.Payload) != len(fr.Raw)-frameOverhead {
			t.Fatalf("payload len %d raw %d", len(fr.Payload), len(fr.Raw))
		}
		// CRC and terminator must be valid for every accepted frame.
		if CRC16(fr.Raw[devOff:payloadOff+len(fr.Payload)]) != binary.LittleEndian.Uint16(fr.Raw[payloadOff+len(fr.Payload):]) {
			t.Fatalf("accepted frame with bad CRC")
		}
		if fr.Raw[0] != fr.Raw[1] || (fr.Raw[0] != startE && fr.Raw[0] != startF) {
			t.Fatalf("accepted frame with bad markers")
		}
		// Re-splitting a lone accepted frame yields exactly it.
		again, c2 := Split(fr.Raw, 0)
		if len(again) != 1 || c2 != len(fr.Raw) || !bytes.Equal(again[0].Raw, fr.Raw) {
			t.Fatalf("re-split mismatch: %d frames consumed %d", len(again), c2)
		}
	}
}

func FuzzSplit(f *testing.F) {
	tele := make([]byte, 150)
	tele[35] = 1
	f.Add(fuzzRaw(nil, 0x7e, [4]byte{0x11, 0x6a, 1, 2}, 0x10, tele))
	f.Add([]byte("junk\x7e\x7e\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		frames, consumed := Split(data, 1000)
		if consumed < 0 || consumed > len(data) {
			t.Fatalf("consumed %d out of bounds for len %d", consumed, len(data))
		}
		prev := int64(-1)
		for _, fr := range frames {
			checkSplitFrame(t, data, fr)
			if fr.Off <= prev {
				t.Fatalf("frame offsets not increasing: %d after %d", fr.Off, prev)
			}
			prev = fr.Off
		}
		if len(frames) > 0 {
			last := frames[len(frames)-1]
			if int64(consumed) < last.Off-1000+int64(len(last.Raw)) {
				t.Fatalf("consumed %d behind last frame end", consumed)
			}
		}
	})
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{0x11, 0x6a, 0, 0}, make([]byte, 150))
	f.Add([]byte{0x06, 0x6a, 0, 0}, make([]byte, 135))
	f.Add([]byte{0x01, 0x00, 0x00, 0x00}, []byte{0x01, 0x03, 0, 0, 0, 1})
	f.Fuzz(func(t *testing.T, dev []byte, payload []byte) {
		var d [4]byte
		copy(d[:], dev)
		kind, p := Decode(Frame{Raw: payload, Device: d, Payload: payload})
		if kind == "" {
			t.Fatalf("empty kind")
		}
		if len(p) != len(payload) {
			t.Fatalf("Decode returned payload len %d, want %d", len(p), len(payload))
		}
	})
}

func FuzzParseModbus(f *testing.F) {
	f.Add([]byte{0x01, 0x03, 0x9c, 0x28, 0x00, 0x01})
	f.Add([]byte{0x01, 0x10, 0xbb, 0x80, 0x00, 0x02, 0x04, 0, 1, 0, 2})
	f.Add([]byte{0x01, 0x06, 0xa0, 0x28, 0, 1})
	f.Fuzz(func(t *testing.T, p []byte) {
		m, err := ParseModbus(p)
		if err != nil {
			return
		}
		switch m.Fn {
		case 0x03, 0x04, 0x06:
			if len(p) != 6 || m.Addr < 0 || m.Count < 0 || m.Value < 0 {
				t.Fatalf("bad fn%02x parse %+v from %x", m.Fn, m, p)
			}
		case 0x10:
			if len(m.Data) != 2*m.Count || m.Count < 0 {
				t.Fatalf("fn10 data len %d count %d", len(m.Data), m.Count)
			}
		default:
			t.Fatalf("unexpected fn %02x", m.Fn)
		}
	})
}

func FuzzParseTele(f *testing.F) {
	p := make([]byte, 150)
	binary.BigEndian.PutUint32(p[35:], 100)
	binary.BigEndian.PutUint32(p[39:], 40)
	binary.BigEndian.PutUint32(p[43:], 30)
	binary.BigEndian.PutUint32(p[59:], 70)
	binary.BigEndian.PutUint32(p[67:], 10)
	f.Add(p)
	f.Fuzz(func(t *testing.T, p []byte) {
		tl, err := ParseTele(p)
		if err != nil {
			return
		}
		if len(p) != teleLen {
			t.Fatalf("ok for len %d", len(p))
		}
		if tl.IDGrid != int(tl.Grid)-int(tl.Haus)-int(tl.Batt)+int(tl.Sol) {
			t.Fatalf("IDGrid mismatch")
		}
		if tl.IDAcport != int(tl.Acport)-int(tl.Sol)+int(tl.Batt) {
			t.Fatalf("IDAcport mismatch")
		}
	})
}

func FuzzParseWrapper(f *testing.F) {
	inner := fuzzRaw(nil, 0x7f, [4]byte{0x02, 0x6a, 1, 2}, 0x10, make([]byte, 425))
	p := make([]byte, wrapperLen)
	p[0] = 0x6a
	copy(p[wrapperPrefix:], inner)
	f.Add(p)
	f.Fuzz(func(t *testing.T, p []byte) {
		w, err := ParseWrapper(p)
		if err != nil {
			return
		}
		if len(p) != wrapperLen || w.InnerPlen < 0 || wrapperPrefix+frameOverhead+w.InnerPlen != wrapperLen {
			t.Fatalf("bad wrapper %+v len %d", w, len(p))
		}
	})
}

func FuzzParseSnap61(f *testing.F) {
	f.Add(make([]byte, 626))
	f.Fuzz(func(t *testing.T, p []byte) {
		s, err := ParseSnap61(p)
		if err != nil {
			return
		}
		if len(p) != snap61Total || len(s.SN) != snap61SNLen {
			t.Fatalf("bad snap61 len %d sn %d", len(p), len(s.SN))
		}
		if len(s.BusVoltage) > snap61ModN {
			t.Fatalf("too many bus voltages %d", len(s.BusVoltage))
		}
		for _, v := range s.TLV {
			if len(v) != snap61TLVValLen {
				t.Fatalf("TLV value len %d", len(v))
			}
		}
	})
}

func FuzzParseFwTask(f *testing.F) {
	f.Add([]byte{0x00, 0x01, ' ', ' ', ' ', ' ', 0x10, 0, 5, 0, 0})
	body, _ := json.Marshal(map[string]json.RawMessage{"task_type": json.RawMessage(`"upgrade"`), "data": json.RawMessage(`{"mcu_type":"master","url":"http://example/x","filename":"f.bin","crc":1,"size":2}`)}) //nolint:errchkjson // fixed seed payload
	f.Add(append([]byte{0x00, 0x01, ' ', ' ', ' ', ' ', 0x10}, body...))
	f.Fuzz(func(t *testing.T, p []byte) {
		task, ok := ParseFwTask(p)
		if !ok {
			return
		}
		if task.MCU == "" || task.Size < 0 || task.CRC < 0 {
			t.Fatalf("bad fw task %+v", task)
		}
	})
}
