// Package fwstore keeps a copy of every firmware file the cloud asks
// the inverter to install (owner, 2026-12-01; D-035). The cloud's
// upgrade task (profile §6) names an HTTPS address that dies with the
// task, about 30 minutes later; foxess-local fetches the file at once,
// checks it against the task (size and Modbus CRC-16) and keeps it, so
// an operator can look at it or install it later. Nothing here sends
// anything to the inverter.
//
// Layout, one directory per file (the id is the task's CRC and size,
// so the same file asked for twice is kept once):
//
//	<root>/<id>/info.json      the file's summary (Info)
//	<root>/<id>/firmware.bin   the file, once it is saved
//
// Files are kept until deleted; the store as a whole is capped
// (DefaultMaxTotal).
package fwstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"foxesslocal/internal/frame"
)

// Status is where a file stands.
type Status string

// The statuses.
const (
	StatusDownloading Status = "downloading"
	StatusSaved       Status = "saved"
	StatusFailed      Status = "failed"
)

// Limits.
const (
	// MaxFileSize bounds one file (the KH10's largest component, the
	// master, is about 0.8 MB).
	MaxFileSize = 32 * mib
	// DefaultMaxTotal caps the whole store.
	DefaultMaxTotal = 256 * mib
	// MaxRetryWindow bounds the retries: the task's address dies about
	// 30 minutes after the task, and each attempt may take fetchTimeout.
	MaxRetryWindow = 25 * time.Minute
	// fetchTimeout bounds one attempt.
	fetchTimeout = 3 * time.Minute
	// maxInFlight bounds concurrent downloads (four components were
	// asked for at once on 2026-11-19).
	maxInFlight = 8
	// queueLen bounds the tasks waiting for Run.
	queueLen = 16
	// dialTimeout / tlsTimeout bound a connection's set-up.
	dialTimeout = 30 * time.Second
	tlsTimeout  = 30 * time.Second
	// maxRedirects bounds the redirects a download follows.
	maxRedirects = 5
	// mib is a mebibyte.
	mib = 1 << 20
)

// retryDelays are the waits before each retry (17.5 min in all; with
// the attempts' own time, inside MaxRetryWindow).
var retryDelays = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// File names and modes.
const (
	infoName = "info.json"
	binName  = "firmware.bin"
	dirMode  = 0o700
	fileMode = 0o600
)

// Errors.
var (
	// ErrNotFound reports no such saved file.
	ErrNotFound = errors.New("fwstore: no such firmware file")
	// ErrBusy reports a file still downloading.
	ErrBusy = errors.New("fwstore: the file is still downloading")
)

// validID is a file id (never a path): the CRC (4 hex) and size (8 hex).
var validID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Info is one file's summary (info.json; List's rows). The task's
// address is not kept: it is task-scoped and dead within the hour.
type Info struct {
	ID        string     `json:"id"`
	Component string     `json:"component"`
	MCUType   string     `json:"mcu_type"`
	Filename  string     `json:"filename"`
	Size      int        `json:"size"`
	CRC       int        `json:"crc"`
	SHA256    string     `json:"sha256,omitempty"`
	Status    Status     `json:"status"`
	Requested time.Time  `json:"requested"` // the latest task for it
	Saved     *time.Time `json:"saved,omitempty"`
	Tasks     int        `json:"tasks"`    // how many times the cloud asked for it
	Attempts  int        `json:"attempts"` // downloads tried for the latest task
	Error     string     `json:"error,omitempty"`
}

// safeName is a file name a download may keep as it is.
var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// DownloadName is the name a download is offered under: the cloud's
// own when it is a plain one.
func (i Info) DownloadName() string {
	if safeName.MatchString(i.Filename) {
		return i.Filename
	}
	return "firmware-" + i.ID + ".bin"
}

// Fetch downloads url, at most limit bytes (more is an error).
type Fetch func(ctx context.Context, url string, limit int64) ([]byte, error)

// Option configures a Store.
type Option func(*Store)

// WithFetch replaces the downloader (tests).
func WithFetch(f Fetch) Option { return func(s *Store) { s.fetch = f } }

// WithDone is called once a download ends: saved, or given up.
func WithDone(f func(Info)) Option { return func(s *Store) { s.done = f } }

// WithMaxTotal caps the store (default DefaultMaxTotal).
func WithMaxTotal(n int64) Option { return func(s *Store) { s.maxTotal = n } }

// Store keeps the firmware files.
type Store struct {
	root     string
	clock    func() time.Time
	fetch    Fetch
	done     func(Info)
	maxTotal int64

	mu       sync.Mutex
	queue    chan frame.FwTask // remade by Run (see there)
	inFlight map[string]bool
}

// New builds a store under root.
func New(root string, clock func() time.Time, opts ...Option) *Store {
	s := &Store{
		root: root, clock: clock, maxTotal: DefaultMaxTotal,
		queue: make(chan frame.FwTask, queueLen), inFlight: map[string]bool{},
	}
	for _, o := range opts {
		o(s)
	}
	if s.fetch == nil {
		s.fetch = httpFetch(newClient())
	}
	return s
}

