package bundle

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"foxesslocal/internal/store"
)

// aToken stands in for a token's name. Names are the owner's own words,
// often a person or a device.
const aToken = "a token"

// Where an audit detail names who acted: " by NAME" up to the end or one
// of the known continuations, and the synthetic-ack rows, which start
// with the name ("NAME: until …") or are nothing else.
var (
	byToken       = regexp.MustCompile(` by (.+?)(; restarting$| — | \(|$)`)
	untilByToken  = regexp.MustCompile(`^(.+): until `)
	rfc3339       = regexp.MustCompile(`\b\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	plainDate     = regexp.MustCompile(`\b\d{4}-\d\d-\d\d\b`)
	macPattern    = regexp.MustCompile(`\b(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}\b`)
	ipv6Candidate = regexp.MustCompile(`[0-9a-fA-F:]*:[0-9a-fA-F:.]*`)
)

// The synthetic-ack rows' audit kinds (internal/framesvc).
const (
	kindSynAckOpened = "synthetic-ack-opened"
	kindSynAckClosed = "synthetic-ack-closed"
)

// commandSource is the part of a command row that names its token.
type commandSource struct {
	Source string `json:"source"`
}

// tokenNames are the names to remove wherever they appear: the current
// tokens', and those in the command rows (a revoked token's among them).
// The longest go first, so a name inside another leaves nothing behind.
func tokenNames(in Input) []string {
	set := map[string]bool{}
	for _, n := range in.TokenNames {
		set[n] = true
	}
	for _, e := range in.Events {
		var c commandSource
		if json.Unmarshal([]byte(e.Detail), &c) == nil {
			set[c.Source] = true
		}
	}
	delete(set, "")
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// namePattern matches a token name as a whole word.
func namePattern(name string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^\pL\pN_])` + regexp.QuoteMeta(name) + `($|[^\pL\pN_])`)
}

// withoutActor removes the name of whoever acted from an event's detail.
func withoutActor(e store.AuditEvent, names []*regexp.Regexp) string {
	d := e.Detail
	switch {
	case networkKinds[e.Kind]:
		return d
	case e.Kind == kindSynAckClosed:
		return aToken
	case e.Kind == kindSynAckOpened:
		d = untilByToken.ReplaceAllString(d, aToken+": until ")
	}
	var row map[string]any
	if json.Unmarshal([]byte(d), &row) == nil {
		return withoutActorJSON(row, names)
	}
	return withoutNames(byToken.ReplaceAllString(d, " by "+aToken+"$2"), names)
}

// withoutActorJSON is withoutActor for a command row.
func withoutActorJSON(row map[string]any, names []*regexp.Regexp) string {
	for k, v := range row {
		if s, ok := v.(string); ok {
			row[k] = withoutNames(byToken.ReplaceAllString(s, " by "+aToken+"$2"), names)
		}
	}
	if _, ok := row["source"]; ok {
		row["source"] = aToken
	}
	b, err := json.Marshal(row)
	if err != nil {
		return "" // cannot happen: it was JSON
	}
	return string(b)
}

func withoutNames(s string, names []*regexp.Regexp) string {
	for _, n := range names {
		// twice: neighbouring matches share their separator
		s = n.ReplaceAllString(n.ReplaceAllString(s, "${1}"+aToken+"${2}"), "${1}"+aToken+"${2}")
	}
	return s
}

// shiftDates moves the dates in a text with every other timestamp.
func shiftDates(s string, shift time.Duration) string {
	s = rfc3339.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339, m)
		if err != nil {
			return m
		}
		return "@" + t.Add(-shift).UTC().Format(time.RFC3339)
	})
	// a date alone; one just shifted is marked with @
	return strings.ReplaceAll(shiftPlainDates(s, shift), "@", "")
}

func shiftPlainDates(s string, shift time.Duration) string {
	var b strings.Builder
	last := 0
	for _, m := range plainDate.FindAllStringIndex(s, -1) {
		if m[0] > 0 && s[m[0]-1] == '@' {
			continue
		}
		t, err := time.Parse(time.DateOnly, s[m[0]:m[1]])
		if err != nil {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(t.Add(-shift).Format(time.DateOnly))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// redactIPv6 replaces every IPv6 address, global ones too: unlike the
// cloud's IPv4 addresses, one names the household. MAC addresses go the
// same way.
func (l lanNames) redactIPv6(s string) string {
	s = macPattern.ReplaceAllString(s, "a-mac-address")
	return ipv6Candidate.ReplaceAllStringFunc(s, func(m string) string {
		a, from, to, ok := ipv6In(m)
		if !ok {
			return m
		}
		return m[:from] + l.name(a) + m[to:]
	})
}

// ipv6In finds the address in a run of its characters: punctuation next
// to it (a sentence's full stop, "addr: text") is part of the run.
func ipv6In(m string) (addr netip.Addr, start, end int, ok bool) {
	for from := range m {
		for to := len(m); to > from; to-- {
			if a, err := netip.ParseAddr(m[from:to]); err == nil && a.Is6() && !a.IsUnspecified() {
				return a, from, to, true
			}
			if c := m[to-1]; c != ':' && c != '.' {
				break
			}
		}
		if c := m[from]; c != ':' && c != '.' {
			break
		}
	}
	return netip.Addr{}, 0, 0, false
}

// scanEvents is the fail-closed check of the events: no token name and
// no IPv6 address is left.
func scanEvents(events []reportEvent, names []*regexp.Regexp) error {
	for _, e := range events {
		if networkKinds[e.Kind] {
			continue
		}
		for _, n := range names {
			if n.MatchString(strings.ReplaceAll(e.Detail, aToken, "")) {
				return fmt.Errorf("%w (a token name in a %s event)", ErrIdentifierLeft, e.Kind)
			}
		}
	}
	for _, e := range events {
		for _, m := range ipv6Candidate.FindAllString(e.Detail, -1) {
			if _, _, _, found := ipv6In(m); found {
				return fmt.Errorf("%w (an IPv6 address in a %s event)", ErrIdentifierLeft, e.Kind)
			}
		}
	}
	return nil
}
