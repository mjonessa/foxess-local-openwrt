package mcp

import (
	"strings"
	"testing"
)

// TestResultsCarryNoSerial: get_state answers with everything but the
// inverter's serial number, whoever asks, in the text and in the
// structured content.
func TestResultsCarryNoSerial(t *testing.T) {
	in := `{"identity":{"model":"KH10","sn":"60KB10EXAMPLE01"},"soc":41.70,"list":[{"sn":"60KB10EXAMPLE01","a":"<b>"}]}`
	got := withoutSerial(in)
	if strings.Contains(got, "EXAMPLE") || strings.Contains(got, `"sn"`) {
		t.Fatalf("the serial is left: %s", got)
	}
	for _, keep := range []string{`"model":"KH10"`, "41.70", `"<b>"`} {
		if !strings.Contains(got, keep) {
			t.Errorf("lost %s: %s", keep, got)
		}
	}
	for _, same := range []string{`{"soc": 1}`, `not json "sn"`} {
		if withoutSerial(same) != same {
			t.Errorf("changed %q", same)
		}
	}
}
