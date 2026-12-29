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
	"slices"
	"strings"
	"syscall"
	"time"

	"foxesslocal/internal/config"
	"foxesslocal/internal/diskspace"
	"foxesslocal/internal/store"

	// registers the pure-Go SQLite driver (pure-Go, C-006).
	_ "modernc.org/sqlite"
)

// maxEntries bounds the archive: more files than a backup ever holds.
const maxEntries = 16

// allowedNames is every archive entry besides manifest.json.
var allowedNames = map[string]bool{
	archiveDBName: true, archiveTokensName: true, archiveCertName: true,
	"cert.pem": true, "key.pem": true, "issuer.pem": true, "issuer-key.pem": true, archiveConfigName: true,
}

const (
	// restoringSuffix marks a restored file not yet in place.
	restoringSuffix = ".restoring"
	// asideInfix precedes the timestamp in a replaced file's new name.
	asideInfix = ".before-restore-"
)

// copiesNeeded: a file is unpacked, then copied to its place.
const copiesNeeded = 2

// renameFile is os.Rename (a test makes one fail).
var renameFile = os.Rename

// checkEntrySize bounds an entry before it is unpacked: the database by
// the free space, with room to spare, anything else by a fixed limit.
func checkEntrySize(name string, size int64, free uint64) error {
	switch {
	case size < 0:
		return fmt.Errorf("archive entry %q has a bad size", name)
	case name != archiveDBName && size > maxSmallFile:
		return fmt.Errorf("archive entry %q is too large (%d bytes)", name, size)
	case uint64(size)+backupHeadroom > free:
		return fmt.Errorf("not enough free space for %q (%d MB)", name, size/diskspace.MiB)
	}
	return nil
}

// swap is the renames of one restore, to be undone if one fails.
type swap struct {
	done []move
	kept []string // the replaced files' new names
}

type move struct{ from, to string }

func (s *swap) rename(from, to string) error {
	if err := renameFile(from, to); err != nil {
		return err
	}
	s.done = append(s.done, move{from, to})
	return nil
}

// setAside moves a live file out of the way, if there is one.
func (s *swap) setAside(from, to string) error {
	if !fileExists(from) {
		return nil
	}
	if err := s.rename(from, to); err != nil {
		return err
	}
	s.kept = append(s.kept, to)
	return nil
}

// replace puts t's prepared file in place of the live one. A database's
// log files move with it, under the names SQLite expects.
func (s *swap) replace(t target, aside string) error {
	suffixes := []string{""}
	if t.archive == archiveDBName {
		suffixes = append(suffixes, "-wal", "-shm")
	}
	for _, x := range suffixes {
		if err := s.setAside(t.path+x, t.path+aside+x); err != nil {
			return err
		}
	}
	return s.rename(t.path+restoringSuffix, t.path)
}

// undo reverses the renames, the last first.
func (s *swap) undo() error {
	var err error
	for _, v := range slices.Backward(s.done) {
		err = errors.Join(err, os.Rename(v.to, v.from))
	}
	return err
}

// install puts the staged files in place. Everything that can fail for
// lack of space or permission happens before the first live file moves;
// from then on it only renames within a directory, and a failure undoes
// what was done. It returns the replaced files' new names.
func install(cfg *config.Config, m *Manifest, staging string, present []target, aside string) ([]string, error) {
	defer func() {
		for _, t := range present { // none is left after a success
			_ = os.Remove(t.path + restoringSuffix)
		}
	}()
	for _, t := range present {
		if err := prepare(cfg, filepath.Join(staging, t.archive), t.path, fileMode(m, t.archive)); err != nil {
			return nil, err
		}
	}
	var s swap
	for _, t := range present {
		if err := s.replace(t, aside); err != nil {
			return nil, errors.Join(err, s.undo())
		}
	}
	for _, t := range present {
		_ = syncDir(filepath.Dir(t.path)) // in place already; this only hurries the flush
	}
	return s.kept, nil
}

// prepare writes one staged file next to where it will go.
func prepare(cfg *config.Config, staged, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), stateDirMode); err != nil {
		return err
	}
	chownLike(cfg.StateDir, filepath.Dir(dst))
	_ = os.Remove(dst + restoringSuffix) // from an interrupted restore
	if err := copyFile(staged, dst+restoringSuffix, mode); err != nil {
		return err
	}
	chownLike(cfg.StateDir, dst+restoringSuffix)
	return nil
}

// Restore validates the archive at in completely — manifest, hashes,
// sizes, SQLite integrity, and schema age — before changing anything,
// then installs it into cfg's state, all files or none. With force, the
// files it replaces are kept beside the new ones under a timestamped
// name; without it, any existing target refuses the restore. A leftover
// -wal/-shm moves aside with its database: it would otherwise be
// replayed over the restored one. The
// config file is written beside the current one, never over it.
//
//nolint:gocognit,cyclop,gocyclo // validate, then install, then clean up: one ordered pass
func Restore(cfg *config.Config, cfgPath, in string, force bool, now time.Time) error {
	if err := ServiceInUse(cfg); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	// in the state directory: the service's user can write it, wherever
	// the archive is
	if err := os.MkdirAll(cfg.StateDir, stateDirMode); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(cfg.StateDir, ".restore-*")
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
	aside := asideInfix + now.Format("20060102-150405")
	kept, err := install(cfg, m, staging, present, aside)
	if err != nil {
		return fmt.Errorf("restore: nothing was changed: %w", err)
	}
	if _, ok := entries[archiveConfigName]; ok {
		// the data is restored by now: this only spares a look in the archive
		if at, err := keepConfig(cfg, cfgPath, filepath.Join(staging, archiveConfigName), now); err != nil {
			fmt.Printf("restore: could not write the backed-up config.toml (%v): it is in the archive\n", err)
		} else {
			fmt.Printf("restore: the backed-up config is %s: compare it with the current one, which is unchanged\n", at)
		}
	}
	fmt.Printf("restore: installed %s (schema v%d) from %s\n", cfg.Store.Path, m.SchemaVersion, in)
	for _, k := range kept {
		fmt.Printf("restore: the previous file is kept as %s\n", k)
	}
	fmt.Println("restore: start the service to use the restored state")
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
		free, _, err := diskspace.Free(staging)
		if err != nil {
			return nil, err
		}
		if err := checkEntrySize(name, hdr.Size, free/copiesNeeded); err != nil {
			return nil, err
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
	if sv > store.LatestSchema() {
		return fmt.Errorf("database schema v%d is newer than this binary supports (v%d): restore with a newer foxess-local", sv, store.LatestSchema())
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
	return nil
}

// chownLike gives path the owner of dir when run as root, so the
// service's user can use a restored file.
func chownLike(dir, path string) {
	if os.Geteuid() != 0 {
		return
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(path, int(st.Uid), int(st.Gid))
	}
}

// keepConfig puts the backed-up config beside the current one for the
// owner to compare, or in the state directory when the service's user,
// who cannot write /etc/foxess-local, runs the restore. It returns where.
func keepConfig(cfg *config.Config, cfgPath, staged string, now time.Time) (string, error) {
	name := archiveConfigName + ".restored-" + now.Format("20060102-150405")
	var err error
	for _, dir := range []string{filepath.Dir(cfgPath), cfg.StateDir} {
		dst := filepath.Join(dir, name)
		if err = copyFile(staged, dst, secretFileMode); err == nil {
			return dst, nil
		}
	}
	return "", err
}
