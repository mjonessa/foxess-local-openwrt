package main

import (
	"net"
	"net/netip"

	"github.com/nicois/prox/pkg/hooks"
)

// notThroughGate is why a direct connection is refused.
const notThroughGate = "connected to this machine directly, not through the gate"

// admitGated refuses a connection to the inverter listener that did not
// come through the egress gate. The gate redirects the inverter's
// connection with its original destination intact (TPROXY), so that is
// the vendor cloud's address. A destination on this machine means the
// peer dialled the listener itself, which any LAN host can do: it could
// otherwise take the inverter's place, receive every command and feed
// false readings.
func admitGated(addrs func() ([]net.Addr, error)) func(*hooks.Conn) string {
	return func(c *hooks.Conn) string {
		dst, err := netip.ParseAddr(c.Dst)
		if err != nil {
			return "unreadable destination address"
		}
		dst = dst.Unmap()
		if dst.IsLoopback() || dst.IsUnspecified() {
			return notThroughGate
		}
		// read each time: the addresses change (DHCP)
		own, err := addrs()
		if err != nil {
			return "cannot tell whether it came through the gate: " + err.Error()
		}
		for _, a := range own {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap() == dst {
				return notThroughGate
			}
		}
		return ""
	}
}
