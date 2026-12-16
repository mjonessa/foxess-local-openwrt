package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The gate parses the review with jq; without it every case would take
// the warn-and-continue path for the wrong reason.
func requireJQ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
}

// gateFixture is a fake greptile on PATH: it records its arguments and
// prints body as the CLI's --json would, exiting stubExit.
type gateFixture struct {
	dir  string
	args []string
}

func newGateFixture(t *testing.T, body string, stubExit int) *gateFixture {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$STUB_ARGS\"\n" +
		"cat \"$STUB_BODY\"\n" +
		"exit " + strconv.Itoa(stubExit) + "\n"
	write(t, filepath.Join(bin, "greptile"), stub)
	if err := os.Chmod(filepath.Join(bin, "greptile"), 0o755); err != nil { //nolint:gosec // G302: the stub greptile must be executable
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "body.json"), body)
	return &gateFixture{dir: dir}
}

// run executes greptile-review.sh from dir (or the package directory
// when dir is empty) with the fixture's greptile first on PATH, and
// keeps the arguments the stub received.
func (g *gateFixture) run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	script, err := filepath.Abs("greptile-review.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...) //nolint:gosec // G204: the test's own script
	cmd.Env = append(os.Environ(),
		"PATH="+filepath.Join(g.dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGS="+filepath.Join(g.dir, "args"),
		"STUB_BODY="+filepath.Join(g.dir, "body.json"),
	)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	g.args = nil
	if raw, rerr := os.ReadFile(filepath.Join(g.dir, "args")); rerr == nil {
		g.args = strings.Fields(string(raw))
	}
	return string(out), err
}

const cleanReview = `{"id":"rev-clean","status":"COMPLETED","failureReason":null,"skipReason":null,"result":{"body":"","confidenceScore":4,"findings":[]}}`

func TestGreptileGateClean(t *testing.T) {
	requireJQ(t)
	fx := newGateFixture(t, cleanReview, 0)
	out, err := fx.run(t, "", "v1.2.3")
	if err != nil {
		t.Errorf("a clean review must not block the release: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no findings") {
		t.Errorf("output lacks the clean line:\n%s", out)
	}
	got := strings.Join(fx.args, " ")
	if !strings.Contains(got, "-b v1.2.3") || !strings.Contains(got, "--agent --json --no-color") {
		t.Errorf("stub did not receive the expected invocation: %v", fx.args)
	}
}

func TestGreptileGateBlocksOnFindings(t *testing.T) {
	requireJQ(t)
	body := `{"id":"rev-two","status":"COMPLETED","result":{"confidenceScore":3,"findings":[` +
		`{"severity":"P1","filePath":"internal/siteclock/lead.go","lineStart":88,"lineEnd":89,"title":"Clock misses daylight saving"},` +
		`{"severity":"P2","filePath":"internal/web/app.js","lineStart":12,"lineEnd":12,"title":"Minor thing"}]}}`
	fx := newGateFixture(t, body, 0)
	out, err := fx.run(t, "", "v0.7.4")
	if err == nil {
		t.Errorf("findings must block the release (exit 1):\n%s", out)
	}
	for _, want := range []string{"found 2", "internal/siteclock/lead.go:88", "Clock misses daylight saving", "confidence: 3/5", "review get rev-two"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestGreptileGateWarnsOnCliFailure(t *testing.T) {
	requireJQ(t)
	fx := newGateFixture(t, "", 2)
	out, err := fx.run(t, "", "v0.7.4")
	if err != nil {
		t.Errorf("an operational failure must not block the release: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warning") || !strings.Contains(out, "failed") {
		t.Errorf("expected a warning about the failed review:\n%s", out)
	}
}

func TestGreptileGateWarnsOnFailedStatus(t *testing.T) {
	requireJQ(t)
	body := `{"status":"FAILED","failureReason":"rate limited"}`
	fx := newGateFixture(t, body, 0)
	out, err := fx.run(t, "", "v0.7.4")
	if err != nil {
		t.Errorf("a failed review must not block the release: %v\n%s", err, out)
	}
	if !strings.Contains(out, "rate limited") {
		t.Errorf("the warning should carry the failure reason:\n%s", out)
	}
}

func TestGreptileGateWarnsOnUnparseableOutput(t *testing.T) {
	requireJQ(t)
	fx := newGateFixture(t, "not json at all", 0)
	out, err := fx.run(t, "", "v0.7.4")
	if err != nil {
		t.Errorf("unparseable output must not block the release: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warning") {
		t.Errorf("expected a warning:\n%s", out)
	}
}

// gitRepo is a throwaway repo with one commit, optionally tagged.
func gitRepo(t *testing.T, tags ...string) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: the test's own arguments
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", ".")
	write(t, filepath.Join(dir, "f"), "x\n")
	git("add", "f")
	git("commit", "-qm", "init")
	for _, tag := range tags {
		git("tag", tag)
	}
	return dir
}

func TestGreptileGateDefaultsToNewestFinalTag(t *testing.T) {
	requireJQ(t)
	repo := gitRepo(t, "v0.1.0", "v0.7.3", "v0.7.4-rc.1") // an rc is not a final
	fx := newGateFixture(t, cleanReview, 0)
	out, err := fx.run(t, repo)
	if err != nil {
		t.Fatalf("a clean review must not block the release: %v\n%s", err, out)
	}
	if got := strings.Join(fx.args, " "); !strings.Contains(got, "-b v0.7.3") {
		t.Errorf("the default base should be the newest final tag, not an rc: %v", fx.args)
	}
}

func TestGreptileGateSkipsWithoutATag(t *testing.T) {
	requireJQ(t)
	repo := gitRepo(t)
	fx := newGateFixture(t, cleanReview, 0)
	out, err := fx.run(t, repo)
	if err != nil {
		t.Errorf("no tag should skip cleanly: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no previous final tag") {
		t.Errorf("expected the skip notice:\n%s", out)
	}
}
