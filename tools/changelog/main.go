// Command changelog reads CHANGELOG.md (Keep a Changelog form) for the
// release tooling (owner, 2026-11-18):
//
//	changelog next -from v0.1.1 [-bump minor]  # the next version, from the Unreleased entries
//	changelog release -version v0.1.2 [-date YYYY-MM-DD]  # Unreleased becomes that version
//	changelog notes -version v0.1.2            # that version's section (the release notes)
//	changelog check [-tags]                    # semver, width and bump rules (check.go); -tags: against the git tags
//
// The bump: Breaking or Removed → major (minor before 1.0); Added →
// minor; Changed, Deprecated, Fixed, Security → patch. -bump may raise
// it, never lower it. An empty Unreleased section is an error: every
// release says what is in it.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	file      = "CHANGELOG.md"
	fileMode  = 0o644 // a tracked text file
	minArgs   = 2     // the command name and a subcommand
	exitUsage = 2
)

// The bump levels, smallest first.
const (
	patch = iota
	minor
	major
)

var levelNames = map[string]int{"patch": patch, "minor": minor, "major": major}

// categories and the bump each implies.
var categories = map[string]int{
	"Breaking": major, "Removed": major,
	"Added":   minor,
	"Changed": patch, "Deprecated": patch, "Fixed": patch, "Security": patch,
}

var (
	sectionRe = regexp.MustCompile(`^## \[([^\]]+)\](.*)$`)
	catRe     = regexp.MustCompile(`^### (.+?)\s*$`)
)

const unreleasedName = "Unreleased"

// section is one "## [name]" block: its categories in order, each with
// its entry count.
type section struct {
	name    string
	rest    string // the heading after "[name]": " - YYYY-MM-DD" for a version
	line    int
	cats    []string
	entries map[string]int
}

type changelog struct{ sections []section }

// parse checks the structure: an [Unreleased] section, known categories,
// and no category without entries.
func parse(text string) (changelog, error) {
	var p parser
	for i, line := range strings.Split(text, "\n") {
		if err := p.line(i+1, line); err != nil {
			return p.cl, err
		}
	}
	if err := p.closeCat(); err != nil {
		return p.cl, err
	}
	if len(p.cl.sections) == 0 || p.cl.sections[0].name != unreleasedName {
		return p.cl, fmt.Errorf("%s: the first section must be ## [%s]", file, unreleasedName)
	}
	return p.cl, nil
}

// parser reads the changelog a line at a time.
type parser struct {
	cl  changelog
	cur *section // nil before the first section (the introduction)
	cat string   // the open category
}

func (p *parser) line(n int, line string) error {
	if m := sectionRe.FindStringSubmatch(line); m != nil {
		if err := p.closeCat(); err != nil {
			return err
		}
		p.cl.sections = append(p.cl.sections, section{name: m[1], rest: m[2], line: n, entries: map[string]int{}})
		p.cur, p.cat = &p.cl.sections[len(p.cl.sections)-1], ""
		return nil
	}
	if p.cur == nil {
		return nil
	}
	if m := catRe.FindStringSubmatch(line); m != nil {
		if err := p.closeCat(); err != nil {
			return err
		}
		if _, ok := categories[m[1]]; !ok {
			return fmt.Errorf("%s:%d: unknown category %q (one of Breaking, Added, Changed, Deprecated, Removed, Fixed, Security)", file, n, m[1])
		}
		p.cat = m[1]
		p.cur.cats = append(p.cur.cats, p.cat)
		return nil
	}
	if p.cat != "" && strings.HasPrefix(line, "- ") {
		p.cur.entries[p.cat]++
	}
	return nil
}

// closeCat: a category must have entries.
func (p *parser) closeCat() error {
	if p.cur != nil && p.cat != "" && p.cur.entries[p.cat] == 0 {
		return fmt.Errorf("%s: [%s] ### %s has no entries", file, p.cur.name, p.cat)
	}
	return nil
}

// unreleased lists the Unreleased section's categories.
func (cl changelog) unreleased() []string { return cl.sections[0].cats }

// has reports whether a section for name exists.
func (cl changelog) has(name string) bool {
	return slices.ContainsFunc(cl.sections, func(s section) bool { return s.name == name })
}

