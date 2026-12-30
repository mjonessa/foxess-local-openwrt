// Package docscheck validates the knowledge tree: decision, constraint
// and deficiency IDs are defined once, citations resolve, and Traces
// lines name real paths and tests.
package docscheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const generatedInstaller = "installer.sh"

var (
	defRe     = regexp.MustCompile(`^#{2,3} ((?:[DC]-|DEF-)\d+)`)
	citeRe    = regexp.MustCompile(`\b((?:[DC]-|DEF-)\d+)\b`)
	testRe    = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	bareRe    = regexp.MustCompile(`^Test\w+$`)
	knownDirs = map[string]bool{
		"internal": true, "cmd": true, "deploy": true, "docs": true,
		"examples": true, "tools": true, "api": true, "testdata": true,
	}
)

// Check validates the knowledge tree rooted at root: decision/constraint
// and deficiency IDs are defined once, every citation of such an ID in
// docs or code resolves to a definition, and every repo path or test
// named on a Traces line exists. It returns one human-readable problem
// per defect, sorted; an empty result is a pass.
func Check(root string) []string {
	defs := collectDefinitions(root)
	var problems []string
	for id, where := range defs {
		if len(where) > 1 {
			sort.Strings(where)
			problems = append(problems, "duplicate definition of "+id+": "+strings.Join(where, ", "))
		}
	}
	problems = append(problems, collectCitationProblems(root, defs)...)
	problems = append(problems, collectTraceProblems(root)...)
	sort.Strings(problems)
	return problems
}

func collectDefinitions(root string) map[string][]string {
	defs := map[string][]string{}
	walkKnowledge(root, func(path string, data []byte) {
		for i, line := range strings.Split(string(data), "\n") {
			if m := defRe.FindStringSubmatch(line); m != nil {
				defs[m[1]] = append(defs[m[1]], rel(root, path)+":"+strconv.Itoa(i+1))
			}
		}
	})
	return defs
}

func collectCitationProblems(root string, defs map[string][]string) []string {
	var problems []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipDir(root, path, d)
		}
		if relp := rel(root, path); strings.HasPrefix(relp, "internal/docscheck/") || !citable(relp) {
			return nil
		}
		data, rerr := os.ReadFile(path) //nolint:gosec // G304: walking a fixed repo root
		if rerr != nil {
			return rerr
		}
		problems = append(problems, citationProblems(root, path, data, defs)...)
		return nil
	})
	return problems
}

// skipDir leaves out what is not this checkout's own source: other
// worktrees (.worktrees), caches and git's files. .github is ours.
func skipDir(root, path string, d fs.DirEntry) error {
	if path != root && strings.HasPrefix(d.Name(), ".") && d.Name() != ".github" {
		return filepath.SkipDir
	}
	return nil
}

func citationProblems(root, path string, data []byte, defs map[string][]string) []string {
	var problems []string
	for i, line := range strings.Split(string(data), "\n") {
		for _, m := range citeRe.FindAllStringSubmatch(line, -1) {
			if _, ok := defs[m[1]]; !ok {
				problems = append(problems, rel(root, path)+":"+strconv.Itoa(i+1)+": citation of undefined ID "+m[1])
			}
		}
	}
	return problems
}

func citable(relp string) bool {
	for _, ext := range []string{".md", ".go", ".sh", ".yml", ".yaml", ".toml"} {
		if strings.HasSuffix(relp, ext) {
			return true
		}
	}
	return false
}

func collectTraceProblems(root string) []string {
	tests := collectTests(root)
	var problems []string
	walkKnowledge(root, func(path string, data []byte) {
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "**Traces**") {
				continue
			}
			for _, tok := range backticks(line) {
				problems = append(problems, checkTraceToken(root, rel(root, path), i+1, tok, tests)...)
			}
		}
	})
	return problems
}

func collectTests(root string) map[string][]string {
	tests := map[string][]string{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipDir(root, path, d)
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path) //nolint:gosec // G304: walking a fixed repo root
		if rerr != nil {
			return rerr
		}
		for _, m := range testRe.FindAllStringSubmatch(string(data), -1) {
			tests[m[1]] = append(tests[m[1]], path)
		}
		return nil
	})
	return tests
}

func walkKnowledge(root string, fn func(path string, data []byte)) {
	_ = filepath.WalkDir(filepath.Join(root, "docs", "knowledge"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		data, rerr := os.ReadFile(path) //nolint:gosec // G304: walking a fixed repo root
		if rerr == nil {
			fn(path, data)
		}
		return nil
	})
}

func checkTraceToken(root, file string, lineNo int, tok string, tests map[string][]string) []string {
	at := file + ":" + strconv.Itoa(lineNo)
	if pkg, name, ok := strings.Cut(tok, "::"); ok && strings.HasPrefix(name, "Test") {
		for _, f := range tests[name] {
			if pkg == "" || filepath.Base(filepath.Dir(f)) == filepath.Base(pkg) {
				return nil
			}
		}
		return []string{at + ": Traces test " + tok + " does not exist"}
	}
	if bareRe.MatchString(tok) {
		if len(tests[tok]) > 0 {
			return nil
		}
		return []string{at + ": Traces test " + tok + " does not exist"}
	}
	if !looksLikePath(tok) || tok == generatedInstaller { // generated by `make installer`
		return nil
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(tok, "/")))); err != nil {
		return []string{at + ": Traces path " + tok + " does not exist"}
	}
	return nil
}

func looksLikePath(tok string) bool {
	if strings.ContainsAny(tok, " *?()[]<>=|\"'") {
		return false
	}
	if !strings.Contains(tok, "/") {
		return tok == "go.mod" || tok == "config.example.toml"
	}
	first, _, _ := strings.Cut(tok, "/")
	return knownDirs[first]
}

func backticks(line string) []string {
	var out []string
	for seg := range strings.SplitSeq(line, "`") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func rel(root, path string) string {
	r, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(r)
}
