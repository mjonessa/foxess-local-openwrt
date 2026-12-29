package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"foxesslocal/internal/store"
)

// TestReportNamesNobody: every kind of audit row that names who acted,
// in the words the writers use, loses the name; its dates move with the
// rest, and home addresses go.
func TestReportNamesNobody(t *testing.T) {
	in := fixture()
	in.Report = &Report{Description: "seen from fd00::12 too"}
	in.TokenNames = []string{"Kitchen", "Kitchen tablet"}
	for kind, detail := range map[string]string{
		"command":               `{"source":"Anna phone","source_role":"standard","action":"allow","summary":"override ended by Anna phone","confirmed":"yes"}`,
		"update":                "v0.1.0 → v0.2.0 by Kitchen tablet; restarting",
		"maintenance":           "opened (30m0s) by Kitchen tablet — mode off overridden until 2026-11-20T10:30:00+11:00",
		"maintenance-b":         "re-armed (30m0s) by Kitchen tablet — now expires 2026-11-20T10:30:00Z",
		"maintenance-c":         "closed by Bob — mode off restored",
		"forward-mode":          "→ full by Kitchen tablet",
		"write-override":        "revoked by Kitchen tablet",
		"setting":               "setup completed by Anna phone",
		"device-scan":           `model "KH10", 4 blocks, by Kitchen`,
		"capture":               "capture 7 deleted by Kitchen tablet",
		"bundle":                "24h, 3 frames, 2 identifiers redacted, by Bob",
		"synthetic-ack-opened":  "Kitchen tablet: until 2026-11-20T10:30:00Z",
		"synthetic-ack-closed":  "Bob",
		"note-without-by":       "Kitchen, Kitchen and Anna phone did it on 2026-11-20",
		"flow-refused":          "fe80::1 -> 2001:db8::7: refused",
		"flow-refused-with-mac": "02:aa:bb:cc:dd:ee seen at 10:11:12",
	} {
		in.Events = append(in.Events, store.AuditEvent{TS: in.Now, Kind: kind, Detail: detail})
	}
	var buf bytes.Buffer
	if _, err := Build(&buf, in); err != nil {
		t.Fatal(err)
	}
	raw := string(untar(t, buf.Bytes())["report.json"])
	for _, leak := range []string{"Kitchen", "tablet", "Anna", "Bob", "2026-", "fe80", "fd00", "2001:db8", "02:aa"} {
		if strings.Contains(raw, leak) {
			t.Errorf("%q is left in\n%s", leak, raw)
		}
	}
	for _, keep := range []string{"; restarting", "mode off overridden until ", "mode off restored", "10:30:00Z", "10:11:12", "source_role"} {
		if !strings.Contains(raw, keep) {
			t.Errorf("%q is lost in\n%s", keep, raw)
		}
	}
	if !json.Valid([]byte(raw)) {
		t.Error("not JSON")
	}
}

// TestEventScanFailsClosed: a name or address that got past the
// redaction stops the export.
func TestEventScanFailsClosed(t *testing.T) {
	names := []*regexp.Regexp{namePattern("Bob")}
	for _, d := range []string{"asked by Bob", "from fe80::1"} {
		if err := scanEvents([]reportEvent{{Kind: "x", Detail: d}}, names); !errors.Is(err, ErrIdentifierLeft) {
			t.Errorf("%q passed: %v", d, err)
		}
	}
	if err := scanEvents([]reportEvent{{Kind: "x", Detail: "Bobbin by a token at 10:11:12"}}, names); err != nil {
		t.Error(err)
	}
}

// TestShiftDates: a time keeps its instant relative to the others.
func TestShiftDates(t *testing.T) {
	const day = 24 * time.Hour
	got := shiftDates("2026-11-20T10:30:00+11:00, 2026-11-20, 2026-11-20T00:00:00Z", 10*day)
	if want := "2026-11-09T23:30:00Z, 2026-11-10, 2026-11-10T00:00:00Z"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
