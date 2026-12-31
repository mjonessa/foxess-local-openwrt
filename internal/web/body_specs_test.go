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
//
//nolint:gocognit // scans every static file for JSON forms and specs
func TestBodySpecsCoverJSONForms(t *testing.T) {
	var block []string
	for _, f := range jsFiles(t) {
		b, err := os.ReadFile(f) //nolint:gosec // G304: the package's own static files
		if err != nil {
			t.Fatal(err)
		}
		if m := specBlock.FindStringSubmatch(string(b)); m != nil {
			block = m
			break
		}
	}
	if block == nil {
		t.Fatal("BODY_SPECS not found in any static/js file")
	}
	specced := map[string]bool{}
	for _, m := range specKeys.FindAllStringSubmatch(block[1], -1) {
		specced[m[1]] = true
	}
	seen := map[string]bool{}
	src := concatJS(t)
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

// jsFiles lists the UI scripts in stable order.
func jsFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("static", "js", "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatal("no static/js files found")
	}
	return files
}

func concatJS(t *testing.T) string {
	t.Helper()
	var sb strings.Builder
	for _, f := range jsFiles(t) {
		b, err := os.ReadFile(f) //nolint:gosec // G304: the package's own static files
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return sb.String()
}
