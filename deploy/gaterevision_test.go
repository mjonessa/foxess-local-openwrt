package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// gateFiles are the root-owned gate files the installer writes: a
// change to any of them reaches an installation only through a re-run
// of the installer (the self-upgrade replaces the binary alone).
var gateFiles = []string{
	"apply-gate.sh", "check-gate.sh", "inventory-gate.sh", "rollback.sh", "gate.nft",
	"foxess-gate.service", "foxess-gate-early.service",
	"foxess-gate-check.service", "foxess-gate-check.timer",
}

// The gate files as of gate-revision gateFilesRevision. Update both
// when TestGateRevisionPinned says so.
const (
	gateFilesRevision = 1
	gateFilesSHA      = "130a78c2fc4aafb7c8aec47079f9181d55b92feaace4b8f4e1b08c0cca844619"
)

// TestGateRevisionPinned: a change to the gate files is a decision. If
// installations must re-run the installer to get it (a behaviour
// change), bump deploy/gate-revision and say why in gateRevisionWhy
// (cmd/foxess-local): the app then tells them. If not (a comment, a
// test-only rename), keep the revision. Either way, update the pins
// above.
func TestGateRevisionPinned(t *testing.T) {
	h := sha256.New()
	for _, f := range gateFiles {
		b, err := os.ReadFile(f) //nolint:gosec // G304: this package's own files
		if err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(f + "\x00"))
		h.Write(b)
		h.Write([]byte{0})
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != gateFilesSHA || GateRevision() != gateFilesRevision {
		t.Fatalf("the gate files changed (sha %s) or deploy/gate-revision is %d, pinned %d.\n"+
			"Must installations re-run the installer for this change? Then bump deploy/gate-revision "+
			"and add the reason to gateRevisionWhy. Either way set gateFilesRevision = %d and gateFilesSHA = %q here.",
			got, GateRevision(), gateFilesRevision, GateRevision(), got)
	}
}

// generatedInstaller runs the generator.
func generatedInstaller(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("bash", "gen-installer.sh").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestInstallerStampsGateRevision: the installer leaves the revision of
// the gate files it wrote where the app can read it.
func TestInstallerStampsGateRevision(t *testing.T) {
	s := generatedInstaller(t)
	want := "write_file /usr/local/lib/foxess-local/gate-revision 0644 root <<'__FOXESS_deploy_gate-revision__'\n" +
		strings.TrimSpace(gateRevisionFile) + "\n__FOXESS_deploy_gate-revision__\n"
	if !strings.Contains(s, want) {
		t.Errorf("the installer does not stamp the gate revision:\nwant %q", want)
	}
}

// TestInstallerReappliesGate (2026-12-22, OpenStick): a re-run wrote the
// new gate files and the dongle's MAC to gate.env, but `enable --now`
// left the running gate as it was until the next reboot. The re-run
// re-applies it: reload (the atomic `up`) when running, start when not.
// Never a restart: its stop is `down`, an unfiltered moment.
func TestInstallerReappliesGate(t *testing.T) {
	s := generatedInstaller(t)
	if !strings.Contains(s, "systemctl reload-or-restart foxess-gate.service\n") {
		t.Error("the installer does not re-apply a running gate")
	}
	if strings.Contains(s, "enable --now foxess-gate.service") || strings.Contains(s, "systemctl restart foxess-gate") {
		t.Error("the installer starts the gate with enable --now (no re-apply) or restarts it (an unfiltered moment)")
	}
	b, err := os.ReadFile("foxess-gate.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nExecReload=/usr/local/lib/foxess-local/apply-gate.sh up\n") {
		t.Errorf("foxess-gate.service has no ExecReload running `up`:\n%s", b)
	}
}

// TestGateRevision: the embedded revision is a positive number.
func TestGateRevision(t *testing.T) {
	if GateRevision() < 1 {
		t.Fatalf("gate revision %d from %q", GateRevision(), gateRevisionFile)
	}
}
