package deploy

import (
	"strings"
	"testing"
)

// TestGateDropsDNSAndNTPByDefault: neither is needed, and each is a way
// out of the gate, so only gate.env opens them.
func TestGateDropsDNSAndNTPByDefault(t *testing.T) {
	const script = "bash apply-gate.sh up; nft list ruleset"
	out := gateNS(t, gateEnv(t, "02:00:00:00:00:01"), script)
	for _, open := range []string{"dport 53 ", "dport 123 ", "@"} {
		if strings.Contains(out, open) {
			t.Errorf("default gate contains %q:\n%s", open, out)
		}
	}
	out = gateNS(t, append(gateEnv(t, "02:00:00:00:00:01"), "ALLOW_NTP=1"), script)
	if strings.Count(out, "udp dport 123 ") != 2 || strings.Contains(out, "dport 53 ") {
		t.Errorf("ALLOW_NTP=1 must open NTP alone, by address and MAC:\n%s", out)
	}
	out = gateNS(t, append(gateEnv(t, ""), "ALLOW_DNS=1"), script)
	if strings.Count(out, "dport 53 ") != 2 || strings.Contains(out, "dport 123 ") {
		t.Errorf("ALLOW_DNS=1 must open DNS alone:\n%s", out)
	}
}

// TestGateDropsDirectConnections: another machine on the network cannot
// reach the inverter listener by dialling this machine's address; the
// inverter's redirected connection still arrives (the listener accepts
// one connection: the first to get through).
func TestGateDropsDirectConnections(t *testing.T) {
	out := gateE2E(t, `
ip netns add lan
ip link add gw1 type veth peer name lan0
ip link set lan0 netns lan
ip addr add 198.51.100.1/24 dev gw1; ip link set gw1 up
ip -n lan addr add 198.51.100.20/24 dev lan0; ip -n lan link set lan0 up
`, `
if GATE_E2E_ROLE=dial GATE_E2E_DIAL=198.51.100.1:14431 ip netns exec lan $GATE_E2E_HELPER; then echo DIRECT-REACHED; fi
nft list chain ip foxess_gate input_deny
`)
	if strings.Contains(out, "DIRECT-REACHED") || strings.Contains(out, "E2E accepted 198.51.100.20") {
		t.Errorf("a direct connection reached the listener:\n%s", out)
	}
	if !strings.Contains(out, "E2E accepted 192.0.2.10 -> 203.0.113.7:14431") {
		t.Errorf("the inverter's redirected flow did not arrive:\n%s", out)
	}
}
