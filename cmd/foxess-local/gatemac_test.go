package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"foxesslocal/internal/api"
)

// TestGateWarnsWithoutMAC: a gate that matches the inverter by address
// alone works, and says what it does not cover; a failing gate keeps its
// own message, and a host without gate.env gets no warning.
func TestGateWarnsWithoutMAC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gate.env")
	ok := api.Check{Title: "Egress gate", Status: api.CheckOK, Detail: "in place"}
	require.Equal(t, ok, warnWithoutMAC(ok, path), "no gate.env")
	for body, warns := range map[string]bool{
		"INVERTER_IP=192.0.2.10\nINVERTER_MAC=\n":                  true,
		"INVERTER_IP=192.0.2.10\n":                                 true,
		"INVERTER_IP=192.0.2.10\nINVERTER_MAC=02:00:00:00:00:01\n": false,
		"INVERTER_IP=\nINVERTER_MAC=\n":                            false,
	} {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		c := warnWithoutMAC(ok, path)
		require.Equal(t, warns, c.Status == api.CheckWarn, body)
		require.Equal(t, warns, c.Fix != "", body)
	}
	require.NoError(t, os.WriteFile(path, []byte("INVERTER_IP=192.0.2.10\n"), 0o600))
	bad := api.Check{Title: "Egress gate", Status: api.CheckFail, Detail: "rule loss"}
	require.Equal(t, bad, warnWithoutMAC(bad, path))
}
