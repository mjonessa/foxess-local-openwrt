package backup

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"foxesslocal/internal/config"
	"foxesslocal/internal/store"

	// registers the pure-Go SQLite driver (pure-Go, C-006).
	_ "modernc.org/sqlite"
)

const (
	maxEntries   = 16
	maxFileBytes = 128 << 20
	maxTotal     = 512 << 20
)

// allowedNames is every archive entry besides manifest.json.
var allowedNames = map[string]bool{
	archiveDBName: true, archiveTokensName: true, archiveCertName: true,
	"cert.pem": true, "key.pem": true, "issuer-key.pem": true, archiveConfigName: true,
}

// Restore validates the archive at in completely — manifest, hashes,
// sizes, SQLite integrity, and schema age — before changing anything,
// then installs it into cfg's state. With force, existing files are
// kept aside under a timestamped name first; without it, any existing
// target refuses the restore. Stale -wal/-shm files are removed so a
// leftover WAL can never be replayed over the restored database. The
// config file is written beside the current one, never over it.
//
//nolint:gocognit,cyclop,gocyclo,funlen // validate, then install, then clean up: one ordered pass
func Restore(cfg *config.Config, cfgPath, in string, force bool, now time.Time) error {
	if err := ServiceInUse(cfg); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(in), ".restore-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	entries, err := extract(in, staging)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	m, err := validateManifest(staging, entries)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := checkDatabase(staging); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	ts := targets(cfg, cfgPath)
	var present []target
	for _, t := range ts {
		if t.archive == archiveConfigName {
			continue // never replaces the live config; handled separately
		}
		if _, ok := entries[t.archive]; !ok {
			continue
		}
		present = append(present, t)
	}
	for _, t := range present {
		if fileExists(t.path) && !force {
			return fmt.Errorf("restore: %s already exists: stop the service and use -force to replace it (kept aside first)", t.path)
		}
	}
	// Install: move replaced files aside first, then copy in.
	var aside string
	if force {
		aside = filepath.Join(filepath.Dir(cfg.StateDir), ".foxess-pre-restore-"+now.Format("20060102-150405"))
	}
	for _, t := range present {
		if err := os.MkdirAll(filepath.Dir(t.path), stateDirMode); err != nil {
			return err
		}
		if fileExists(t.path) {
			if err := moveAside(t.path, aside); err != nil {
				return err
			}
		}
		src := filepath.Join(staging, t.archive)
		if err := copyFile(src, t.path, fileMode(m, t.archive)); err != nil {
			return err
		}
	}
	// Stale WAL/SHM must go: replaying a WAL from the old database over
	// the restored one would corrupt it.
	for _, suf := range []string{"-wal", "-shm"} {
		_ = os.Remove(cfg.Store.Path + suf)
	}
	if _, ok := entries[archiveConfigName]; ok {
		if err := extractConfigBeside(cfgPath, filepath.Join(staging, archiveConfigName), now); err != nil {
			return err
		}
	}
	fmt.Printf("restore: installed %s (schema v%d) from %s\n", cfg.Store.Path, m.SchemaVersion, in)
	if aside != "" {
		fmt.Printf("restore: replaced files kept aside in %s\n", aside)
	}
	fmt.Println("restore: restart the service to use the restored state")
	return nil
}

func fileMode(m *Manifest, name string) os.FileMode {
	for _, f := range m.Files {
		if f.Name == name && f.Mode != 0 {
			return os.FileMode(f.Mode).Perm()
		}
	}
	return secretFileMode
}

// extract unpacks in into staging, rejecting anything but plain
// regular files with plain relative names, with bounded sizes.
//
//nolint:gocognit,cyclop,gocyclo,funlen // every entry is checked before it is written
func extract(in, staging string) (map[string]bool, error) {
	f, err := os.Open(in) //nolint:gosec // G304: archive path is the CLI argument
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	seen := map[string]bool{}
	var total int64
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(seen) >= maxEntries {
			return nil, fmt.Errorf("archive has more than %d entries", maxEntries)
		}
		name := hdr.Name
		if name != filepath.Base(name) || strings.Contains(name, "/") || strings.Contains(name, "\\") || name == ".." || name == "." || name == "" {
			return nil, fmt.Errorf("archive entry %q is not a plain relative name", name)
		}
		if name != manifestEntryName && !allowedNames[name] {
			return nil, fmt.Errorf("archive entry %q is not an expected file", name)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("archive entry %q is not a regular file", name)
		}
		if hdr.Size < 0 || hdr.Size > maxFileBytes {
			return nil, fmt.Errorf("archive entry %q has a bad size %d", name, hdr.Size)
		}
		total += hdr.Size
		if total > maxTotal {
			return nil, fmt.Errorf("archive exceeds %d bytes in total", maxTotal)
		}
		if seen[name] {
			return nil, fmt.Errorf("archive has duplicate entry %q", name)
		}
		seen[name] = true
		dst := filepath.Join(staging, name)                                             //nolint:gosec // name validated as a plain relative name above
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, secretFileMode) //nolint:gosec // name validated as a plain relative name into staging
		if err != nil {
			return nil, err
		}
		if _, err := io.CopyN(out, tr, hdr.Size); err != nil {
			_ = out.Close()
			return nil, fmt.Errorf("archive entry %q: %w", name, err)
		}
		if err := out.Close(); err != nil {
			return nil, err
		}
	}
	if !seen[manifestEntryName] {
		return nil, errors.New("archive has no manifest.json")
	}
	return seen, nil
}

