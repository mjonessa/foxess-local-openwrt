package fwstore

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"foxesslocal/internal/frame"
)

const (
	managerFile  = "10-300-11057-37_K10_Manager_V1.71.bin"
	fallbackName = "firmware-abc.bin"
)

// image is a firmware file and the task that names it.
func image(t *testing.T, n int) ([]byte, frame.FwTask) {
	t.Helper()
	img := bytes.Repeat([]byte{0xa5, 0x5a, 0x01}, n)[:n]
	return img, frame.FwTask{
		MCU: "A", Filename: managerFile,
		URL: "https://example.invalid/firmware/1?taskId=2", Size: n, CRC: int(frame.CRC16(img)),
	}
}

// fakeFetch serves answers in order (the last one repeats) and counts
// the calls.
type fakeFetch struct {
	mu      sync.Mutex
	answers []func() ([]byte, error)
	calls   int
}

func (f *fakeFetch) fetch(_ context.Context, _ string, _ int64) ([]byte, error) {
	f.mu.Lock()
	a := f.answers[min(f.calls, len(f.answers)-1)]
	f.calls++
	f.mu.Unlock()
	return a()
}

func (f *fakeFetch) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeFetch) set(a ...func() ([]byte, error)) {
	f.mu.Lock()
	f.answers, f.calls = a, 0
	f.mu.Unlock()
}

func serve(b []byte) func() ([]byte, error) { return func() ([]byte, error) { return b, nil } }

func fail(msg string) func() ([]byte, error) {
	return func() ([]byte, error) { return nil, errors.New(msg) }
}

// doneLog records the finished downloads.
type doneLog struct {
	mu   sync.Mutex
	list []Info
}

func (d *doneLog) add(i Info) {
	d.mu.Lock()
	d.list = append(d.list, i)
	d.mu.Unlock()
}

func (d *doneLog) all() []Info {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Info(nil), d.list...)
}

// running builds a store over root and runs it for the test.
func running(t *testing.T, root string, f *fakeFetch, opts ...Option) (*Store, *doneLog) {
	t.Helper()
	d := &doneLog{}
	s := New(root, time.Now, append([]Option{WithFetch(f.fetch), WithDone(d.add)}, opts...)...)
	go s.Run(t.Context())
	return s, d
}

// only is the store's one file.
func only(t *testing.T, s *Store) Info {
	t.Helper()
	l, err := s.List()
	if err != nil || len(l) != 1 {
		t.Fatalf("list %+v %v", l, err)
	}
	return l[0]
}

// TestSaved (owner, 2026-12-01): the cloud's upgrade task names a file
// that is downloadable for about 30 minutes; foxess-local fetches it at
// once, checks it against the task (size and CRC), keeps it and says so.
func TestSaved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 3000)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img)}}
		s, done := running(t, t.TempDir(), f)
		s.Enqueue(task)
		synctest.Wait()
		i := only(t, s)
		if i.Status != StatusSaved || i.Component != "manager" || i.Filename != task.Filename ||
			i.Size != 3000 || i.CRC != task.CRC || i.Saved == nil || len(i.SHA256) != 64 || i.Tasks != 1 {
			t.Errorf("info %+v", i)
		}
		rc, info, err := s.Open(i.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		_, _ = got.ReadFrom(rc)
		_ = rc.Close()
		if !bytes.Equal(got.Bytes(), img) || info.ID != i.ID {
			t.Errorf("file differs (%d bytes)", got.Len())
		}
		if d := done.all(); len(d) != 1 || d[0].Status != StatusSaved {
			t.Errorf("done %+v", d)
		}
	})
}

// TestRepeatTask: the same file asked for again is counted, not
// fetched again.
func TestRepeatTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 3000)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img)}}
		s, done := running(t, t.TempDir(), f)
		s.Enqueue(task)
		synctest.Wait()
		s.Enqueue(task)
		synctest.Wait()
		if i := only(t, s); f.n() != 1 || i.Tasks != 2 || len(done.all()) != 1 {
			t.Errorf("repeat: %d fetches, %+v, %d done", f.n(), i, len(done.all()))
		}
	})
}

// TestRetried: a failed or wrong download is retried while the task's
// address is still alive; a file that does not match the task is never
// kept.
func TestRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 2048)
		bad := append([]byte(nil), img...)
		bad[7] ^= 0xff
		f := &fakeFetch{answers: []func() ([]byte, error){fail("503"), serve(bad), serve(img)}}
		s, done := running(t, t.TempDir(), f)
		start := time.Now()
		s.Enqueue(task)
		synctest.Wait()
		if i := only(t, s); i.Status != StatusDownloading || i.Error == "" {
			t.Errorf("between attempts: %+v", i)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if i := only(t, s); f.n() != 3 || i.Status != StatusSaved || i.Attempts != 3 || i.Error != "" {
			t.Errorf("%d fetches, %+v", f.n(), i)
		}
		if d := done.all()[0].Saved.Sub(start); d > MaxRetryWindow {
			t.Errorf("saved %v after the task, past the window", d)
		}
	})
}

// TestGivenUp: a download that keeps failing is given up with the
// reason, and nothing is kept; a later task for the file tries again.
func TestGivenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 2048)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img[:100])}}
		s, done := running(t, t.TempDir(), f)
		s.Enqueue(task)
		time.Sleep(time.Hour)
		synctest.Wait()
		i := only(t, s)
		if i.Status != StatusFailed || !strings.Contains(i.Error, "100 of 2048 bytes") ||
			f.n() != len(retryDelays)+1 || len(done.all()) != 1 {
			t.Errorf("gave up: %d fetches, %+v", f.n(), i)
		}
		if _, _, err := s.Open(i.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("a failed download opens: %v", err)
		}
		f.set(serve(img))
		s.Enqueue(task)
		synctest.Wait()
		if i = only(t, s); i.Status != StatusSaved || i.Tasks != 2 {
			t.Errorf("retry by a new task: %+v", i)
		}
	})
}