// idOf is a task's file id.
func idOf(t frame.FwTask) string { return fmt.Sprintf("%04x%08x", t.CRC, t.Size) }

// plausible checks a task before anything is fetched: an HTTPS address
// with a host, a size within MaxFileSize, a 16-bit CRC.
func plausible(t frame.FwTask) error {
	u, err := url.Parse(t.URL)
	switch {
	case t.URL == "" || err != nil || u.Scheme != "https" || u.Host == "":
		return fmt.Errorf("fwstore: %q is not an HTTPS address", t.URL)
	case t.Size <= 0 || t.Size > MaxFileSize:
		return fmt.Errorf("fwstore: size %d", t.Size)
	case t.CRC < 0 || t.CRC > 0xffff:
		return fmt.Errorf("fwstore: crc %d", t.CRC)
	}
	return nil
}

// Enqueue hands a task to Run. It never blocks (it is called from
// the frame path): a task that finds the queue full is skipped.
func (s *Store) Enqueue(t frame.FwTask) {
	s.mu.Lock() // held across the send: Run swaps the queue under it
	defer s.mu.Unlock()
	select {
	case s.queue <- t:
	default:
		slog.Warn("fwstore: firmware task queue full; task skipped", "file", t.Filename)
	}
}

// Run starts the queued tasks' downloads until ctx is done; the
// downloads run on ctx. Run makes its own queue and moves the tasks
// already waiting onto it: a goroutine blocked on a channel made
// outside a synctest bubble is never durably blocked, and the
// service's tests build the store outside the bubble that runs it.
func (s *Store) Run(ctx context.Context) {
	q := make(chan frame.FwTask, queueLen)
	s.mu.Lock()
	for moved := false; !moved; {
		select {
		case t := <-s.queue:
			q <- t
		default:
			moved = true
		}
	}
	s.queue = q
	s.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-q:
			s.start(ctx, t)
		}
	}
}

// start begins downloading a task's file in the background, unless it
// is saved already (then the task is only counted) or already being
// downloaded.
func (s *Store) start(ctx context.Context, t frame.FwTask) {
	if err := plausible(t); err != nil {
		slog.Warn("fwstore: firmware task not downloaded", "file", t.Filename, "err", err)
		return
	}
	id := idOf(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight[id] {
		return
	}
	now := s.clock().UTC()
	info, err := s.readInfo(id)
	if err == nil && info.Status == StatusSaved {
		info.Tasks++
		info.Requested = now
		if err := s.writeInfo(info); err != nil {
			slog.Error("fwstore: summary not saved", "id", id, "err", err)
		}
		return
	}
	if len(s.inFlight) >= maxInFlight {
		slog.Warn("fwstore: too many firmware downloads at once; task skipped", "file", t.Filename)
		return
	}
	tasks := info.Tasks + 1 // 1 for a new file
	info = Info{
		ID: id, Component: frame.FwMCUName(t.MCU), MCUType: t.MCU, Filename: t.Filename,
		Size: t.Size, CRC: t.CRC, Status: StatusDownloading, Requested: now, Tasks: tasks,
	}
	if err := os.MkdirAll(filepath.Join(s.root, id), dirMode); err != nil {
		slog.Error("fwstore: firmware not downloaded", "id", id, "err", err)
		return
	}
	if err := s.writeInfo(info); err != nil {
		slog.Error("fwstore: firmware not downloaded", "id", id, "err", err)
		return
	}
	s.inFlight[id] = true
	go s.download(ctx, t, info)
}

// download fetches, checks and saves one file, retrying within the
// task's lifetime.
func (s *Store) download(ctx context.Context, t frame.FwTask, info Info) {
	for attempt := 0; ; attempt++ {
		err := s.attempt(ctx, t, &info)
		info.Attempts = attempt + 1
		if err == nil {
			now := s.clock().UTC()
			info.Status, info.Saved, info.Error = StatusSaved, &now, ""
			s.settle(info)
			slog.Info("fwstore: firmware saved", "component", info.Component, "file", info.Filename, "size", info.Size)
			s.finish(info)
			return
		}
		info.Error = strings.TrimPrefix(err.Error(), "fwstore: ")
		if attempt >= len(retryDelays) || errors.Is(err, errOverCap) || ctx.Err() != nil {
			info.Status = StatusFailed
			s.settle(info)
			slog.Warn("fwstore: firmware not downloaded", "component", info.Component, "file", info.Filename, "err", err)
			s.finish(info)
			return
		}
		s.save(info)
		select {
		case <-ctx.Done():
		case <-time.After(retryDelays[attempt]):
		}
	}
}

var errOverCap = errors.New("fwstore: the firmware store is at its size cap")

// attempt is one download: fetch, check, write.
func (s *Store) attempt(ctx context.Context, t frame.FwTask, info *Info) error {
	if used, err := s.used(info.ID); err != nil {
		return err
	} else if used+int64(t.Size) > s.maxTotal {
		return fmt.Errorf("%w (%d MiB): delete files to make room", errOverCap, s.maxTotal/mib)
	}
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	b, err := s.fetch(fctx, t.URL, int64(t.Size))
	if err != nil {
		return err
	}
	if len(b) != t.Size {
		return fmt.Errorf("fwstore: %d of %d bytes", len(b), t.Size)
	}
	if c := int(frame.CRC16(b)); c != t.CRC {
		return fmt.Errorf("fwstore: crc %d, the task says %d", c, t.CRC)
	}
	sum := sha256.Sum256(b)
	info.SHA256 = hex.EncodeToString(sum[:])
	return writeAtomic(filepath.Join(s.root, info.ID, binName), b)
}

// used is the saved files' total size, other than id's.
func (s *Store) used(except string) (int64, error) {
	list, err := s.List()
	if err != nil {
		return 0, err
	}
	var n int64
	for _, i := range list {
		if i.ID != except && i.Status == StatusSaved {
			n += int64(i.Size)
		}
	}
	return n, nil
}

func (s *Store) save(info Info) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeInfo(info); err != nil {
		slog.Error("fwstore: summary not saved", "id", info.ID, "err", err)
	}
}

