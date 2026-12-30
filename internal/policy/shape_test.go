package policy

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"foxesslocal/internal/frame"
)

// inBandChunk is a firmware frame as the cloud pushes it (profile §6):
// ID(5) + sequence (BE16) + data. The cloud picks the ID.
func inBandChunk(id [5]byte, seq, dataLen int) []byte {
	p := append(id[:], byte(seq>>8), byte(seq)) //nolint:gosec // G115: small test sequence numbers
	return append(p, make([]byte, dataLen)...)
}

func decideFull(f frame.Frame) Verdict {
	k, _ := frame.Decode(f)
	return Decide(Posture{Mode: ModeFull}, f, k)
}

// TestFullHoldsFirmwareWithACommandLikeID (C-002): the frame class keys
// on the first payload bytes, and an in-band firmware frame starts with
// an ID the cloud picks. One that reads as a Modbus request or a serial
// query must still be held in full mode: only the exact shape passes.
func TestFullHoldsFirmwareWithACommandLikeID(t *testing.T) {
	ids := map[string][5]byte{
		"fn10":   {0x01, 0x10, 0xbb, 0x8c, 0x00},
		"fn06":   {0x01, 0x06, 0xbb, 0x8c, 0x00},
		"fn03":   {0x01, 0x03, 0xbb, 0x8c, 0x00},
		"fn04":   {0x01, 0x04, 0xbb, 0x8c, 0x00},
		"serial": {'6', '0', 'K', 'B', '1'},
	}
	for name, id := range ids {
		// the announcement, a serial-query-sized tail, a last and a full chunk
		for _, n := range []int{21, 50, 838, 1024} {
			for _, seq := range []int{0, 1, 260} {
				v := decideFull(frame.Frame{Device: [4]byte{0x17}, Payload: inBandChunk(id, seq, n)})
				require.Equal(t, ActionDrop, v.Action, "%s seq %d data %d", name, seq, n)
				require.Contains(t, v.Reason, "maintenance window")
			}
		}
	}
}

// TestFullPassesExactShapes: what the cloud really sends still passes.
func TestFullPassesExactShapes(t *testing.T) {
	for name, f := range map[string]frame.Frame{
		"read":         {Device: [4]byte{0x11}, Payload: mbPDU(0x03, 48010, 80)},
		"input read":   {Device: [4]byte{0x11}, Payload: mbPDU(0x04, 31000, 125)},
		"write one":    {Device: [4]byte{0x12}, Payload: mbPDU(0x06, 49203, 1)},
		"write many":   {Device: [4]byte{0x12}, Payload: mbPDU(0x10, 41021, 0, 0, 99)},
		"write max":    {Device: [4]byte{0x12}, Payload: mbPDU(0x10, 48010, 0, make([]byte, 246)...)},
		"serial query": {Device: [4]byte{0x17}, Payload: serialQuery()},
	} {
		v := decideFull(f)
		require.Equal(t, ActionPass, v.Action, "%s: %s", name, v.Reason)
	}
}

// serialQuery is the cloud's 57 B query: a serial number, then binary.
func serialQuery() []byte {
	return append([]byte("60KB10EXAMPLE01"), make([]byte, 42)...)
}

// TestFullHoldsMalformedModbus: wrong lengths, counts outside the Modbus
// limits, and the response bit on a request.
func TestFullHoldsMalformedModbus(t *testing.T) {
	many := mbPDU(0x10, 41021, 0, 0, 99)
	wrongCount := slices.Clone(many)
	wrongCount[6]++
	for name, f := range map[string]frame.Frame{
		"short read":    {Payload: mbPDU(0x03, 48010, 80)[:5]},
		"long read":     {Payload: append(mbPDU(0x03, 48010, 80), 0)},
		"zero read":     {Payload: mbPDU(0x03, 48010, 0)},
		"oversize read": {Payload: mbPDU(0x03, 48010, 126)},
		"long fn06":     {Payload: append(mbPDU(0x06, 49203, 1), 0)},
		"empty fn10":    {Payload: mbPDU(0x10, 41021, 0)},
		"oversize fn10": {Payload: mbPDU(0x10, 48010, 0, make([]byte, 248)...)},
		"long fn10":     {Payload: append(slices.Clone(many), 0)},
		"byte count":    {Payload: wrongCount},
	} {
		require.Equal(t, ActionDrop, decideFull(f).Action, name)
	}
	resp := frame.Frame{Device: [4]byte{0x92}, Payload: many}
	require.Equal(t, ActionDrop, Decide(Posture{Mode: ModeFull}, resp, frame.KindMbWrite).Action)
}