// TestRefused: a task that is not a plausible firmware download is not
// fetched — no address, not HTTPS, or a size beyond any component's.
func TestRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 100)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img)}}
		s, _ := running(t, t.TempDir(), f)
		for _, mod := range []func(*frame.FwTask){
			func(x *frame.FwTask) { x.URL = "" },
			func(x *frame.FwTask) { x.URL = "http://example.invalid/f" },
			func(x *frame.FwTask) { x.URL = "file:///etc/passwd" },
			func(x *frame.FwTask) { x.Size = MaxFileSize + 1 },
			func(x *frame.FwTask) { x.Size = 0 },
			func(x *frame.FwTask) { x.CRC = 70000 },
		} {
			x := task
			mod(&x)
			s.Enqueue(x)
			synctest.Wait()
		}
		if l, _ := s.List(); f.n() != 0 || len(l) != 0 {
			t.Errorf("%d fetches, %v", f.n(), l)
		}
	})
}

// TestBusyAndInterrupted: a file being downloaded cannot be deleted; a
// download a restart cut short lists as failed.
func TestBusyAndInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 64)
		block := make(chan struct{})
		f := &fakeFetch{answers: []func() ([]byte, error){func() ([]byte, error) { <-block; return img, nil }}}
		root := t.TempDir()
		s, _ := running(t, root, f)
		s.Enqueue(task)
		synctest.Wait()
		id := only(t, s).ID
		if err := s.Delete(id); !errors.Is(err, ErrBusy) {
			t.Errorf("delete while downloading: %v", err)
		}
		// another process over the same directory: nothing in flight
		if i := only(t, New(root, time.Now)); i.Status != StatusFailed || i.Error == "" {
			t.Errorf("interrupted: %+v", i)
		}
		close(block)
		synctest.Wait()
		if err := s.Delete(id); err != nil {
			t.Fatal(err)
		}
		if ents, _ := os.ReadDir(root); len(ents) != 0 {
			t.Errorf("left %v", ents)
		}
	})
}

// TestDeleteFromDone: the done callback is the moment the file is
// saved. An installer acting on it — the event the app publishes, an
// API delete — must find the store ready, not busy: the terminal
// state and the end of the download are one transition.
func TestDeleteFromDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 64)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img)}}
		root := t.TempDir()
		del := make(chan error, 1)
		var s *Store
		s = New(root, time.Now,
			WithFetch(f.fetch),
			WithDone(func(i Info) { del <- s.Delete(i.ID) }))
		go s.Run(t.Context())
		s.Enqueue(task)
		synctest.Wait()
		if err := <-del; err != nil {
			t.Errorf("delete from done: %v", err)
		}
		if ents, _ := os.ReadDir(root); len(ents) != 0 {
			t.Errorf("left %v", ents)
		}
	})
}

// TestDeleteUnknown: only a well-formed, existing id is deleted.
func TestDeleteUnknown(t *testing.T) {
	_, task := image(t, 64)
	s := New(t.TempDir(), time.Now)
	for _, id := range []string{"..", "../x", "nope", idOf(task)} {
		if err := s.Delete(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete %q: %v", id, err)
		}
	}
}

// TestStoreCap: a file that would take the store past its cap is not
// fetched (a cloud asking for file after file must not fill the disk).
func TestStoreCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img, task := image(t, 600)
		f := &fakeFetch{answers: []func() ([]byte, error){serve(img)}}
		s, _ := running(t, t.TempDir(), f, WithMaxTotal(1000))
		s.Enqueue(task)
		synctest.Wait()
		img2, task2 := image(t, 500)
		f.set(serve(img2))
		s.Enqueue(task2)
		synctest.Wait()
		if f.n() != 0 {
			t.Errorf("fetched over the cap")
		}
		l, _ := s.List()
		for _, i := range l {
			if i.Size == 500 && (i.Status != StatusFailed || !strings.Contains(i.Error, "cap")) {
				t.Errorf("over the cap: %+v", i)
			}
		}
	})
}

// TestHTTPFetch: the real fetcher reads the body up to the limit and
// fails a non-2xx answer; the dial guard refuses addresses on the
// gateway's own networks (the task's address comes from the cloud).
func TestHTTPFetch(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			http.Error(w, "expired", http.StatusForbidden)
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte{1}, 500))
	}))
	defer srv.Close()
	fetch := httpFetch(srv.Client())
	if b, err := fetch(t.Context(), srv.URL+"/f", 1000); err != nil || len(b) != 500 {
		t.Errorf("fetch %d %v", len(b), err)
	}
	if _, err := fetch(t.Context(), srv.URL+"/f", 100); err == nil {
		t.Error("a body over the limit is read")
	}
	if _, err := fetch(t.Context(), srv.URL+"/gone", 1000); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("403: %v", err)
	}
	guarded := httpFetch(newClient())
	if _, err := guarded(t.Context(), srv.URL+"/f", 1000); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("loopback fetched: %v", err)
	}
}

// TestFileName: the download keeps the cloud's file name when it is a
// plain one.
func TestFileName(t *testing.T) {
	for in, want := range map[string]string{
		managerFile:        managerFile,
		"../../etc/passwd": fallbackName,
		"a b\".bin":        fallbackName,
		"":                 fallbackName,
	} {
		if got := (Info{ID: "abc", Filename: in}).DownloadName(); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}
