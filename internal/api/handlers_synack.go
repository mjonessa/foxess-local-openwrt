package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"foxesslocal/internal/framesvc"
)

// synAckView is the GET/POST/DELETE /synthetic-ack body: the window
// state plus whether its traffic is being captured. The nulls mirror the
// State.as_of pattern: set only while the window is active.
type synAckView struct {
	Active     bool       `json:"active"`
	OpenedAt   *time.Time `json:"opened_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	RemainingS int64      `json:"remaining_s"`
	Capturing  bool       `json:"capturing"`
}

// SynAckWindow is the synthetic-ack seam (production wires
// *framesvc.Service; the tests pass a fake). The window echoes dropped
// telemetry-mode writes to the cloud so recon captures the push
// sequence's later blocks; it never passes anything toward the inverter.
type SynAckWindow interface {
	Open(d time.Duration, acting string) error
	Close(acting string) error
	Active() bool
	OpenedAt() time.Time
	ExpiresAt() time.Time
}

// WithSynAck offers the synthetic-ACK window (owner, 2026-12-17).
func WithSynAck(w SynAckWindow) ServerOption {
	return func(s *Server) { s.syn = w }
}

// openSynWindow claims the recording and opens the window under one
// lock: a concurrent sweep must never see the gap between the two and
// stop a recording that was just claimed.
func (s *Server) openSynWindow(d time.Duration, actor string, capture bool) (started bool, err error) {
	s.winMu.Lock()
	defer s.winMu.Unlock()
	s.clearExpiredClaim("syn", s.syn.Active())
	started, err = s.capStart("syn", capture)
	if err != nil {
		return false, err
	}
	if err := s.syn.Open(d, actor); err != nil {
		if started {
			s.capClear("syn")
		}
		return false, err
	}
	return started, nil
}

// closeSynWindow ends the window and releases its recording claim under
// one lock, for the same reason as openSynWindow.
func (s *Server) closeSynWindow(actor string) error {
	s.winMu.Lock()
	defer s.winMu.Unlock()
	if err := s.syn.Close(actor); err != nil {
		return err
	}
	s.capClear("syn")
	return nil
}

// handleSynAckGet is GET /synthetic-ack (read-only): the window state.
func (s *Server) handleSynAckGet(w http.ResponseWriter, _ *http.Request, _ Token) {
	s.writeSynAck(w)
}

// writeSynAck answers with the window's state (sweeping expired claims
// first, so an expired window reports — and ends — its recording).
func (s *Server) writeSynAck(w http.ResponseWriter) {
	s.sweepWindowCaptures()
	view := synAckView{}
	if s.syn != nil && s.syn.Active() {
		view.Capturing = s.capWanted("syn") && s.capturing()
		opened, expires := s.syn.OpenedAt(), s.syn.ExpiresAt()
		view.Active = true
		view.OpenedAt = &opened
		view.ExpiresAt = &expires
		if rem := int64(expires.Sub(s.clock()).Seconds()); rem > 0 {
			view.RemainingS = rem
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// handleSynAckOpen is POST /synthetic-ack (installer): opens the window
// (or re-arms an active one). The body is optional: {"duration":"5m"}
// (a Go duration string; empty/absent → 400 — an absent body must never
// open the window by accident) and {"capture":true} to record the
// window's traffic byte-exact, like a maintenance window's capture.
func (s *Server) handleSynAckOpen(w http.ResponseWriter, r *http.Request, tk Token) {
	if s.syn == nil {
		writeProblem(w, http.StatusServiceUnavailable, problem{
			Title: "Synthetic-ack unavailable", Code: "synthetic_ack_unavailable",
		})
		return
	}
	var body struct {
		Duration string `json:"duration"`
		Capture  bool   `json:"capture"`
	}
	if err := readBody(r, &body); err != nil && !errors.Is(err, io.EOF) {
		writeProblem(w, http.StatusBadRequest, badField("body", err.Error()))
		return
	}
	if body.Duration == "" {
		writeProblem(w, http.StatusBadRequest, badField("duration", "required, like 5m"))
		return
	}
	d, err := time.ParseDuration(body.Duration)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, badField("duration", "must be a duration like 5m or 10m"))
		return
	}
	if d <= 0 {
		writeProblem(w, http.StatusBadRequest, badField("duration", "must be positive"))
		return
	}
	if body.Capture && s.captures == nil {
		writeProblem(w, http.StatusBadRequest, badField("capture", "captures are not available on this server"))
		return
	}
	// The recording starts before the window opens, under one lock: a
	// failed open must never leave false-success replies running
	// without it, nor a sweep cut a recording that was just claimed.
	if _, err := s.openSynWindow(d, tk.Name, body.Capture); err != nil {
		if errors.Is(err, framesvc.ErrSynAckTooLong) {
			writeProblem(w, http.StatusBadRequest, badField("duration", err.Error()))
			return
		}
		s.internal(w, err)
		return
	}
	s.writeSynAck(w)
}

// handleSynAckClose is DELETE /synthetic-ack (installer): closes the
// active window immediately; 409 when none is active.
func (s *Server) handleSynAckClose(w http.ResponseWriter, _ *http.Request, tk Token) {
	if s.syn == nil {
		writeProblem(w, http.StatusServiceUnavailable, problem{
			Title: "Synthetic-ack unavailable", Code: "synthetic_ack_unavailable",
		})
		return
	}
	if err := s.closeSynWindow(tk.Name); err != nil {
		if errors.Is(err, framesvc.ErrSynAckNotActive) {
			writeProblem(w, http.StatusConflict, problem{
				Title:  "Synthetic-ack not active",
				Code:   "synthetic_ack_not_active",
				Detail: err.Error(),
			})
			return
		}
		s.internal(w, err)
		return
	}
	s.writeSynAck(w)
}
