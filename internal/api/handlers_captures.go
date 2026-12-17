package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"foxesslocal/internal/wincap"
)

// contentTypeGzip is a .tar.gz download's type.
const contentTypeGzip = "application/gzip"

// auditKindCapture is the audit kind of a capture download or delete.
const auditKindCapture = "capture"

// WithCaptures offers maintenance-window captures (owner, 2026-11-18).
func WithCaptures(c *wincap.Capturer) ServerOption {
	return func(s *Server) { s.captures = c }
}

func (s *Server) captureRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/captures", s.protect(RoleInstaller, s.handleCaptureList))
	s.handle(mux, "GET /api/v1/captures/{id}", s.protect(RoleInstaller, s.handleCaptureGet))
	s.handle(mux, "DELETE /api/v1/captures/{id}", s.protect(RoleInstaller, s.handleCaptureDelete))
}

// capturing reports whether a window is recording.
func (s *Server) capturing() bool { return s.captures != nil && s.captures.Active() }

// capWants records which window asked for recording: the capturer is a
// single shared instance, so it stops only when no window wants it any
// more (closing one window must not cut another's recording).
type capWants struct{ maint, syn bool }

func (w *capWants) set(which string, v bool) {
	if which == "maint" {
		w.maint = v
	} else {
		w.syn = v
	}
}

func (w *capWants) wanted(which string) bool {
	if which == "maint" {
		return w.maint
	}
	return w.syn
}

func (w *capWants) any() bool { return w.maint || w.syn }

// clearExpiredClaim drops a window's recording claim when its window is
// no longer active: an expired claim must not survive into a reopened
// window, which the post-open sweep would see as active and keep
// recording for despite capture:false. A still-active window's claim
// survives. Callers hold winMu.
func (s *Server) clearExpiredClaim(which string, active bool) {
	if s.capWant.wanted(which) && !active {
		s.capClear(which)
	}
}

// maintLive reports whether the maintenance window is live right now.
// Maintenance.Active() clears its state flag only on the expiry tick (up
// to maintTickPeriod after the deadline), so a claim must not survive a
// reopen — or a sweep — that lands in that gap. View().Remaining is the
// machine's own deadline-vs-clock delta computed under its lock, making
// this an atomic liveness snapshot. The synthetic-ack seam Active() is
// already deadline-based, so it needs no such guard. Callers hold winMu.
func (s *Server) maintLive() bool {
	v := s.maint.View()
	return v.Active && v.Remaining > 0
}

// capStart ensures recording runs while want is set; started reports
// whether this call started the capturer, so a failed window open can
// roll the claim back. A second window asking for the same recording
// finds it already claimed.
func (s *Server) capStart(which string, want bool) (started bool, err error) {
	if !want || s.captures == nil {
		return false, nil
	}
	s.capMu.Lock()
	defer s.capMu.Unlock()
	if s.capWant.wanted(which) {
		return false, nil
	}
	s.capWant.set(which, true)
	if _, err := s.captures.Start(); err != nil {
		s.capWant.set(which, false)
		return false, err
	}
	return true, nil
}

// capClear drops a window's claim and stops the capturer when no window
// wants recording any more.
func (s *Server) capClear(which string) {
	s.capMu.Lock()
	defer s.capMu.Unlock()
	s.capWant.set(which, false)
	s.stopCaptureLocked()
}

// capWanted reports whether a window holds the recording claim.
func (s *Server) capWanted(which string) bool {
	s.capMu.Lock()
	defer s.capMu.Unlock()
	return s.capWant.wanted(which)
}

// sweepWindowCaptures ends the claims of windows that are no longer
// active (expired or closed elsewhere) and stops a capture nothing
// wants: an expired window must not keep recording after its
// false-success replies stop.
func (s *Server) sweepWindowCaptures() {
	// winMu first: a sweep must never run between a window's claim and
	// its open (the open helpers hold winMu across both).
	s.winMu.Lock()
	defer s.winMu.Unlock()
	s.capMu.Lock()
	defer s.capMu.Unlock()
	if s.capWant.syn && (s.syn == nil || !s.syn.Active()) {
		s.capWant.syn = false
	}
	if s.capWant.maint && !s.maintLive() {
		s.capWant.maint = false
	}
	s.stopCaptureLocked()
}

