package api

import (
	"encoding/json"
	"net/http"
	"runtime"
	"testing"
	"time"

	"foxesslocal/internal/frame"
	"foxesslocal/internal/gateway"
)

// The register read's request fields.
const (
	jsonFieldAddr  = "addr"
	jsonFieldCount = "count"
)

// TestPostRegistersRead: the register probe reads a register block
// through the gateway (fn04 here) and returns the device's values in
// address order — the live-value decode's instrument.
func TestPostRegistersRead(t *testing.T) {
	h := newHarness(t)
	h.inv.mu.Lock()
	h.inv.cur[31020] = 5523
	h.inv.cur[31021] = 0xFFF6
	h.inv.mu.Unlock()
	rr := h.do(t, httpPost, "/api/v1/registers/read", RoleInstaller, map[string]int{"fn": 4, jsonFieldAddr: 31020, jsonFieldCount: 2})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /registers/read: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
	var body registerReadResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body.Fn != 4 || body.Addr != 31020 || len(body.Registers) != 2 {
		t.Fatalf("body: %+v", body)
	}
	if body.Registers[0] != (registerValue{Addr: 31020, Value: 5523}) ||
		body.Registers[1] != (registerValue{Addr: 31021, Value: 0xFFF6}) {
		t.Fatalf("registers: %+v", body.Registers)
	}
	frs := h.inv.injected()
	if len(frs) != 1 {
		t.Fatalf("injected %d frames, want 1", len(frs))
	}
	if mb := checkMb(t, frs[0]); mb.Fn != 0x04 || mb.Addr != 31020 || mb.Count != 2 {
		t.Fatalf("frame: fn=%#x addr=%d count=%d", mb.Fn, mb.Addr, mb.Count)
	}
}

// TestPostRegistersReadRoles: an expert token reads any register; a
// standard one is refused, and so is a request without a token even
// with every page public. A refused read never reaches the inverter.
func TestPostRegistersReadRoles(t *testing.T) {
	h := newHarness(t)
	h.srv.info.PublicReadOnly = true
	h.srv.info.PublicAllPages = true
	body := map[string]int{"fn": 3, jsonFieldAddr: 31000, jsonFieldCount: 1}
	checkProblem(t, h.do(t, httpPost, "/api/v1/registers/read", "", body), http.StatusUnauthorized, "unauthorized")
	checkProblem(t, h.do(t, httpPost, "/api/v1/registers/read", RoleStandard, body), http.StatusForbidden, "insufficient_role")
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("refused reads injected %d frames", n)
	}
	if rr := h.do(t, httpPost, "/api/v1/registers/read", RoleExpert, body); rr.Code != http.StatusOK {
		t.Fatalf("expert: got %d, want 200 (body: %s)", rr.Code, rr.Body.String())
	}
}

// TestPostRegistersReadInvalid: the gateway's read validation surfaces
// as 400 before anything reaches the wire.
func TestPostRegistersReadInvalid(t *testing.T) {
	h := newHarness(t)
	rr := h.do(t, httpPost, "/api/v1/registers/read", RoleInstaller, map[string]int{"fn": 6, jsonFieldAddr: 31000, jsonFieldCount: 1})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("fn 6: got %d, want 400", rr.Code)
	}
	if n := len(h.inv.injected()); n != 0 {
		t.Fatalf("an invalid read injected %d frames", n)
	}
}

// TestCommandBehindPollSucceeds: an operator command arriving while a
// poll read is in flight queues behind it and completes — never a 409
// or a false "inverter offline".
func TestCommandBehindPollSucceeds(t *testing.T) {
	h := newHarness(t)
	h.inv.setAutoAck(false)
	pollID, err := h.gw.Submit(t.Context(), gateway.Command{
		Kind: gateway.KindRead, Params: map[gateway.Param]int{gateway.ParamFn: 3, gateway.ParamAddr: 31000, gateway.ParamCount: 1},
		Origin: gateway.OriginPoll,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.inv.setAutoAck(true)
	code := make(chan int, 1)
	go func() {
		rr := h.do(t, httpPut, "/api/v1/work-mode", RoleStandard, map[string]string{jsonFieldWorkMode: workModeFeedIn})
		code <- rr.Code
	}()
	// Wait until the work-mode command is queued behind the poll:
	// yield to the submitting goroutine instead of sleeping.
	deadline := time.Now().Add(5 * time.Second)
	for len(h.gw.Pending()) < 2 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if err := h.gw.Ack(pollID, frame.Frame{Device: invLead, Fn: 0x10, Payload: []byte{0x01, 0x03, 0x02, 0x00, 0x01}}); err != nil {
		t.Fatal(err)
	}
	if c := <-code; c != http.StatusOK {
		t.Fatalf("PUT /work-mode behind a poll: got %d, want 200", c)
	}
}

// TestReadRegistersNotStored: a register probe answers its caller and
// changes nothing else. Input registers (fn 4) share their numbers with
// the settings' holding registers, but not their meaning.
func TestReadRegistersNotStored(t *testing.T) {
	h := liveHarness(t)
	h.st.RecordRegisters(testBase, regWorkModeAddr, []uint16{0})
	before := h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil).Body.String()
	sub := h.bus.Subscribe()
	defer sub.Close()
	h.inv.setReg(regWorkModeAddr, 1)
	h.inv.setReg(regSlotTableAddr+10, 0)
	for addr, count := range map[int]int{regWorkModeAddr: 1, regSlotTableAddr: slotTableRegs} {
		rr := h.do(t, httpPost, "/api/v1/registers/read", RoleInstaller, map[string]int{"fn": 4, jsonFieldAddr: addr, jsonFieldCount: count})
		if rr.Code != http.StatusOK {
			t.Fatalf("read %d: %d %s", addr, rr.Code, rr.Body.String())
		}
	}
	if after := h.do(t, httpGet, "/api/v1/state", RoleReadOnly, nil).Body.String(); after != before {
		t.Errorf("/state changed:\n%s\nwas\n%s", after, before)
	}
	if n := len(sub.Events()); n != 0 {
		t.Errorf("%d events, want none", n)
	}
}
