package framesvc

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nicois/prox/pkg/hooks"
)

// auditRefused is the audit kind of a refused connection.
const auditRefused = "flow-refused"

// refusedEvery spaces the audit rows of refused connections: any LAN
// host can make them, and each row is an immediate database commit.
const refusedEvery = time.Minute

// refusals counts the refused connections since the last audited one.
type refusals struct {
	mu   sync.Mutex
	last time.Time
	more int
}

// noteRefused audits and logs a refused connection, at most once per
// refusedEvery; the next row says how many went unrecorded.
func (s *Service) noteRefused(c *hooks.Conn, reason string, now time.Time) {
	r := &s.refused
	r.mu.Lock()
	if !r.last.IsZero() && now.Sub(r.last) < refusedEvery {
		r.more++
		r.mu.Unlock()
		return
	}
	more := r.more
	r.last, r.more = now, 0
	r.mu.Unlock()
	detail := fmt.Sprintf("%s -> %s: %s", c.Src, c.Dst, reason)
	if more > 0 {
		detail += fmt.Sprintf(" (%d more since the last entry)", more)
	}
	s.st.RecordAudit(now, auditRefused, detail)
	slog.Warn("framesvc: connection to the inverter port refused", "client", c.Src, "reason", reason, "unreported", more)
}
