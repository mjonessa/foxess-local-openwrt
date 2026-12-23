package main

import (
	"os"
	"strings"
	"testing"
)

// TestCheck: the version sections follow semver and the bump rules —
// each version is exactly the next one its entries call for (raised,
// never lowered), newest first, dated, no gaps or repeats.
func TestCheck(t *testing.T) {
	if err := check(sample, nil); err != nil {
		t.Fatalf("the sample: %v", err)
	}
	bad := map[string]string{
		"not semver":        strings.Replace(sample, "## [v0.1.1]", "## [v0.1.1.1]", 1),
		"no v prefix":       strings.Replace(sample, "## [v0.1.1]", "## [0.1.1]", 1),
		"leading zero":      strings.Replace(sample, "## [v0.1.1]", "## [v0.01.1]", 1),
		"prerelease":        strings.Replace(sample, "## [v0.1.1]", "## [v0.1.1-rc.1]", 1),
		"no date":           strings.Replace(sample, "## [v0.1.1] - 2026-11-18", "## [v0.1.1]", 1),
		"bad date":          strings.Replace(sample, "## [v0.1.1] - 2026-11-18", "## [v0.1.1] - 2026-13-01", 1),
		"dates go forward":  strings.Replace(sample, "## [v0.1.0] - 2026-11-18", "## [v0.1.0] - 2026-11-19", 1),
		"skipped a patch":   strings.Replace(sample, "## [v0.1.1]", "## [v0.1.2]", 1),
		"patch for Added":   strings.Replace(sample, "### Fixed\n- key IDs", "### Added\n- key IDs", 1),
		"skipped a minor":   strings.Replace(sample, "## [v0.1.1]", "## [v0.3.0]", 1),
		"older above newer": "## [Unreleased]\n\n## [v0.1.0] - 2026-11-18\n\n### Added\n- a\n\n## [v0.1.1] - 2026-11-18\n\n### Fixed\n- b\n",
		"repeated":          "## [Unreleased]\n\n## [v0.1.0] - 2026-11-18\n\n### Added\n- a\n\n## [v0.1.0] - 2026-11-18\n\n### Added\n- b\n",
		"empty version":     strings.Replace(sample, "### Fixed\n- key IDs read as minisign prints them\n", "", 1),
		"first not from 0":  strings.Replace(sample, "## [v0.1.0]", "## [v0.0.9]", 1),
	}
	for name, text := range bad {
		if err := check(text, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// raising the bump (BUMP=minor) is allowed: Fixed only, as a minor
	if err := check(strings.Replace(sample, "## [v0.1.1]", "## [v0.2.0]", 1), nil); err != nil {
		t.Errorf("a raised bump: %v", err)
	}
	// pre-1.0 a breaking change is a minor bump
	if err := check(strings.Replace(strings.Replace(sample, "## [v0.1.1]", "## [v0.2.0]", 1),
		"### Fixed\n- key IDs", "### Breaking\n- key IDs", 1), nil); err != nil {
		t.Errorf("pre-1.0 breaking as minor: %v", err)
	}
	// from 1.0 it is a major one
	v1 := strings.NewReplacer("## [v0.1.1]", "## [v1.1.0]", "## [v0.1.0]", "## [v1.0.0]").Replace(sample)
	v1 = strings.Replace(v1, "### Fixed\n- key IDs", "### Breaking\n- key IDs", 1)
	if err := check(v1, nil); err == nil {
		t.Error("a breaking change as a minor bump after 1.0: accepted")
	}
	// v1.0.0 itself may follow any 0.x release (an explicit BUMP=major)
	if err := check(strings.Replace(sample, "## [v0.1.1]", "## [v1.0.0]", 1), nil); err != nil {
		t.Errorf("v1.0.0 after v0.1.0: %v", err)
	}
}

// TestCheckWidth: entry lines stay within the file's wrap; a line whose
// only excess is one unbreakable token longer than the limit is left alone.
func TestCheckWidth(t *testing.T) {
	wide := strings.Replace(sample, "- key IDs read as minisign prints them",
		"- key IDs read as minisign prints them and the entry keeps going well past the wrap", 1)
	if err := check(wide, nil); err == nil || !strings.Contains(err.Error(), "reflow") {
		t.Errorf("an over-wide entry line: %v", err)
	}
	long := "- see https://example.com/" + strings.Repeat("path/", 12) + " for the details of it"
	url := strings.Replace(sample, "## [Unreleased]", "## [Unreleased]\n\n### Added\n"+long, 1)
	if err := check(url, nil); err != nil {
		t.Errorf("an unbreakable token: %v", err)
	}
}

// TestCheckTags: with the git tags, every final tag has a section and
// every section but the newest has a tag (the release commit is made
// before its tag); prerelease tags need no section.
func TestCheckTags(t *testing.T) {
	tags := []string{v010, v011, "v0.1.1-rc.1", "v0.1.2-rc.1"}
	if err := check(sample, tags); err != nil {
		t.Fatalf("matching tags: %v", err)
	}
	if err := check(sample, []string{v011}); err == nil {
		t.Error("an untagged older section: accepted")
	}
	if err := check(sample, []string{v010}); err != nil {
		t.Errorf("the newest section not tagged yet: %v", err)
	}
	if err := check(sample, append(tags, "v0.1.2")); err == nil {
		t.Error("a final tag with no section: accepted")
	}
}

// TestRepoChangelogChecks: the repository's CHANGELOG.md passes.
func TestRepoChangelogChecks(t *testing.T) {
	b, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := check(string(b), nil); err != nil {
		t.Fatal(err)
	}
}
