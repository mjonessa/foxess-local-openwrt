// Package backup creates and restores foxess-local backup archives: a
// consistent database copy (SQLite VACUUM INTO, safe while the service
// runs), the token store, the certificate manifest and the certificate
// files beside it, and the config file, plus a SHA-256 manifest.
// Operator settings live in the database's settings table, so the
// database copy covers them.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"foxesslocal/internal/config"
	"foxesslocal/internal/diskspace"

	// registers the pure-Go SQLite driver (pure-Go, C-006).
	_ "modernc.org/sqlite"
)

// Archive entry names and modes shared by backup and restore.
const (
	archiveDBName     = "foxess.db"
	archiveTokensName = "tokens.json"
	archiveCertName   = "cert-manifest.json"
	archiveConfigName = "config.toml"
	manifestEntryName = "manifest.json"
	secretFileMode    = 0o600
	stateDirMode      = 0o700
)

// FormatVersion is the archive manifest format this binary writes and
// reads. A backup written by a newer format must be refused, never
// guessed at.
const FormatVersion = 1

// backupHeadroom is free space kept beyond the estimated archive size
// when checking the destination before writing.
const backupHeadroom = 1 << 20

// secretNote is printed with every backup: the archive is unencrypted
// and holds private keys and token hashes.
const secretNote = "backup: the archive is SECRET and UNENCRYPTED (private keys and token hashes) — store it only somewhere safe"

