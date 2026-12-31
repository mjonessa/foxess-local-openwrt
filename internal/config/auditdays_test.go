package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"foxesslocal/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuditDaysDefaultAndExplicitZero(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	require.NoError(t, os.WriteFile(p, []byte(""), 0o600))
	cfg, err := config.Load(p)
	require.NoError(t, err)
	assert.Equal(t, 365, *cfg.Retention.AuditDays)

	p2 := filepath.Join(t.TempDir(), "c2.toml")
	require.NoError(t, os.WriteFile(p2, []byte("[retention]\naudit_days = 0\n"), 0o600))
	cfg2, err := config.Load(p2)
	require.NoError(t, err)
	assert.Equal(t, 0, *cfg2.Retention.AuditDays) // keep forever

	p3 := filepath.Join(t.TempDir(), "c3.toml")
	require.NoError(t, os.WriteFile(p3, []byte("[retention]\naudit_days = -1\n"), 0o600))
	_, err = config.Load(p3)
	require.Error(t, err)
}
