package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// jsonFormTag matches one HTML tag in the UI templates that asks htmx
// for a JSON body.
var jsonFormTag = regexp.MustCompile(`<[^>]*hx-encoding="json"[^>]*>`)

var tagCmd = regexp.MustCompile(`data-cmd="([^"]+)"`)

var specKeys = regexp.MustCompile(`(?m)^\s*"?([a-z][a-z-]*)"?: \{`)

var specBlock = regexp.MustCompile(`(?s)const BODY_SPECS = \{(.*?)\n};`)

// TestBodySpecsCoverJSONForms: every htmx element posting a form with
// hx-encoding="json" and no static hx-vals must have its data-cmd
// registered in BODY_SPECS. Without an entry jsonBody returns null,
// htmx falls back to its URL-encoded default body and the strict API
// decoder rejects it — the failure looks like "the button does nothing"
// (a 400 problem body renders as an ordinary toast). The synthetic-ack
// control shipped silent until this guard existed. "schedule" is
// special-cased in jsonBody (nested groups) and needs no entry.
func TestBodySpecsCoverJSONForms(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("static", "js", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	block := specBlock.FindStringSubmatch(src)
	if block == nil {
		t.Fatal("BODY_SPECS not found in app.js")
	}
	specced := map[string]bool{}
	for _, m := range specKeys.FindAllStringSubmatch(block[1], -1) {
		specced[m[1]] = true
	}
	seen := map[string]bool{}
	for _, tag := range jsonFormTag.FindAllString(src, -1) {
		if regexp.MustCompile(`hx-vals=`).MatchString(tag) {
			continue // static JSON body: htmx parses hx-vals itself
		}
		m := tagCmd.FindStringSubmatch(tag)
		if m == nil || strings.HasPrefix(m[1], "${") {
			continue // no command id, or a template placeholder: not statically resolvable
		}
		seen[m[1]] = true
		if m[1] == "schedule" || specced[m[1]] {
			continue
		}
		t.Errorf("data-cmd %q posts hx-encoding=json but BODY_SPECS has no entry (jsonBody would fall back to URL-encoded)", m[1])
	}
	for _, want := range []string{"maint-open", "syn-open"} {
		if !seen[want] {
			t.Fatalf("the scan never saw a tag for %q: templates or the tag regex changed, so this guard would pass vacuously", want)
		}
	}
}