// Manifest is the archive's manifest.json.
type Manifest struct {
	FormatVersion int       `json:"format_version"`
	AppVersion    string    `json:"app_version"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	Files         []File    `json:"files"`
}

// File is one archive entry's manifest record.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

// target maps an archive name to the live path it came from / goes to.
type target struct {
	archive string
	path    string
}

// certSidecars are the files written beside the certificate manifest
// (certgen and the runtime bootstrap); a backup holds every one that
// exists next to the manifest.
var certSidecars = []string{"cert.pem", "key.pem", "issuer.pem", "issuer-key.pem"}

// maxSmallFile bounds every file but the database.
const maxSmallFile = 16 << 20

// targets lists every file for the given config, in archive order. The
// database is handled specially (consistent copy, not a raw read).
func targets(cfg *config.Config, cfgPath string) []target {
	var ts []target
	ts = append(ts, target{archiveDBName, cfg.Store.Path})
	if cfg.Tokens.Path != "" {
		ts = append(ts, target{archiveTokensName, cfg.Tokens.Path})
	}
	dir := filepath.Dir(cfg.Certs.Manifest)
	ts = append(ts, target{archiveCertName, cfg.Certs.Manifest})
	for _, n := range certSidecars {
		ts = append(ts, target{n, filepath.Join(dir, n)})
	}
	if cfgPath != "" {
		ts = append(ts, target{archiveConfigName, cfgPath})
	}
	return ts
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// schemaVersion reads the recorded schema version of a database.
func schemaVersion(path string) (int, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var n int
	if err := db.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// vacuumCopy makes a consistent copy of the database at src into dst,
// which must not exist. VACUUM INTO reads the live database (including
// its WAL) under SQLite's locking, so data written while the backup
// runs lands in the copy or not, never torn.
func vacuumCopy(src, dst string) error {
	db, err := sql.Open("sqlite", "file:"+src+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`VACUUM INTO ?`, dst); err != nil {
		return fmt.Errorf("backup: consistent database copy: %w", err)
	}
	return nil
}

// ServiceInUse reports whether the service appears to be running: the
// HTTP and inverter listeners are bound by `run`, so a bind that fails
// with "address in use" is proof the live service holds them. The
// store itself takes no advisory lock, so the listeners are the
// reliable signal. A successful probe bind is closed immediately; the
// check is best-effort against a service starting at the same instant.
func ServiceInUse(cfg *config.Config) error {
	for _, addr := range []string{cfg.Server.HTTPListen, cfg.Server.InverterListen} {
		if addr == "" {
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			_ = ln.Close()
			continue
		}
		var opErr *net.OpError
		if errors.As(err, &opErr) && errors.Is(opErr.Err, syscall.EADDRINUSE) {
			return fmt.Errorf("the service is using %s: stop it before restoring", addr)
		}
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: path is config-derived, not user input
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// addEntry streams one file into the archive and records its manifest
// entry. mode is the permission recorded for restore.
func addEntry(tw *tar.Writer, m *Manifest, path, archive string, mode os.FileMode) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	sum, err := sha256File(path)
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: archive, Mode: int64(mode.Perm()), Size: info.Size(), ModTime: info.ModTime(), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(path) //nolint:gosec // G304: path is config-derived, not user input
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := io.Copy(tw, f); err != nil {
		return err
	}
	m.Files = append(m.Files, File{Name: archive, SHA256: sum, Size: info.Size(), Mode: uint32(mode.Perm())})
	return nil
}

// addSmall adds a file read in one go: the running service replaces the
// token store, and a second read could see another version than the one
// hashed.
func addSmall(tw *tar.Writer, m *Manifest, path, archive string, mode os.FileMode) error {
	f, err := os.Open(path) //nolint:gosec // G304: path is config-derived, not user input
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxSmallFile+1))
	if err != nil {
		return err
	}
	if len(b) > maxSmallFile {
		return fmt.Errorf("larger than %d MB", maxSmallFile/diskspace.MiB)
	}
	hdr := &tar.Header{Name: archive, Mode: int64(mode.Perm()), Size: int64(len(b)), ModTime: time.Now(), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(b); err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	m.Files = append(m.Files, File{Name: archive, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b)), Mode: uint32(mode.Perm())})
	return nil
}

// checkRoom refuses a backup that would not fit: the archive goes to one
// of dirs, the database's copy is made in the other first.
func checkRoom(ts []target, dirs ...string) error {
	need := uint64(backupHeadroom)
	for _, t := range ts {
		if fi, err := os.Stat(t.path); err == nil {
			need += uint64(fi.Size()) //nolint:gosec // G115: a file size
		}
	}
	for _, d := range dirs {
		if free, _, err := diskspace.Free(d); err == nil && free < need {
			return fmt.Errorf("backup: not enough free space in %s (%d MB free, about %d MB needed)", d, free/diskspace.MiB, need/diskspace.MiB+1)
		}
	}
	return nil
}

// Backup writes one .tar.gz archive of the state described by cfg to
// out. It refuses to overwrite an existing file, checks free space
// first, and writes via a temp file in the destination directory,
// fsynced and renamed into place, so a failed backup leaves no temp
// files and never truncates an earlier backup.
func Backup(cfg *config.Config, cfgPath, out, appVersion string) error {
	if _, err := os.Lstat(out); err == nil {
		return fmt.Errorf("backup: %s already exists: refusing to overwrite", out)
	}
	ts := targets(cfg, cfgPath)
	dir := filepath.Dir(out)
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return err
	}
	if err := checkRoom(ts, dir, filepath.Dir(cfg.Store.Path)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".backup-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after the link below succeeds
	if err := tmp.Chmod(secretFileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := writeArchive(tmp, ts, appVersion); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := place(tmpName, out); err != nil {
		return fmt.Errorf("backup: %s: %w", out, err)
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	fmt.Println(secretNote)
	fmt.Printf("backup: wrote %s\n", out)
	return nil
}

// place gives the finished archive its name without overwriting a file
// that appeared meanwhile: a hard link fails then. A USB stick's FAT has
// no links; there the name is checked once more and the file renamed.
func place(tmpName, out string) error {
	err := os.Link(tmpName, out)
	if err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	if _, serr := os.Lstat(out); serr == nil {
		return os.ErrExist
	}
	return os.Rename(tmpName, out)
}

func syncDir(dir string) error {
	f, err := os.Open(dir) //nolint:gosec // G304: directory is the destination parent, not user input
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}

//nolint:gocognit // one pass over the file set: the database is special, the rest are plain files
func writeArchive(w io.Writer, ts []target, appVersion string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	m := Manifest{FormatVersion: FormatVersion, AppVersion: appVersion, CreatedAt: time.Now().UTC()}
	for _, t := range ts {
		if t.archive == archiveDBName {
			if !fileExists(t.path) {
				return fmt.Errorf("backup: database %s does not exist", t.path)
			}
			sv, err := vacuumAndAdd(tw, &m, t.path)
			if err != nil {
				return err
			}
			m.SchemaVersion = sv
			continue
		}
		if !fileExists(t.path) {
			continue
		}
		info, err := os.Stat(t.path)
		if err != nil {
			return err
		}
		if err := addSmall(tw, &m, t.path, t.archive, info.Mode()); err != nil {
			return fmt.Errorf("backup: %s: %w", t.archive, err)
		}
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: manifestEntryName, Mode: secretFileMode, Size: int64(len(data)), ModTime: m.CreatedAt, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// vacuumAndAdd copies the database consistently and adds it.
func vacuumAndAdd(tw *tar.Writer, m *Manifest, src string) (int, error) {
	tmp, err := os.CreateTemp(filepath.Dir(src), ".backup-db-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Remove(tmpName); err != nil { // VACUUM INTO needs a fresh path
		return 0, err
	}
	if err := vacuumCopy(src, tmpName); err != nil {
		return 0, err
	}
	if err := os.Chmod(tmpName, secretFileMode); err != nil {
		return 0, err
	}
	sv, err := schemaVersion(tmpName)
	if err != nil {
		return 0, err
	}
	return sv, addEntry(tw, m, tmpName, archiveDBName, secretFileMode)
}
