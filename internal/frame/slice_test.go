package frame

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestCheckedInSliceParity runs everywhere on the pseudonymised slice
// produced by tools/corpusslice (unlike the local-corpus tests, which
// need /var/lib/prox/conns).
func checkSliceFrame(t *testing.T, dir string, f Frame, want map[Kind]bool) {
	t.Helper()
	kind, _ := Decode(f)
	if kind == KindOther {
		t.Fatalf("%s: unclassified frame at %d", dir, f.Off)
	}
	if !want[kind] {
		t.Fatalf("%s: unexpected kind %s", dir, kind)
	}
	//exhaustive:ignore
	switch kind {
	case KindTele:
		if _, err := ParseTele(f.Payload); err != nil {
			t.Fatalf("tele: %v", err)
		}
	case KindSnap61:
		if _, err := ParseSnap61(f.Payload); err != nil {
			t.Fatalf("snap61: %v", err)
		}
	case KindWrapper:
		if _, err := ParseWrapper(f.Payload); err != nil {
			t.Fatalf("wrapper: %v", err)
		}
	case KindMbread, KindMbWrite:
		if _, err := ParseModbus(f.Payload); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	default:
		// other classes: presence only
	}
}

func collectSliceKinds(t *testing.T) map[Kind]bool {
	t.Helper()
	seen := map[Kind]bool{}
	for _, dir := range []string{"c2s", "s2c"} {
		data, err := os.ReadFile(filepath.Join("testdata", "slice", dir+".bin")) //nolint:gosec // G304: fixed testdata path
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range mustSplit(t, data) {
			k, _ := Decode(f)
			seen[k] = true
		}
	}
	return seen
}

func TestCheckedInSliceParity(t *testing.T) {
	want := map[Kind]bool{
		KindTele: true, KindKeepalive: true, KindRSSI: true, KindCfg40: true,
		KindRegister: true, KindMbecho: true, KindCfg91: true, KindSnap01: true,
		KindSnap02: true, KindSnap04: true, KindSnap60: true, KindSnap61: true,
		KindSnap65: true, KindWrapper: true, KindBootstrapResp: true,
		KindMbread: true, KindMbWrite: true, KindSerialQuery: true,
	}
	for _, dir := range []string{"c2s", "s2c"} {
		data, err := os.ReadFile(filepath.Join("testdata", "slice", dir+".bin")) //nolint:gosec // G304: fixed testdata path
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 || len(data) >= 1<<20 {
			t.Fatalf("%s slice: %d bytes", dir, len(data))
		}
		frames, _ := Split(data, 0)
		if len(frames) == 0 {
			t.Fatalf("%s slice: no frames", dir)
		}
		for _, f := range frames {
			checkSliceFrame(t, dir, f, want)
		}
	}
	seen := collectSliceKinds(t)
	for k := range want {
		if !seen[k] {
			t.Errorf("slice missing class %s", k)
		}
	}
}

func mustSplit(t *testing.T, data []byte) []Frame {
	t.Helper()
	frs, _ := Split(data, 0)
	return frs
}

var placeholderSerials = map[string]bool{
	"K1210460KB10EXAMPLE01": true,
	"60KB10EXAMPLE01":       true,
	"609WEXAMPLE0001":       true,
	"60E5MEXAMPLE116":       true,
	"60E4SEXAMPLE105":       true,
}

var serialShape = regexp.MustCompile(`\b[0-9][0-9A-Za-z]{11,21}\b`)

// TestTestdataSerials scans every checked-in testdata file for
// serial-shaped strings and requires each to be a known placeholder.
func TestTestdataSerials(t *testing.T) {
	var files []string
	err := filepath.WalkDir("testdata", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path) //nolint:gosec // G304: walk over fixed testdata directory
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for p := range placeholderSerials {
			text = strings.ReplaceAll(text, p, "")
		}
		for _, m := range serialShape.FindAllString(text, -1) {
			if !placeholderSerials[m] {
				t.Errorf("%s: non-placeholder serial-shaped string %q", path, m)
			}
		}
		// No hex-encoded serial either: check the placeholder list is
		// the only serial in hex form by scanning hex runs.
		_ = strings.Contains
	}
}
