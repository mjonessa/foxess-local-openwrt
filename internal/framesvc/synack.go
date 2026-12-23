package framesvc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/nicois/prox/pkg/capture"

	"foxesslocal/internal/frame"
	"foxesslocal/internal/policy"
	"foxesslocal/internal/store"
)

// The synthetic-ACK window is a recon aid, not an operating mode: while
// it is open a telemetry-mode write that the gate drops still draws its
// six-byte echo toward the cloud, so the cloud continues its push
// sequence and every later block (window params, mirrors) reaches the
// wire for capture. Nothing ever flows toward the inverter — the drop
// stands — but the cloud is told the write applied, which is false: the
// window bounds how long that lie lasts (maxSynAckDuration), marks every
// injection in the audit journal, and is inert unless explicitly opened.
var (
	// ErrSynAckTooLong refuses an over-long window at open.
	ErrSynAckTooLong = errors.New("framesvc: synthetic-ack duration over the cap")
	// ErrSynAckNotActive is Close's answer when no window is open.
	ErrSynAckNotActive = errors.New("framesvc: synthetic-ack window not active")
)

// maxSynAckDuration caps one window: a scheduler push completes in
// seconds (profile §5), so minutes suffice and the false-success hazard
// stays short.
const maxSynAckDuration = 15 * time.Minute

// The audit kinds of the window: open/close are journal events; every
// injected echo is both an injected frame row and a journal event, so
// the report never reads as a real device ACK.
const (
	auditSynAckOpen   = "synthetic-ack-opened"
	auditSynAckClose  = "synthetic-ack-closed"
	auditSynAckInject = "synthetic-ack"
)

// Open opens (or re-arms) the window for d, audited with the actor and
// the deadline.
func (s *Service) Open(d time.Duration, acting string) error {
	if d <= 0 {
		return errors.New("framesvc: synthetic-ack duration must be positive")
	}
	if d > maxSynAckDuration {
		return ErrSynAckTooLong
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	s.synUntil = now.Add(d)
	s.synOpenedAt = now
	s.st.RecordAudit(now, auditSynAckOpen,
		fmt.Sprintf("%s: until %s", acting, s.synUntil.UTC().Format(time.RFC3339)))
	return nil
}

// Close ends the window immediately; ErrSynAckNotActive when none is
// open or one has expired.
func (s *Service) Close(acting string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	if !s.synActiveLocked(now) {
		return ErrSynAckNotActive
	}
	s.synUntil = time.Time{}
	s.synOpenedAt = time.Time{}
	s.st.RecordAudit(now, auditSynAckClose, acting)
	return nil
}

// Active reports whether the window is open right now (the API seam and
// the drop path share it).
func (s *Service) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.synActiveLocked(s.clock())
}

// synActiveLocked is Active without the lock; callers hold s.mu.
func (s *Service) synActiveLocked(now time.Time) bool {
	return !s.synUntil.IsZero() && now.Before(s.synUntil)
}

// OpenedAt and ExpiresAt feed the API view (zero when inactive).
func (s *Service) OpenedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.synOpenedAt
}

// ExpiresAt is the window's deadline (zero when inactive).
func (s *Service) ExpiresAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.synUntil
}

// noteDropped audits a dropped frame and echoes it toward the cloud
// when the synthetic-ACK window asks for it: the cloud then continues
// its push sequence past the drop instead of stalling on the missing
// ACK (profile §5). The drop toward the inverter stands either way.
func (s *Service) noteDropped(connID string, fl *flow, posture policy.Posture, reason string, kind frame.Kind, f frame.Frame, now time.Time) {
	s.noteDrop(connID, fl, posture, reason, now)
	if s.echoDroppedWrite(posture, kind) {
		s.emitWriteEcho(connID, fl, f, now)
	}
}

// echoDroppedWrite reports whether a dropped frame draws an echo: a
// telemetry-mode Modbus write under an open window. The drop toward the
// inverter stands either way.
func (s *Service) echoDroppedWrite(posture policy.Posture, kind frame.Kind) bool {
	return kind == frame.KindMbWrite && posture.Mode == policy.ModeTelemetryOnly && s.Active()
}

// emitWriteEcho injects the dropped write's echo toward the cloud and
// records it (injected frame row, journal event, capture chunk). A write
// error audits inject-error and drops the injection silently: the cloud
// stalls again, which is the pre-window behaviour.
func (s *Service) emitWriteEcho(connID string, fl *flow, f frame.Frame, now time.Time) {
	echo := frame.WriteEcho(f, f.Fn)
	if echo == nil {
		return
	}
	if err := s.writeC2S(fl, echo); err != nil {
		s.st.RecordAudit(now, "inject-error", connID+": synthetic-ack: "+err.Error())
		return
	}
	s.recordInjectedC2S(connID, fl, now, echo, "synthetic-ack")
	p := f.Payload
	s.st.RecordAudit(now, auditSynAckInject, fmt.Sprintf("%s: write echo @%#04x x%d",
		connID, binary.BigEndian.Uint16(p[2:4]), binary.BigEndian.Uint16(p[4:6])))
	if s.capture != nil {
		s.capture(connID, false, echo)
	}
}

// writeC2S writes one chunk toward the cloud (the inverter's direction),
// waiting for the pipe like writeS2C does toward the inverter.
func (s *Service) writeC2S(fl *flow, data []byte) error {
	select {
	case <-fl.hc.Ready():
	case <-fl.hc.Done():
		return errors.New("framesvc: flow closed before write")
	case <-fl.quit:
		return errors.New("framesvc: shutting down")
	}
	if _, err := fl.hc.WriteC2S(data); err != nil {
		return fmt.Errorf("framesvc: write: %w", err)
	}
	return nil
}

// recordInjectedC2S is recordInjected for cloud-bound bytes (the
// bootstrap trio's twin on the other direction).
func (s *Service) recordInjectedC2S(connID string, fl *flow, now time.Time, raw []byte, origin string) {
	frs, _ := frame.Split(raw, 0)
	for i := range frs {
		kind, _ := frame.Decode(frs[i])
		s.st.RecordFrame(s.frameRecord(connID, fl, capture.DirC2S, now, frs[i], kind, store.DecisionInjected, "", origin))
	}
}
