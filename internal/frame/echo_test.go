package frame

import (
	"encoding/binary"
	"testing"
)

// reqWrite is the scheduler push's first write shape (profile §5): a
// fn10 write of the 48010 time-group table.
func reqWrite() Frame {
	return Frame{
		Device:  [4]byte{0x12, 0x53, 0xd8, 0x91},
		Fn:      0x65,
		Payload: []byte{0x01, 0x10, 0xbb, 0x8a, 0x00, 0x50, 0xa0, 0x00, 0x01, 0x0b},
	}
}

// TestWriteEcho pins the inverter's write echo on the wire (the frame
// the cloud accepts as a confirmed write): c2s framing (0x7e), device
// lead 0x92 carrying the request's tail, the six-byte PDU echo, the
// session envelope fn, and the CRC over [2:9+plen] little-endian.
func TestWriteEcho(t *testing.T) {
	req := reqWrite()
	raw := WriteEcho(req, 0x65)
	if len(raw) != 13+6 {
		t.Fatalf("len = %d, want %d", len(raw), 13+6)
	}
	if raw[0] != 0x7e || raw[1] != 0x7e {
		t.Fatalf("start = %x %x, want 7e7e", raw[0], raw[1])
	}
	if raw[2] != 0x92 || raw[3] != 0x53 || raw[4] != 0xd8 || raw[5] != 0x91 {
		t.Fatalf("device = %x, want 9253d891 (lead 0x92, echoed tail)", raw[2:6])
	}
	if raw[6] != 0x65 {
		t.Fatalf("envelope fn = %#x, want 0x65", raw[6])
	}
	if got := binary.BigEndian.Uint16(raw[7:9]); got != 6 {
		t.Fatalf("plen = %d, want 6", got)
	}
	if string(raw[9:15]) != string(req.Payload[:6]) {
		t.Fatalf("payload = %x, want %x", raw[9:15], req.Payload[:6])
	}
	if got, want := binary.LittleEndian.Uint16(raw[len(raw)-4:len(raw)-2]), CRC16(raw[2:len(raw)-4]); got != want {
		t.Fatalf("crc = %#x, want %#x", got, want)
	}
	if raw[len(raw)-2] != 0xe7 || raw[len(raw)-1] != 0xe7 {
		t.Fatalf("terminator = %x %x, want e7e7", raw[len(raw)-2], raw[len(raw)-1])
	}
}

// TestWriteEchoClass: Split reads the echo back as one complete frame
// and the class table calls it an mbecho — the codec's own view of the
// bytes the cloud will see.
func TestWriteEchoClass(t *testing.T) {
	frs, n := Split(WriteEcho(reqWrite(), 0x65), 0)
	if n != 19 || len(frs) != 1 {
		t.Fatalf("Split consumed %d bytes, %d frames", n, len(frs))
	}
	if k, _ := Decode(frs[0]); k != KindMbecho {
		t.Fatalf("class = %s, want mbecho", k)
	}
	// The lead follows the request's, not a fixed value: a 0x14-lead
	// write echoes as 0x94.
	other := WriteEcho(Frame{Device: [4]byte{0x14, 1, 2, 3}, Fn: 0x65, Payload: reqWrite().Payload}, 0x65)
	if other[2] != 0x94 || other[3] != 1 {
		t.Fatalf("lead = %x, want 94 (request dev | respBit)", other[2])
	}
}

// TestWriteEchoShortPayload: a PDU shorter than the echo window is never
// sliced past its end — the caller's guard, not a panic.
func TestWriteEchoShortPayload(t *testing.T) {
	defer func() {
		if recover() != nil {
			t.Fatal("WriteEcho panicked on a short payload")
		}
	}()
	_ = WriteEcho(Frame{Device: [4]byte{0x12, 1, 2, 3}, Fn: 0x65, Payload: []byte{0x01, 0x10}}, 0x65)
}
