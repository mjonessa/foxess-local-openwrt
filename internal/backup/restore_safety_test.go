package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/config"
	"foxesslocal/internal/store"
)

// madeBackup is an archive of a freshly seeded state.
func madeBackup(t *testing.T) string {
	t.Helper()
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := Backup(cfg, cfgPath, out, "test"); err != nil {
		t.Fatal(err)
	}
	return out
}

// tree is every file under the state directory and its content.
func tree(t *testing.T, cfg *config.Config) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(cfg.StateDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // G304: the test's own directory
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRestoreAllOrNothing: when one file cannot be put in place, every
// file is as it was, and nothing half-restored is left behind.
func TestRestoreAllOrNothing(t *testing.T) {
	archive := madeBackup(t)
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	if err := os.WriteFile(cfg.Tokens.Path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, cfg)
	calls := 0
	renameFile = func(from, to string) error {
		// the fourth file that would go live fails
		if strings.HasSuffix(from, restoringSuffix) {
			if calls++; calls == 4 {
				return os.ErrPermission
			}
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { renameFile = os.Rename })
	if err := Restore(cfg, cfgPath, archive, true, time.Now()); err == nil {
		t.Fatal("the failure was swallowed")
	}
	after := tree(t, cfg)
	if len(after) != len(before) {
		t.Errorf("%d files, %d before", len(after), len(before))
	}
	for p, want := range before {
		if after[p] != want {
			t.Errorf("%s changed", filepath.Base(p))
		}
	}
}

// TestReplacedDatabaseKeepsItsWAL: the database set aside is whole: rows
// still in its write-ahead log go with it, under the name SQLite expects.
func TestReplacedDatabaseKeepsItsWAL(t *testing.T) {
	archive := madeBackup(t)
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	if err := os.WriteFile(cfg.Store.Path+"-wal", []byte("recent rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(cfg, cfgPath, archive, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	kept, err := filepath.Glob(cfg.Store.Path + asideInfix + "*-wal")
	if err != nil || len(kept) != 1 {
		t.Fatalf("the old write-ahead log was not kept: %v %v", kept, err)
	}
	if _, err := os.Stat(strings.TrimSuffix(kept[0], "-wal")); err != nil {
		t.Fatal("the old database is not beside its log")
	}
	if _, err := os.Stat(cfg.Store.Path + "-wal"); !os.IsNotExist(err) {
		t.Fatal("the old log would be replayed over the restored database")
	}
}

// TestRestoreTouchesOnlyWritableDirs: the service's user can write its
// state directory and nothing above it.
func TestRestoreTouchesOnlyWritableDirs(t *testing.T) {
	archive := madeBackup(t)
	cfg, _ := testCfg(t)
	seedState(t, cfg)
	cfgDir := t.TempDir() // the config lives elsewhere (/etc/foxess-local)
	parent := filepath.Dir(cfg.StateDir)
	archiveDir := filepath.Dir(archive)
	for _, d := range []string{parent, archiveDir} {
		if err := os.Chmod(d, 0o500); err != nil { //nolint:gosec // G302: a read-only directory is the point
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) }) //nolint:gosec // G302: so the test directory can be removed
	}
	if err := Restore(cfg, filepath.Join(cfgDir, "config.toml"), archive, true, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// TestLargeDatabaseRestores: what can be backed up can be restored; only
// the free space limits the database's size.
func TestLargeDatabaseRestores(t *testing.T) {
	if err := checkEntrySize(archiveDBName, 4<<30, 100<<30); err != nil {
		t.Errorf("a 4 GB database with 100 GB free: %v", err)
	}
	if checkEntrySize(archiveDBName, 4<<30, 1<<30) == nil {
		t.Error("a 4 GB database with 1 GB free was accepted")
	}
	if checkEntrySize(archiveTokensName, maxSmallFile+1, 100<<30) == nil {
		t.Error("an absurd token file was accepted")
	}
	if checkEntrySize(archiveDBName, -1, 100<<30) == nil {
		t.Error("a negative size was accepted")
	}
}

// TestRestoredSchemaIsTheStores: the newest schema comes from the
// migrations themselves.
func TestRestoredSchemaIsTheStores(t *testing.T) {
	cfg, _ := testCfg(t)
	seedState(t, cfg)
	v, err := schemaVersion(cfg.Store.Path)
	if err != nil || v != store.LatestSchema() {
		t.Fatalf("a new database has schema v%d, LatestSchema says v%d (%v)", v, store.LatestSchema(), err)
	}
}
