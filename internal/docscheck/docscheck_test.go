package docscheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRealTree(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if problems := Check(root); len(problems) > 0 {
		t.Fatalf("docscheck problems:\n%s", strings.Join(problems, "\n"))
	}
}

func TestCheckFixtures(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		want    string // substring every case must report; "" means clean
	}{
		{"ok tree passes", "ok", ""},
		{"duplicate definition", "dup", "duplicate definition of C-001"},
		{"undefined citation", "undefined", "undefined ID C-099"},
		{"bad traces test and path", "badtraces", "TestMissing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := Check(filepath.Join("testdata", tc.fixture))
			if tc.want == "" {
				if len(problems) > 0 {
					t.Fatalf("want clean, got:\n%s", strings.Join(problems, "\n"))
				}
				return
			}
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("want %q in problems, got:\n%s", tc.want, joined)
			}
			if tc.fixture == "badtraces" && !strings.Contains(joined, "internal/gone") {
				t.Fatalf("want missing path reported, got:\n%s", joined)
			}
		})
	}
}

func TestCheckDoesNotScanFixtures(t *testing.T) {
	// The fixture trees themselves contain deliberate defects; the
	// real-tree run must not see them (Check skips its own package).
	if _, err := os.Stat("testdata/dup/docs/knowledge/c.md"); err != nil {
		t.Fatal(err)
	}
}
