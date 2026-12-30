package main

import (
	"errors"
	"net"
	"testing"

	"github.com/nicois/prox/pkg/hooks"
	"github.com/stretchr/testify/require"
)

// TestAdmitGated: only a connection whose original destination is
// another machine came through the gate.
func TestAdmitGated(t *testing.T) {
	own := func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.IPv4(192, 0, 2, 1), Mask: net.CIDRMask(24, 32)},
		}, nil
	}
	admit := admitGated(own)
	for dst, ok := range map[string]bool{
		"203.0.113.7":      true,
		"192.0.2.77":       true, // same network, another machine
		"192.0.2.1":        false,
		"::ffff:192.0.2.1": false,
		"127.0.0.1":        false,
		"127.8.8.8":        false,
		"0.0.0.0":          false,
		"":                 false,
	} {
		require.Equal(t, ok, admit(&hooks.Conn{Dst: dst}) == "", "dst %q", dst)
	}
	broken := admitGated(func() ([]net.Addr, error) { return nil, errors.New("netlink") })
	require.NotEmpty(t, broken(&hooks.Conn{Dst: "203.0.113.7"}), "unknown is refused; the inverter retries")
}
