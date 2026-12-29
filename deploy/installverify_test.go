package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	appBinary       = "foxess-local_linux_amd64"
	installerScript = "installer.sh"
)

// verifyRig is a download directory signed with a throwaway key, and the
// installer's own check of it.
type verifyRig struct {
	dir, key, script string
}

func newVerifyRig(t *testing.T) *verifyRig {
	t.Helper()
	if _, err := exec.LookPath("minisign"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("minisign is missing: CI must run this")
		}
		t.Skip("no minisign here")
	}
	r := &verifyRig{dir: t.TempDir()}
	keys := t.TempDir()
	r.key = filepath.Join(keys, "sec")
	pubFile := filepath.Join(keys, "pub")
	// Ed25519, like the release key: minisign 2 needs -E for it, older
	// versions make no other kind (and refuse -E)
	if exec.Command("minisign", "-G", "-E", "-W", "-p", pubFile, "-s", r.key).Run() != nil { //nolint:gosec // G204: test paths
		r.run(t, "minisign", "-G", "-W", "-p", pubFile, "-s", r.key)
	}
	pub, err := os.ReadFile(pubFile) //nolint:gosec // G304: a test temp file
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(string(pub)) // the key is the last one
	// the generated installer's functions, without its main part
	src := generatedInstaller(t)
	var fns []string
	for _, name := range []string{"pkg_manager", "pkg_for", "yes_to", "need_minisign", "verify_binary"} {
		_, rest, ok := strings.Cut(src, "\n"+name+"() {\n")
		body, _, ok2 := strings.Cut(rest, "\n}\n")
		if !ok || !ok2 {
			t.Fatalf("installer function %s not found", name)
		}
		fns = append(fns, name+"() {\n"+body+"\n}")
	}
	r.script = "set -euo pipefail\n" +
		"die() { echo \"DIE $*\"; exit 1; }\nsay() { echo \"SAY $*\"; }\n" +
		"FIX='' ARCH=amd64 STAGE='' RELEASE_KEY=" + words[len(words)-1] + "\n" +
		strings.Join(fns, "\n") + "\nBIN=\"$1\" ALLOW_UNSIGNED=\"$2\"\nverify_binary \"$3\"\n\"$BIN\"\n"
	r.write(t, appBinary, "#!/bin/sh\necho RAN\n")
	r.write(t, installerScript, r.script)
	r.sign(t)
	return r
}

func (r *verifyRig) run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil { //nolint:gosec // G204: test commands
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
}

func (r *verifyRig) write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(body), 0o755); err != nil { //nolint:gosec // G306: test scripts
		t.Fatal(err)
	}
}

// sign writes SHA256SUMS over the files as they are, and its signature.
func (r *verifyRig) sign(t *testing.T) {
	t.Helper()
	var sums strings.Builder
	for _, f := range []string{appBinary, installerScript} {
		b, err := os.ReadFile(filepath.Join(r.dir, f)) //nolint:gosec // G304: a test temp file
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), f)
	}
	r.write(t, "SHA256SUMS", sums.String())
	sumsFile := filepath.Join(r.dir, "SHA256SUMS")
	r.run(t, "minisign", "-S", "-s", r.key, "-m", sumsFile, "-x", sumsFile+".minisig")
}

// install runs the check and then the binary, as the installer does.
func (r *verifyRig) install(t *testing.T, allowUnsigned string) string {
	t.Helper()
	//nolint:gosec // G204: this repository's installer, on test files
	out, _ := exec.Command("bash", filepath.Join(r.dir, installerScript),
		filepath.Join(r.dir, appBinary), allowUnsigned, t.TempDir()).CombinedOutput()
	return string(out)
}

// TestInstallerVerifiesBeforeRunning: only a binary the signed checksums
// name ever runs. --allow-unsigned covers a missing signature, never a
// bad one or a wrong checksum.
func TestInstallerVerifiesBeforeRunning(t *testing.T) {
	remove := func(names ...string) func(*testing.T, *verifyRig) {
		return func(t *testing.T, r *verifyRig) {
			for _, n := range names {
				if err := os.Remove(filepath.Join(r.dir, n)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	tamper := func(t *testing.T, r *verifyRig) { r.write(t, appBinary, "#!/bin/sh\necho RAN evil\n") }
	for name, tc := range map[string]struct {
		change func(*testing.T, *verifyRig)
		allow  string
		says   string // "" : it runs
	}{
		"genuine":                    {func(*testing.T, *verifyRig) {}, "", ""},
		"tampered binary":            {tamper, "", "does not match SHA256SUMS"},
		"tampered, allowed unsigned": {tamper, "1", "does not match SHA256SUMS"},
		"forged checksums": {func(t *testing.T, r *verifyRig) {
			tamper(t, r)
			sig, err := os.ReadFile(filepath.Join(r.dir, "SHA256SUMS.minisig"))
			if err != nil {
				t.Fatal(err)
			}
			r.sign(t)
			r.write(t, "SHA256SUMS.minisig", string(sig))
		}, "1", "BAD SIGNATURE"},
		"another installer": {func(t *testing.T, r *verifyRig) { r.write(t, installerScript, r.script+"# changed\n") }, "", "installer.sh does not match"},
		"no signature":      {remove("SHA256SUMS.minisig"), "", "cannot check the binary"},
		"no checksums":      {remove("SHA256SUMS"), "", "cannot check the binary"},
		"own build":         {remove("SHA256SUMS", "SHA256SUMS.minisig"), "1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVerifyRig(t)
			tc.change(t, r)
			out := r.install(t, tc.allow)
			if ran := strings.Contains(out, "RAN"); ran != (tc.says == "") || !strings.Contains(out, tc.says) {
				t.Errorf("ran %v, want %q:\n%s", ran, tc.says, out)
			}
		})
	}
}

// TestInstallerNeverRunsTheAppAsRoot: the app's own user can replace the
// installed binary, so root must not execute it.
func TestInstallerNeverRunsTheAppAsRoot(t *testing.T) {
	provision, err := os.ReadFile(provisionScript)
	if err != nil {
		t.Fatal(err)
	}
	for file, src := range map[string]string{installerScript: generatedInstaller(t), provisionScript: string(provision)} {
		for i, line := range strings.Split(src, "\n") {
			code, _, _ := strings.Cut(line, "#")
			runs := strings.Contains(code, "bin/foxess-local version") || strings.Contains(code, `"$INSTALLED" version`) ||
				strings.Contains(code, `"$bin" version`) || strings.Contains(code, "bin/foxess-local tokens")
			if runs && !strings.Contains(code, "runuser -u foxess") {
				t.Errorf("%s:%d runs the app's binary as root: %s", file, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// TestInstallerClosesPublicReads: a new install's config asks for a
// token to read.
func TestInstallerClosesPublicReads(t *testing.T) {
	line := installerPart(t, `sed -i "s/\^# public_read_only.*config\.toml`)
	example, err := os.ReadFile("../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, example, 0o600); err != nil { //nolint:gosec // G703: a test temp file
		t.Fatal(err)
	}
	//nolint:gosec // G204: a fragment of this repository's installer
	if out, err := exec.Command("bash", "-c", strings.ReplaceAll(line, "/etc/foxess-local/config.toml", cfg)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := os.ReadFile(cfg) //nolint:gosec // G304: a test temp file
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), "\npublic_read_only = false\n") != 1 {
		t.Fatal("public_read_only = false is not in the seeded config")
	}
}