// next is the version after from for entries in cats; override ("",
// minor, major, patch) may raise the bump.
func next(from string, cats []string, override string) (string, error) {
	if len(cats) == 0 {
		return "", errors.New("nothing under [Unreleased]: add entries to CHANGELOG.md first")
	}
	if from == "" {
		from = "v0.0.0"
	}
	v, ok := parseSemver(from)
	if !ok {
		return "", fmt.Errorf("%q is not a version like v1.2.3", from)
	}
	// the entries' level (a breaking change is minor before 1.0); an
	// explicit override may raise it — BUMP=major from 0.x is v1.0.0
	level := requiredLevel(v, cats)
	if override != "" {
		o, ok := levelNames[override]
		if !ok {
			return "", fmt.Errorf("bump %q: one of patch, minor, major", override)
		}
		if o < level {
			return "", fmt.Errorf("bump %s is below what the entries need (%s)", override, nameOf(level))
		}
		level = o
	}
	return "v" + nextAt(v, level), nil
}

func nameOf(level int) string {
	for n, l := range levelNames {
		if l == level {
			return n
		}
	}
	return "?"
}

// release turns the Unreleased entries into version's section, dated,
// under a fresh empty [Unreleased].
func release(text, version, date string) (string, error) {
	cl, err := parse(text)
	if err != nil {
		return "", err
	}
	if len(cl.unreleased()) == 0 {
		return "", errors.New("nothing under [Unreleased]")
	}
	if cl.has(version) {
		return "", fmt.Errorf("%s already has a section", version)
	}
	head := "## [" + unreleasedName + "]"
	i := strings.Index(text, head)
	end := i + len(head)
	// the new heading goes right under [Unreleased]: the entries that
	// followed it are now the version's
	return text[:end] + "\n\n## [" + version + "] - " + date + text[end:], nil
}

// notesFor is version's section body (without its heading), trimmed.
func notesFor(text, version string) (string, error) {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		m := sectionRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if start >= 0 {
			return strings.TrimSpace(strings.Join(lines[start:i], "\n")), nil
		}
		if m[1] == version {
			start = i + 1
		}
	}
	if start < 0 {
		return "", fmt.Errorf("%s has no section for %s", file, version)
	}
	return strings.TrimSpace(strings.Join(lines[start:], "\n")), nil
}

func main() {
	if len(os.Args) < minArgs {
		fmt.Fprintln(os.Stderr, "usage: changelog next|release|notes|check [flags]")
		os.Exit(exitUsage)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	from := fs.String("from", "", "next: the current version (the latest tag)")
	bump := fs.String("bump", "", "next: raise the bump to minor or major")
	version := fs.String("version", "", "release, notes: the version")
	date := fs.String("date", time.Now().UTC().Format(time.DateOnly), "release: the release date")
	path := fs.String("file", file, "the changelog")
	withTags := fs.Bool("tags", false, "check: also compare the sections with the git tags")
	_ = fs.Parse(os.Args[2:])
	if err := run(os.Args[1], *path, *from, *bump, *version, *date, *withTags); err != nil {
		fmt.Fprintln(os.Stderr, "changelog:", err)
		os.Exit(1)
	}
}

func run(cmd, path, from, bump, version, date string, withTags bool) error {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the changelog the caller names
	if err != nil {
		return err
	}
	text := string(b)
	switch cmd {
	case "next":
		return runNext(text, from, bump)
	case "release":
		return runRelease(text, path, version, date)
	case "check":
		return runCheck(text, withTags)
	case "notes":
		n, err := notesFor(text, version)
		if err != nil {
			return err
		}
		fmt.Println(n)
		return nil
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func runNext(text, from, bump string) error {
	cl, err := parse(text)
	if err != nil {
		return err
	}
	v, err := next(from, cl.unreleased(), bump)
	if err != nil {
		return err
	}
	fmt.Println(v)
	return nil
}

// runRelease writes the released changelog, once it passes the check.
func runRelease(text, path, version, date string) error {
	if _, ok := parseSemver(version); !ok {
		return fmt.Errorf("-version %q is not like v1.2.3", version)
	}
	out, err := release(text, version, date)
	if err != nil {
		return err
	}
	if err := check(out, nil); err != nil {
		return fmt.Errorf("the released changelog would not pass the check:\n%w", err)
	}
	return os.WriteFile(path, []byte(out), fileMode) //nolint:gosec // G703: the changelog the operator names (-file)
}

func runCheck(text string, withTags bool) error {
	var tags []string
	if withTags {
		var err error
		if tags, err = gitTags(); err != nil {
			return err
		}
	}
	return check(text, tags)
}

// gitTags lists the repository's v* tags.
func gitTags() ([]string, error) {
	out, err := exec.Command("git", "tag", "-l", "v*").Output()
	if err != nil {
		return nil, fmt.Errorf("git tag: %w", err)
	}
	return strings.Fields(string(out)), nil
}