// validateManifest checks the manifest's format version and every
// entry's hash and size.
//
//nolint:gocognit // each manifest record is verified in turn
func validateManifest(staging string, seen map[string]bool) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(staging, manifestEntryName)) //nolint:gosec // staging is the restore temp dir
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if m.FormatVersion != FormatVersion {
		return nil, fmt.Errorf("manifest format version %d, this binary supports %d", m.FormatVersion, FormatVersion)
	}
	if len(m.Files) == 0 {
		return nil, errors.New("manifest lists no files")
	}
	names := map[string]bool{}
	for _, fe := range m.Files {
		names[fe.Name] = true
		if fe.Name == manifestEntryName {
			return nil, errors.New("manifest must not list itself")
		}
		if !allowedNames[fe.Name] {
			return nil, fmt.Errorf("manifest lists unexpected file %q", fe.Name)
		}
		path := filepath.Join(staging, fe.Name)
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("manifest file %q missing from archive", fe.Name)
		}
		if info.Size() != fe.Size {
			return nil, fmt.Errorf("file %q: size %d, manifest says %d", fe.Name, info.Size(), fe.Size)
		}
		sum, err := sha256File(path)
		if err != nil {
			return nil, err
		}
		if sum != fe.SHA256 {
			return nil, fmt.Errorf("file %q: SHA-256 mismatch (archive is corrupt or tampered)", fe.Name)
		}
	}
	for name := range seen {
		if name != manifestEntryName && !names[name] {
			return nil, fmt.Errorf("archive entry %q is not in the manifest", name)
		}
	}
	return &m, nil
}

// checkDatabase runs an integrity check and refuses a schema newer
// than this binary supports.
func checkDatabase(staging string) error {
	dbPath := filepath.Join(staging, archiveDBName)
	if !fileExists(dbPath) {
		return errors.New("archive has no foxess.db")
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var row string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&row); err != nil {
		return err
	}
	if row != "ok" {
		return fmt.Errorf("database integrity_check: %s", row)
	}
	sv, err := schemaVersion(dbPath)
	if err != nil {
		return err
	}
	if sv > store.LatestSchemaVersion {
		return fmt.Errorf("database schema v%d is newer than this binary supports (v%d): restore with a newer foxess-local", sv, store.LatestSchemaVersion)
	}
	return nil
}

func moveAside(path, aside string) error {
	if aside == "" {
		return nil
	}
	if err := os.MkdirAll(aside, stateDirMode); err != nil {
		return err
	}
	dst := filepath.Join(aside, filepath.Base(path))
	if err := os.Rename(path, dst); err != nil {
		// Cross-filesystem: fall back to copy + remove.
		if err := copyFile(path, dst, secretFileMode); err != nil {
			return err
		}
		return os.Remove(path)
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src) //nolint:gosec // staging or aside path, never archive-controlled
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // dst is config-derived
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, mode); err != nil {
		return err
	}
	chownToStateDir(dst)
	return nil
}

// chownToStateDir, when run as root, gives a restored file the owner
// of the state directory so the unprivileged service can read it.
func chownToStateDir(path string) {
	if os.Geteuid() != 0 {
		return
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return
	}
	st, ok := parent.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	_ = os.Chown(path, int(st.Uid), int(st.Gid))
}

func extractConfigBeside(cfgPath, staged string, now time.Time) error {
	if cfgPath == "" {
		return errors.New("no config path to place the restored config beside")
	}
	dst := filepath.Join(filepath.Dir(cfgPath), "config.toml.restored-"+now.Format("20060102-150405"))
	for i := 0; ; i++ {
		if _, err := os.Lstat(dst); os.IsNotExist(err) {
			break
		}
		dst = filepath.Join(filepath.Dir(cfgPath), fmt.Sprintf("config.toml.restored-%s-%d", now.Format("20060102-150405"), i+1))
	}
	return copyFile(staged, dst, secretFileMode)
}
