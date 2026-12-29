package web

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestActionsHandled (2026-12-16): every button the UI renders with a
// literal data-action has a case in the JS modules' one data-action click
// dispatcher. The clock-keeping "Save" (setup-clock-tol) had a case in
// setupAction, but the dispatcher never routed it there, so the button
// did nothing and said nothing.
//
//nolint:gocognit // scans every static file for actions and cases
func TestActionsHandled(t *testing.T) {
	files, _ := filepath.Glob("static/js/*.js")
	files = append(files, "static/index.html")
	actionRE := regexp.MustCompile(`data-action="([a-z0-9-]+)"`)
	caseRE := regexp.MustCompile(`case "([a-z0-9-]+)":`)
	actions := map[string]string{}
	var cases []string
	var body string
	found := false
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // G304: the package's own static files
		if err != nil {
			t.Fatal(err)
		}
		if _, rest, ok := strings.Cut(string(b), "switch (t.dataset.action) {"); ok {
			if b2, _, ok2 := strings.Cut(rest, "\n});"); ok2 {
				body, found = b2, true
				break
			}
		}
	}
	if !found {
		t.Fatal("the data-action dispatcher is not found in any static/js file")
	}
	for _, m := range caseRE.FindAllStringSubmatch(body, -1) {
		cases = append(cases, m[1])
	}
	for _, f := range files {
		src, err := os.ReadFile(f) //nolint:gosec // G304: the package's own static files
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range actionRE.FindAllSubmatch(src, -1) {
			actions[string(m[1])] = f
		}
	}
	if len(actions) == 0 {
		t.Fatal("no data-action attributes found")
	}
	for a, f := range actions {
		if !slices.Contains(cases, a) {
			t.Errorf("%s: data-action=%q has no handler case", f, a)
		}
	}
}