// captureSweepPeriod bounds how long an expired window's recording can
// outlive its deadline when nothing reads either endpoint: the read-
// triggered sweeps cover every window op, this tick covers the
// no-reader case.
const captureSweepPeriod = 5 * time.Second

// RunCaptureSweep ends an expired window's recording claim on a tick,
// even with no endpoint read: the claim-aware sweep, so a window that
// still wants the recording keeps it running. The server loop owns it
// (run.go); synctest-testable like the other Run loops.
func (s *Server) RunCaptureSweep(ctx context.Context) {
	t := time.NewTicker(captureSweepPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepWindowCaptures()
		}
	}
}

// stopCaptureLocked stops the capturer when no window wants it; callers
// hold capMu.
func (s *Server) stopCaptureLocked() {
	if s.capWant.any() || !s.capturing() {
		return
	}
	s.captures.Stop()
}

// handleCaptureList is GET /captures (spec listCaptures, installer).
func (s *Server) handleCaptureList(w http.ResponseWriter, _ *http.Request, _ Token) {
	items := []wincap.Info{}
	if s.captures != nil {
		list, err := s.captures.List()
		if err != nil {
			s.internal(w, err)
			return
		}
		items = list
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleCaptureGet is GET /captures/{id} (spec getCapture, installer):
// the window's files as a .tar.gz, byte-exact.
func (s *Server) handleCaptureGet(w http.ResponseWriter, r *http.Request, tk Token) {
	id := r.PathValue("id")
	if s.captures == nil {
		writeNotFound(w, "no such capture")
		return
	}
	var buf bytes.Buffer
	if err := s.captures.Archive(&buf, id); err != nil {
		if errors.Is(err, wincap.ErrNotFound) {
			writeNotFound(w, "no such capture")
			return
		}
		s.internal(w, err)
		return
	}
	s.st.RecordAudit(s.clock(), auditKindCapture, fmt.Sprintf("capture %s downloaded by %s", id, tk.Name))
	w.Header().Set("Content-Type", contentTypeGzip)
	w.Header().Set("Content-Disposition", `attachment; filename="foxess-capture-`+id+`.tar.gz"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// handleCaptureDelete is DELETE /captures/{id} (spec deleteCapture,
// installer); 409 while it is recording.
func (s *Server) handleCaptureDelete(w http.ResponseWriter, r *http.Request, tk Token) {
	id := r.PathValue("id")
	s.deleteKept(w, deleteSpec{
		what: "capture", auditKind: auditKindCapture, busyTitle: "Still recording",
		notFound: wincap.ErrNotFound, busy: wincap.ErrRecording,
	}, s.captures != nil, func() error { return s.captures.Delete(id) }, id, tk)
}

// deleteSpec describes a kept-file store for deleteKept.
type deleteSpec struct {
	what, auditKind, busyTitle string
	notFound, busy             error
}

// deleteKept deletes one kept item (a capture, a firmware file): 404
// for an unknown id or no store, 409 while it is busy, audited.
func (s *Server) deleteKept(w http.ResponseWriter, d deleteSpec, offered bool, del func() error, id string, tk Token) {
	if !offered {
		writeNotFound(w, "no such "+d.what)
		return
	}
	if err := del(); err != nil {
		switch {
		case errors.Is(err, d.notFound):
			writeNotFound(w, "no such "+d.what)
		case errors.Is(err, d.busy):
			writeProblem(w, http.StatusConflict, problem{Title: d.busyTitle, Code: "conflict", Detail: err.Error()})
		default:
			s.internal(w, err)
		}
		return
	}
	s.st.RecordAudit(s.clock(), d.auditKind, fmt.Sprintf("%s %s deleted by %s", d.what, id, tk.Name))
	w.WriteHeader(http.StatusNoContent)
}
