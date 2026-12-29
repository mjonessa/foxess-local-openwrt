package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"foxesslocal/internal/config"
	"foxesslocal/internal/store"

	// registers the pure-Go SQLite driver (pure-Go, C-006).
	_ "modernc.org/sqlite"
)

func testCfg(t *testing.T) (*config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(state, "certs"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StateDir: state,
		Server:   config.Server{HTTPListen: "127.0.0.1:0", InverterListen: "127.0.0.1:0"},
		Store:    config.Store{Path: filepath.Join(state, "foxess.db")},
		Tokens:   config.Tokens{Path: filepath.Join(state, "tokens.json")},
		Certs:    config.Certs{Manifest: filepath.Join(state, "certs", "cert-manifest.json")},
	}
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[server]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, cfgPath
}

func seedState(t *testing.T, cfg *config.Config) {
	t.Helper()
	s, err := store.Open(cfg.Store.Path, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting("test.key", "test.value"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Tokens.Path, []byte(`{"tokens":[]}`), 0o640); err != nil { //nolint:gosec // G306: exercises mode preservation
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Certs.Manifest, []byte(`{"anchor_kind":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg.Certs.Manifest), "cert.pem"), []byte("CERT"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg.Certs.Manifest), "key.pem"), []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
}

//nolint:gocognit,cyclop // seed, back up under load, restore, verify
func TestRoundTrip(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	// Write rows while the backup runs; the archive must stay
	// consistent regardless of timing.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		db, err := sql.Open("sqlite", "file:"+cfg.Store.Path+"?mode=rw&_pragma=busy_timeout(5000)")
		if err != nil {
			return
		}
		defer func() { _ = db.Close() }()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "live", "1")
		}
	})
	if err := Backup(cfg, cfgPath, out, "test"); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode = %v, err = %v", fi.Mode(), err)
	}
	// Restore into a fresh state.
	cfg2, cfgPath2 := testCfg(t)
	_ = cfgPath2
	if err := Restore(cfg2, cfgPath, out, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(cfg2.Store.Path, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	v, ok, err := s.Setting("test.key")
	if err != nil || !ok || v != "test.value" {
		t.Fatalf("restored setting = %q, %v", v, err)
	}
	if _, err := os.Stat(cfg2.Tokens.Path); err != nil {
		t.Fatal("tokens not restored")
	}
	if fi, _ := os.Stat(cfg2.Tokens.Path); fi.Mode().Perm() != 0o640 {
		t.Fatalf("tokens mode = %o, want 640", fi.Mode().Perm())
	}
	// Config goes beside the current one, never over it.
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), "config.toml")); err != nil {
		t.Fatal("original config missing")
	}
}

func TestBackupRefusesOverwrite(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := Backup(cfg, cfgPath, out, "test"); err != nil {
		t.Fatal(err)
	}
	if err := Backup(cfg, cfgPath, out, "test"); err == nil {
		t.Fatal("expected overwrite refusal")
	}
}

func makeArchive(t *testing.T, out string, files map[string][]byte, m Manifest) {
	t.Helper()
	f, err := os.Create(out) //nolint:gosec // test output path
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func manifestFor(files map[string][]byte, schema int) Manifest {
	m := Manifest{FormatVersion: FormatVersion, AppVersion: "test", SchemaVersion: schema, CreatedAt: time.Now().UTC()}
	for name, data := range files {
		sum := sha256.Sum256(data)
		m.Files = append(m.Files, File{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Mode: 0o600})
	}
	return m
}

func extractAll(t *testing.T, in string) map[string][]byte {
	t.Helper()
	f, err := os.Open(in) //nolint:gosec // G304: archive path is the CLI argument
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = data
	}
	return out
}

func TestRestoreCorruptedHash(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	good := filepath.Join(t.TempDir(), "good.tar.gz")
	if err := Backup(cfg, cfgPath, good, "test"); err != nil {
		t.Fatal(err)
	}
	files := extractAll(t, good)
	delete(files, "manifest.json")
	var m Manifest
	if err := json.Unmarshal(extractAll(t, good)["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	files["tokens.json"] = []byte(`{"tampered":true}`) // manifest hash now stale
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	makeArchive(t, bad, files, m)
	cfg2, _ := testCfg(t)
	if err := Restore(cfg2, cfgPath, bad, false, time.Now()); err == nil {
		t.Fatal("expected hash mismatch refusal")
	}
}

func TestRestoreTraversalEntry(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	good := filepath.Join(t.TempDir(), "good.tar.gz")
	if err := Backup(cfg, cfgPath, good, "test"); err != nil {
		t.Fatal(err)
	}
	files := extractAll(t, good)
	delete(files, "manifest.json")
	var m Manifest
	_ = json.Unmarshal(files["manifest.json"], &m)
	_ = m
	files["../evil"] = []byte("x")
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	makeArchive(t, bad, files, manifestFor(files, 16))
	cfg2, _ := testCfg(t)
	if err := Restore(cfg2, cfgPath, bad, false, time.Now()); err == nil {
		t.Fatal("expected traversal refusal")
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "evil")); err == nil {
		t.Fatal("traversal entry was written")
	}
}

func TestRestoreNewerSchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "db.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations(version INTEGER NOT NULL); INSERT INTO schema_migrations VALUES(999)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	data, err := os.ReadFile(dbPath) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"foxess.db": data}
	out := filepath.Join(t.TempDir(), "newer.tar.gz")
	makeArchive(t, out, files, manifestFor(files, 999))
	cfg, cfgPath := testCfg(t)
	if err := Restore(cfg, cfgPath, out, false, time.Now()); err == nil {
		t.Fatal("expected newer-schema refusal")
	}
}

func TestRestoreOverExisting(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	good := filepath.Join(t.TempDir(), "good.tar.gz")
	if err := Backup(cfg, cfgPath, good, "test"); err != nil {
		t.Fatal(err)
	}
	cfg2, _ := testCfg(t)
	seedState(t, cfg2) // existing data
	if err := Restore(cfg2, cfgPath, good, false, time.Now()); err == nil {
		t.Fatal("expected refusal without -force")
	}
	if err := Restore(cfg2, cfgPath, good, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg2.Store.Path); err != nil {
		t.Fatal("db not restored with -force")
	}
}

func TestRestoreRemovesStaleWAL(t *testing.T) {
	cfg, cfgPath := testCfg(t)
	seedState(t, cfg)
	good := filepath.Join(t.TempDir(), "good.tar.gz")
	if err := Backup(cfg, cfgPath, good, "test"); err != nil {
		t.Fatal(err)
	}
	cfg2, _ := testCfg(t)
	if err := os.WriteFile(cfg2.Store.Path+"-wal", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(cfg2, cfgPath, good, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg2.Store.Path + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("stale -wal survived restore: %v", err)
	}
	if _, err := os.Stat(cfg2.Store.Path + "-shm"); !os.IsNotExist(err) {
		t.Fatalf("stale -shm survived restore: %v", err)
	}
}