// settle records a download end state and clears its in-flight marker
// as one transition: a consumer of Done — the event the app publishes,
// an installer delete — must never meet the file still downloading.
func (s *Store) settle(info Info) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeInfo(info); err != nil {
		slog.Error("fwstore: summary not saved", "id", info.ID, "err", err)
	}
	delete(s.inFlight, info.ID)
}

func (s *Store) finish(info Info) {
	if s.done != nil {
		s.done(info)
	}
}

// List is every file, the latest requested first. A download a
// restart cut short is reported failed.
func (s *Store) List() ([]Info, error) {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, fs.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("fwstore: %w", err)
	}
	out := []Info{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		if !e.IsDir() || !validID.MatchString(e.Name()) {
			continue
		}
		info, err := s.readInfo(e.Name())
		if err != nil {
			continue
		}
		out = append(out, s.current(info))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requested.After(out[j].Requested) })
	return out, nil
}

// current is info as it stands: a download no longer in flight (a
// restart) failed.
func (s *Store) current(info Info) Info {
	if info.Status == StatusDownloading && !s.inFlight[info.ID] {
		info.Status = StatusFailed
		if info.Error == "" {
			info.Error = "interrupted: foxess-local stopped during the download"
		}
	}
	return info
}

// Open opens a saved file.
func (s *Store) Open(id string) (io.ReadCloser, Info, error) {
	if !validID.MatchString(id) {
		return nil, Info{}, ErrNotFound
	}
	s.mu.Lock()
	info, err := s.readInfo(id)
	s.mu.Unlock()
	if err != nil || info.Status != StatusSaved {
		return nil, Info{}, ErrNotFound
	}
	f, err := os.Open(filepath.Join(s.root, id, binName)) //nolint:gosec // G304: a validated id under the store root
	if err != nil {
		return nil, Info{}, ErrNotFound
	}
	return f, info, nil
}

// Delete removes one file (not one being downloaded).
func (s *Store) Delete(id string) error {
	if !validID.MatchString(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight[id] {
		return ErrBusy
	}
	dir := filepath.Join(s.root, id)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ErrNotFound
	}
	return os.RemoveAll(dir)
}

// readInfo reads id's summary (the caller holds mu).
func (s *Store) readInfo(id string) (Info, error) {
	b, err := os.ReadFile(filepath.Join(s.root, id, infoName)) //nolint:gosec // G304: a validated id under the store root
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(b, &info); err != nil {
		return Info{}, err
	}
	return info, nil
}

// writeInfo writes a summary (the caller holds mu).
func (s *Store) writeInfo(info Info) error {
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.root, info.ID, infoName), b)
}

// writeAtomic writes through a temporary file and a rename.
func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, fileMode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// httpFetch downloads with client: a 2xx answer, at most limit bytes.
func httpFetch(client *http.Client) Fetch {
	return func(ctx context.Context, u string, limit int64) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("fwstore: HTTP %s", resp.Status)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) > limit {
			return nil, fmt.Errorf("fwstore: more than the task's %d bytes", limit)
		}
		return b, nil
	}
}

// newClient is the downloader's HTTP client. The address comes from
// the cloud, so it may reach public addresses only: the dial guard
// refuses loopback, private, link-local and other non-global ones (the
// gateway's LAN, the inverter, the host itself), and every redirect
// stays on HTTPS. No proxy from the environment.
func newClient() *http.Client {
	d := &net.Dialer{Timeout: dialTimeout, Control: dialGuard}
	tr := &http.Transport{
		DialContext:         d.DialContext,
		TLSHandshakeTimeout: tlsTimeout,
		ForceAttemptHTTP2:   true,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("fwstore: too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("fwstore: redirect to %s, not HTTPS", req.URL.Scheme)
			}
			return nil
		},
	}
}

// dialGuard refuses a connection to an address that is not public.
func dialGuard(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return fmt.Errorf("fwstore: %s is not a public address", host)
	}
	return nil
}
