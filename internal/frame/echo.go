package frame

// WriteEcho builds the inverter's write echo for req on the c2s wire:
// 0x7e framing, the six-byte PDU echo (fn06: the request PDU; fn10:
// unit, fn, address, count), the request's device with the response bit
// set (0x12 -> 0x92 on every observed write), envelope fn fn, the CRC
// over [2:9+plen] little-endian, and the 0xe7 terminator. These are the
// bytes the cloud accepts as a confirmed write (profile §5; the
// gateway's request router correlates an echo by the echoed device tail
// and the lead's response bit). A request whose PDU is shorter than the
// echo window yields nil — the caller's guard, not a slice panic.
func WriteEcho(req Frame, fn byte) []byte {
	pdu := req.Payload
	if len(pdu) < echoLen {
		return nil
	}
	if len(pdu) > echoLen {
		pdu = pdu[:echoLen]
	}
	body := make([]byte, 0, frameOverhead+len(pdu))
	body = append(body, start7e...)
	// The echo's device lead is the request's with the response bit set
	// (0x12 -> 0x92 on every observed write): the cloud correlates an
	// answer by the echoed tail and the lead's bit, not by a fixed value.
	body = append(body, req.Device[0]|respBit, req.Device[1], req.Device[2], req.Device[3])
	body = append(body, fn)
	plen := plenBytes(len(pdu))
	body = append(body, plen[:]...)
	body = append(body, pdu...)
	crc := crcBytes(CRC16(body[2:]))
	body = append(body, crc[:]...)
	term := termByte(startE)
	body = append(body, term, term)
	return body
}
