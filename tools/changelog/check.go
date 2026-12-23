package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// semverRe is a release version as a section names it: vMAJOR.MINOR.PATCH,
// no leading zeros, no prerelease or build suffix (prereleases take the
// Unreleased section as their notes and get no section of their own).
var semverRe = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// datedRe is what follows a version's "## [vX.Y.Z]".
var datedRe = regexp.MustCompile(`^ - (\d{4}-\d{2}-\d{2})$`)

// finalTagRe is a release tag (not a prerelease).
var finalTagRe = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type semver [3]int

func parseSemver(s string) (semver, bool) {
	m := semverRe.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	var v semver
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// stepLevel is the bump that takes from to to: exactly one step at some
// level (the next patch, the next minor with patch 0, the next major
// with minor and patch 0); ok is false for anything else (a gap, a
// repeat, a step back).
func stepLevel(from, to semver) (int, bool) {
	switch to {
	case semver{from[0] + 1, 0, 0}:
		return major, true
	case semver{from[0], from[1] + 1, 0}:
		return minor, true
	case semver{from[0], from[1], from[2] + 1}:
		return patch, true
	}
	return 0, false
}

// requiredLevel is the bump a section's categories call for (a breaking
// change is a minor bump before 1.0).
func requiredLevel(from semver, cats []string) int {
	level := patch
	for _, c := range cats {
		level = max(level, categories[c])
	}
	if level == major && from[0] == 0 {
		level = minor
	}
	return level
}

// check validates CHANGELOG.md beyond parse: every section after
// [Unreleased] is "## [vX.Y.Z] - YYYY-MM-DD" with a strict semver
// release version and a real date; the sections run newest first, the
// dates never increase; each version has entries and is exactly one
// step after the one below it (the oldest after v0.0.0), at no less
// than the level its categories call for (make tag's rule: BUMP may
// raise it, never lower it). With tags (the repo's git tags), every
// release tag has a section and every section but the newest has a
// tag — the newest may be the release commit, made before its tag. No
// line runs past the file's wrap (checkWidth).
func check(text string, tags []string) error {
	cl, err := parse(text)
	if err != nil {
		return err
	}
	vers := cl.sections[1:]
	parsed, dates, errs := checkHeadings(vers)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	errs = checkSteps(vers, parsed, dates)
	errs = append(errs, checkTags(vers, tags)...)
	errs = append(errs, checkWidth(text)...)
	return errors.Join(errs...)
}

// maxEntryWidth is the column CHANGELOG.md is hand-wrapped to: entries
// fold at word boundaries so every line stays within it.
const maxEntryWidth = 72

// checkWidth flags lines wider than the wrap convention: the drift it
// guards against is an entry written as one long line (the v0.8.0 clock
// fixes ran to 340 characters while the file wraps at 72). A line whose
// only excess is one unbreakable token longer than the limit - a path
// or URL that cannot fold - is left alone.
func checkWidth(text string) []error {
	var errs []error
	for i, line := range strings.Split(text, "\n") {
		w := utf8.RuneCountInString(line)
		if w <= maxEntryWidth {
			continue
		}
		unbreakable := false
		for tok := range strings.FieldsSeq(line) {
			if utf8.RuneCountInString(tok) > maxEntryWidth {
				unbreakable = true
				break
			}
		}
		if unbreakable {
			continue
		}
		errs = append(errs, fmt.Errorf("%s:%d: line is %d columns (max %d): reflow at word boundaries",
			file, i+1, w, maxEntryWidth))
	}
	return errs
}

// sectionErr is an error about one section, at its heading.
func sectionErr(s section, format string, a ...any) error {
	return fmt.Errorf("%s:%d: [%s] %s", file, s.line, s.name, fmt.Sprintf(format, a...))
}

// checkHeadings reads each version section's heading: its version, its
// date, and that it has entries.
func checkHeadings(vers []section) ([]semver, []time.Time, []error) {
	var errs []error
	parsed := make([]semver, len(vers))
	dates := make([]time.Time, len(vers))
	for i, s := range vers {
		if len(s.cats) == 0 {
			errs = append(errs, sectionErr(s, "has no entries"))
		}
		v, ok := parseSemver(s.name)
		if !ok {
			errs = append(errs, sectionErr(s, "is not a release version like v1.2.3 (semver, no leading zeros, no -rc suffix)"))
			continue
		}
		parsed[i] = v
		m := datedRe.FindStringSubmatch(s.rest)
		if m == nil {
			errs = append(errs, sectionErr(s, "the heading must be \"## [%s] - YYYY-MM-DD\"", s.name))
			continue
		}
		d, err := time.Parse(time.DateOnly, m[1])
		if err != nil {
			errs = append(errs, sectionErr(s, "date %q is not a real date", m[1]))
			continue
		}
		dates[i] = d
	}
	return parsed, dates, errs
}

// checkSteps: each version one step after the section below it (the
// oldest after v0.0.0), at no less than its entries' level, dated no
// earlier.
func checkSteps(vers []section, parsed []semver, dates []time.Time) []error {
	var errs []error
	for i, s := range vers {
		from := semver{}
		if i+1 < len(vers) {
			from = parsed[i+1]
			if dates[i].Before(dates[i+1]) {
				errs = append(errs, sectionErr(s, "is dated before %s, the section below it", vers[i+1].name))
			}
		}
		level, ok := stepLevel(from, parsed[i])
		if !ok {
			errs = append(errs, sectionErr(s, "does not follow v%d.%d.%d (the section below it) by one patch, minor or major step",
				from[0], from[1], from[2]))
			continue
		}
		if need := requiredLevel(from, s.cats); level < need {
			errs = append(errs, sectionErr(s, "is a %s bump, but its entries (%s) call for %s: v%s",
				nameOf(level), strings.Join(s.cats, ", "), nameOf(need), nextAt(from, need)))
		}
	}
	return errs
}

// nextAt is from bumped at level, without the v.
func nextAt(from semver, level int) string {
	v := from
	switch level {
	case major:
		v = semver{v[0] + 1, 0, 0}
	case minor:
		v = semver{v[0], v[1] + 1, 0}
	default:
		v[2]++
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

// checkTags compares the version sections with the release tags (none
// given: not checked).
func checkTags(vers []section, tags []string) []error {
	if tags == nil {
		return nil
	}
	tagged := map[string]bool{}
	for _, t := range tags {
		if finalTagRe.MatchString(t) {
			tagged[t] = true
		}
	}
	var errs []error
	have := map[string]bool{}
	for i, s := range vers {
		have[s.name] = true
		if i > 0 && !tagged[s.name] {
			errs = append(errs, sectionErr(s, "has no git tag"))
		}
	}
	for t := range tagged {
		if !have[t] {
			errs = append(errs, fmt.Errorf("%s: tag %s has no section", file, t))
		}
	}
	return errs
}
