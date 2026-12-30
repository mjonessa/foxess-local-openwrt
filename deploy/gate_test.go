package deploy

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gateNS runs a script in a throwaway user+network namespace (an
// unprivileged user has CAP_NET_ADMIN there): the real nft and ip load
// the real gate files without touching this machine. It skips where the
// kernel or the tools do not allow it.
func gateNS(t *testing.T, env []string, script string) string {
	t.Helper()
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not installed")
	}
	if err := exec.Command("unshare", "-rn", "true").Run(); err != nil {
		t.Skipf("no unprivileged network namespaces here: %v", err)
	}
	//nolint:gosec // G204: the script is a test constant, run in a throwaway namespace
	cmd := exec.Command("unshare", "-rn", "bash", "-euo", "pipefail", "-c", "ip link set lo up\n"+script)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("namespace script failed: %v\n%s", err, out)
	}
	return string(out)
}

func gateEnv(t *testing.T, mac string) []string {
	t.Helper()
	dir := t.TempDir()
	envFile := filepath.Join(dir, "gate.env")
	body := "INVERTER_IP=192.0.2.10\n"
	if mac != "" {
		body += "INVERTER_MAC=" + mac + "\n"
	}
	if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	nft, err := filepath.Abs("gate.nft")
	if err != nil {
		t.Fatal(err)
	}
	return []string{
		"GATE_ENV=" + envFile, "GATE_NFT=" + nft, "STATE_DIR=" + filepath.Join(dir, "state"),
		"GATEWAY_IP=192.0.2.1", "INVERTER_IP=", "INVERTER_MAC=",
	}
}

// TestGateLifecycle (audit S2, S3, S10): the boot-time drop blocks the
// inverter before the network is up; `up` loads the gate — MAC-scoped
// rules, an IPv6 forward drop, rate-limited logging, drops never
// limited — and removes the boot-time drop in the same transaction;
// `down` leaves nothing behind.
func TestGateLifecycle(t *testing.T) {
	out := gateNS(t, gateEnv(t, "02:00:00:00:00:01"), `
echo "== early"; bash apply-gate.sh early; nft list ruleset
echo "== up"; bash apply-gate.sh up; nft list ruleset
echo "== down"; bash apply-gate.sh down; nft list ruleset; echo "== end"
`)
	early := section(out, "== early", "== up")
	up := section(out, "== up", "== down")
	down := section(out, "== down", "== end")

	for _, want := range []string{"table ip foxess_gate_boot", "ip saddr 192.0.2.10 counter", "ether saddr 02:00:00:00:00:01 counter", "table ip6 foxess_gate6"} {
		if !strings.Contains(early, want) {
			t.Errorf("early: missing %q\n%s", want, early)
		}
	}
	if strings.Contains(up, "foxess_gate_boot") {
		t.Errorf("up: the boot-time drop survived the gate\n%s", up)
	}
	for _, want := range []string{
		"table ip foxess_gate", "table ip6 foxess_gate6",
		"ether saddr 02:00:00:00:00:01 tcp dport 14431 tproxy",
		`limit rate 10/minute burst 5 packets log prefix "foxess-gate: drop-fwd "`,
		"ip saddr 192.0.2.10 counter packets 0 bytes 0 drop",
	} {
		if !strings.Contains(up, want) {
			t.Errorf("up: missing %q\n%s", want, up)
		}
	}
	for line := range strings.SplitSeq(up, "\n") {
		if strings.Contains(line, "limit rate") && strings.HasSuffix(strings.TrimSpace(line), " drop") {
			t.Errorf("up: a drop is rate-limited (excess traffic would pass): %s", line)
		}
	}
	if strings.Contains(down, "table") {
		t.Errorf("down: tables left\n%s", down)
	}
}

// TestGateWithoutMAC: with no INVERTER_MAC the MAC rules are omitted and
// the gate is the IP-scoped one.
func TestGateWithoutMAC(t *testing.T) {
	out := gateNS(t, gateEnv(t, ""), "bash apply-gate.sh up; nft list ruleset")
	if strings.Contains(out, "ether saddr") || strings.Contains(out, "@INVERTER_MAC@") {
		t.Errorf("MAC rules without a MAC:\n%s", out)
	}
	if !strings.Contains(out, "ip saddr 192.0.2.10 tcp dport 14431 tproxy") {
		t.Errorf("IP-scoped gate missing:\n%s", out)
	}
}

// TestGateConcurrentUp: the installer's `enable --now` starts the gate
// and the rule-loss check together, and the check re-applies a gate it
// finds missing: two `up`s at once. Both must succeed (the loser's
// `ip rule add` failed with "File exists", leaving foxess-gate.service
// failed — seen on an OpenStick, 2026-11-19), and the result is one
// gate, not two copies of its rules.
func TestGateConcurrentUp(t *testing.T) {
	out := gateNS(t, gateEnv(t, ""), `
fail=0
for i in 1 2 3 4 5 6 7 8; do bash apply-gate.sh up 2>&1 & done
for i in 1 2 3 4 5 6 7 8; do wait -n || fail=1; done
echo "== failed=$fail"
nft list ruleset; ip rule show
`)
	if !strings.Contains(out, "== failed=0") {
		t.Fatalf("a concurrent up failed:\n%s", out)
	}
	if n := strings.Count(out, "ip saddr 192.0.2.10 tcp dport 14431 tproxy"); n != 1 {
		t.Errorf("tproxy rule %d times, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "fwmark 0x1 lookup 100"); n != 1 {
		t.Errorf("fwmark rule %d times, want 1:\n%s", n, out)
	}
}

func section(s, from, to string) string {
	i := strings.Index(s, from)
	j := strings.Index(s, to)
	if i < 0 || j < i {
		return ""
	}
	return s[i:j]
}

// TestGateSeesItsRuleInALongRuleTable (flakehunt, 2026-12-06): the
// presence checks piped `ip rule show` into `grep -q` under pipefail.
// grep exits at the first match; when ip still has output to write it
// dies of SIGPIPE, the pipeline fails, and the rule reads as missing —
// so `up` re-added it ("File exists") and the check reported a false
// rule-loss. It depended on timing, and failed now and then under load.
// Thousands of rules after the gate's make the SIGPIPE certain.
func TestGateSeesItsRuleInALongRuleTable(t *testing.T) {
	env := append(gateEnv(t, ""), "CONNTRACK=/nonexistent/conntrack", "APPLY=false")
	out := gateNS(t, env, `
bash apply-gate.sh up >/dev/null
for p in $(seq 4000 7999); do echo "rule add priority $p table 200"; done | ip -batch -
for p in $(seq 4000 7999); do echo "route add local 10.$((p / 256)).$((p % 256)).0/24 dev lo table 100"; done | ip -batch -
if bash apply-gate.sh up; then echo "== up ok"; else echo "== up failed"; fi
if bash check-gate.sh; then echo "== check ok"; else echo "== check failed"; fi
`)
	if !strings.Contains(out, "== up ok") {
		t.Errorf("a second up with a long rule table failed:\n%s", out)
	}
	if !strings.Contains(out, "== check ok") || strings.Contains(out, "RULE-LOSS") {
		t.Errorf("the check called a present gate missing:\n%s", out)
	}
}

// TestNoPipeIntoQuietGrep: no deploy script pipes into `grep -q`. Under
// pipefail the early exit SIGPIPEs the writer and a match reads as no
// match (TestGateSeesItsRuleInALongRuleTable); capture the output and
// match it with a here-string instead.
func TestNoPipeIntoQuietGrep(t *testing.T) {
	scripts, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	piped := regexp.MustCompile(`\|\s*grep\s+(-[a-zA-Z]*q|--quiet)`)
	for _, s := range scripts {
		b, err := os.ReadFile(s) //nolint:gosec // G304: this package's scripts
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if code, _, _ := strings.Cut(line, "#"); piped.MatchString(code) {
				t.Errorf("%s:%d pipes into a quiet grep: %s", s, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// TestGateCheckWithoutConntrack: conntrack is optional — without it the
// check still verifies the rules and passes on a healthy gate, skipping
// only the flow scan (it reported RULE-LOSS and failed every 5 minutes).
func TestGateCheckWithoutConntrack(t *testing.T) {
	env := append(gateEnv(t, ""), "CONNTRACK=/nonexistent/conntrack", "APPLY=false")
	out := gateNS(t, env, `
bash apply-gate.sh up >/dev/null
if bash check-gate.sh; then echo "== check ok"; else echo "== check failed $?"; fi
`)
	if !strings.Contains(out, "== check ok") || strings.Contains(out, "RULE-LOSS") {
		t.Fatalf("a healthy gate without conntrack failed the check:\n%s", out)
	}
}

// TestGateCheckConntrackTuples: a conntrack line carries the original
// AND the reply tuple; only the original names the inverter's
// destination. The live 14431 flow (rendering captured on the gateway host,
// 2026-11-17) passes; a flow to another port alerts. Either way the
// check leaves its result in the status file the app reads (F2).
func TestGateCheckConntrackTuples(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "conntrack")
	write(t, fake, `#!/bin/sh
cat "$FLOWS"
`)
	if err := os.Chmod(fake, 0o755); err != nil { //nolint:gosec // G302: a test script must be executable
		t.Fatal(err)
	}
	live := "tcp      6 431995 ESTABLISHED src=192.0.2.10 dst=8.209.116.72 sport=61836 dport=14431 src=8.209.116.72 dst=192.0.2.10 sport=14431 dport=61836 [ASSURED] mark=0 use=1\n"
	// DHCP to the gateway (a router that is also the DHCP server) is
	// accepted by gate.nft, so the check must not call it rule loss
	dhcp := "udp      17 29 src=192.0.2.10 dst=192.0.2.1 sport=68 dport=67 src=192.0.2.1 dst=192.0.2.10 sport=67 dport=68 mark=0 use=1\n"
	dhcpBcast := "udp      17 29 src=192.0.2.10 dst=255.255.255.255 sport=68 dport=67 [UNREPLIED] src=255.255.255.255 dst=192.0.2.10 sport=67 dport=68 mark=0 use=1\n"
	dhcpOther := "udp      17 29 src=192.0.2.10 dst=203.0.113.9 sport=68 dport=67 src=203.0.113.9 dst=192.0.2.10 sport=67 dport=68 mark=0 use=1\n"
	other := "tcp      6 431995 ESTABLISHED src=192.0.2.10 dst=203.0.113.9 sport=40000 dport=443 src=203.0.113.9 dst=192.0.2.10 sport=443 dport=40000 [ASSURED] mark=0 use=1\n"
	ntp := "udp      17 25 src=192.0.2.10 dst=203.0.113.9 sport=40000 dport=123 src=203.0.113.9 dst=192.0.2.10 sport=123 dport=40000 mark=0 use=1\n"
	dns := "udp      17 25 src=192.0.2.10 dst=192.0.2.1 sport=40000 dport=53 src=192.0.2.1 dst=192.0.2.10 sport=53 dport=40000 mark=0 use=1\n"
	for name, tc := range map[string]struct {
		flows string
		ok    bool
		allow string // a gate.env opt-in
	}{
		"live 14431 flow": {live, true, ""}, "port 443": {live + other, false, ""},
		"ntp": {ntp, false, ""}, "ntp allowed": {ntp, true, "ALLOW_NTP=1"},
		"dns": {dns, false, ""}, "dns allowed": {dns, true, "ALLOW_DNS=1"},
		"dhcp to this machine": {live + dhcp, true, ""}, "dhcp broadcast": {live + dhcpBcast, true, ""},
		"dhcp elsewhere": {live + dhcpOther, false, ""},
	} {
		flows := filepath.Join(dir, strings.ReplaceAll(name, " ", "_"))
		write(t, flows, tc.flows)
		status := filepath.Join(dir, "status-"+strings.ReplaceAll(name, " ", "_"))
		env := append(gateEnv(t, ""), "CONNTRACK="+fake, "FLOWS="+flows, "APPLY=true", "STATUS_DIR="+status, tc.allow)
		out := gateNS(t, env, `
bash apply-gate.sh up >/dev/null
if bash check-gate.sh; then echo "== check ok"; else echo "== check failed"; fi
`)
		if got := strings.Contains(out, "== check ok"); got != tc.ok {
			t.Errorf("%s: check ok = %v, want %v\n%s", name, got, tc.ok, out)
		}
		b, err := os.ReadFile(filepath.Join(status, "status")) //nolint:gosec // G304: the test's own temp dir
		if err != nil {
			t.Fatalf("%s: no status file: %v", name, err)
		}
		want := "result=ok\n"
		if !tc.ok {
			want = "result=rule-loss\n"
		}
		if s := string(b); !strings.Contains(s, want) || !strings.Contains(s, "ts=") || (!tc.ok && !strings.Contains(s, "detail=off-allowlist inverter flow")) {
			t.Errorf("%s: status file:\n%s", name, s)
		}
	}
}

// TestGateConfigured (D-038): `configured` is the gate units'
// ExecCondition. With no inverter address (installer --no-inverter) it
// exits 1 and says why, so systemd leaves the units inactive instead of
// failed (foxess-local.service Wants the gate); with one it exits 0.
func TestGateConfigured(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "gate.env")
	for body, want := range map[string]int{"INVERTER_IP=\nTPROXY_PORT=14431\n": 1, testInverterEnv: 0} {
		if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "apply-gate.sh", "configured")
		cmd.Env = append(os.Environ(), "GATE_ENV="+envFile, "INVERTER_IP=")
		out, err := cmd.CombinedOutput()
		code := 0
		ee := &exec.ExitError{}
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != want || (want != 0 && !strings.Contains(string(out), "no inverter address yet")) {
			t.Errorf("%q: exit %d %q, want %d", body, code, out, want)
		}
	}
	for _, unit := range []string{"foxess-gate.service", "foxess-gate-early.service"} {
		b, err := os.ReadFile(unit) //nolint:gosec // G304: this package's unit files
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "\nExecCondition=/usr/local/lib/foxess-local/apply-gate.sh configured\n") {
			t.Errorf("%s has no ExecCondition on the inverter address", unit)
		}
	}
}

// TestGateCheckOrdered (test stick, 2026-11-24): the installer starts
// the gate and the check timer together, and on a machine up for more
// than 5 minutes the timer fires at once. The check then ran before the
// gate had loaded, reported rule loss (an alert, and the app's
// notification) and re-applied it. It must wait for the gate, and like
// the gate it does nothing without an inverter address.
func TestGateCheckOrdered(t *testing.T) {
	b, err := os.ReadFile("foxess-gate-check.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nAfter=foxess-gate.service\n", "\nExecCondition=/usr/local/lib/foxess-local/apply-gate.sh configured\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("foxess-gate-check.service lacks %q:\n%s", strings.TrimSpace(want), b)
		}
	}
}

// gateEnvNoRoute is gateEnv without the GATEWAY_IP override: the
// namespace has only lo, so there is no route to the inverter — a
// gateway host early in boot, before its DHCP lease (DEF-012).
func gateEnvNoRoute(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, kv := range gateEnv(t, "") {
		if !strings.HasPrefix(kv, "GATEWAY_IP=") {
			env = append(env, kv)
		}
	}
	return append(env, "GATEWAY_IP=")
}

// TestGateUpWithoutRoute (DEF-012, OpenStick 2026-12-21): the boot
// re-apply ran at network-online, 45 s before the DHCP lease, found no
// route to the inverter and exited 1 without a word; the gate came
// back only with the 5-minute check. `up` needs no route: it tproxies
// to the port, and the kernel takes the incoming interface's address.
func TestGateUpWithoutRoute(t *testing.T) {
	out := gateNS(t, gateEnvNoRoute(t), `
bash apply-gate.sh early >/dev/null
if bash apply-gate.sh up 2>&1; then echo "== up ok"; else echo "== up failed $?"; fi
nft list ruleset; ip rule show
`)
	if !strings.Contains(out, "== up ok") {
		t.Fatalf("up failed without a route to the inverter:\n%s", out)
	}
	if !strings.Contains(out, "ip saddr 192.0.2.10 tcp dport 14431 tproxy to :14431") {
		t.Errorf("tproxy not to the port alone:\n%s", out)
	}
	if strings.Contains(out, "foxess_gate_boot") {
		t.Errorf("the boot-time drop survived the gate:\n%s", out)
	}
}

// TestGateUpKeepsExplicitAddress: GATEWAY_IP, when set, still names
// the tproxy target (a listener bound to one address).
func TestGateUpKeepsExplicitAddress(t *testing.T) {
	out := gateNS(t, gateEnv(t, ""), "bash apply-gate.sh up; nft list ruleset")
	if !strings.Contains(out, "tproxy to 192.0.2.1:14431") {
		t.Errorf("explicit GATEWAY_IP not used:\n%s", out)
	}
}

// TestGateFailureSaysWhy (DEF-012): a failing `up` or `early` names
// the failing line and command on stderr (the unit's journal), never a
// bare exit 1.
func TestGateFailureSaysWhy(t *testing.T) {
	env := gateEnv(t, "")
	bad := filepath.Join(t.TempDir(), "gate.nft")
	write(t, bad, "table ip foxess_gate { this is not nft }\n")
	env = append(env, "GATE_NFT="+bad)
	out := gateNS(t, env, `
if bash apply-gate.sh up 2>&1; then echo "== up ok"; else echo "== up failed $?"; fi
`)
	if strings.Contains(out, "== up ok") {
		t.Fatalf("up succeeded with a broken gate.nft:\n%s", out)
	}
	if !regexp.MustCompile(`apply-gate: up failed \(exit \d+\) at line \d+: nft -f`).MatchString(out) {
		t.Errorf("the failure does not say where:\n%s", out)
	}
}

// TestGateUnitNeedsNoNetwork (DEF-012): network-online came 45 s
// before the address on the OpenStick; the gate needs neither, and
// starts after the boot-time drop (and a distribution ruleset).
func TestGateUnitNeedsNoNetwork(t *testing.T) {
	b, err := os.ReadFile("foxess-gate.service")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "network-online.target\n") {
		t.Errorf("foxess-gate.service still waits for network-online:\n%s", s)
	}
	if !strings.Contains(s, "\nAfter=foxess-gate-early.service nftables.service\n") {
		t.Errorf("foxess-gate.service is not ordered after the boot-time drop:\n%s", s)
	}
}

// TestGateTproxyDelivers (DEF-012): with no target address the gate
// still hands the inverter's cloud flow to a transparent 0.0.0.0
// listener, original destination intact. Two namespaces joined by a
// veth: the "inverter" dials a cloud address through the gateway; this
// test binary plays both ends (TestGateE2EHelper).
func TestGateTproxyDelivers(t *testing.T) {
	out := gateE2E(t, "", "")
	if !strings.Contains(out, "E2E accepted 192.0.2.10 -> 203.0.113.7:14431") {
		t.Errorf("the tproxied flow did not reach the listener:\n%s", out)
	}
}

// gateE2E applies the gate between an inverter namespace and a listener
// in this one, then dials the cloud address from the inverter. setup
// adds to the network first; before runs once the listener is up, ahead
// of the inverter's dial.
func gateE2E(t *testing.T, setup, before string) string {
	t.Helper()
	if err := exec.Command("unshare", "-rnm", "true").Run(); err != nil {
		t.Skipf("no unprivileged mount+network namespaces here: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := self + " -test.run=^TestGateE2EHelper$"
	return gateNS(t, append(gateEnvNoRoute(t), "GATE_E2E_HELPER="+helper), `
exec unshare -m bash -euo pipefail -c '
mount -t tmpfs none /run && mkdir -p /run/netns
ip netns add inv
ip link add gw0 type veth peer name inv0
ip link set inv0 netns inv
ip addr add 192.0.2.1/24 dev gw0; ip link set gw0 up
ip -n inv addr add 192.0.2.10/24 dev inv0; ip -n inv link set inv0 up
ip -n inv route add default via 192.0.2.1
`+setup+`
bash apply-gate.sh up
mkfifo /run/ready
exec 3<>/run/ready  # read-write: never blocks, so the read below stays bounded
GATE_E2E_ROLE=listen GATE_E2E_READY=/run/ready $GATE_E2E_HELPER & l=$!
read -r -t 10 _ <&3
`+before+`
GATE_E2E_ROLE=dial ip netns exec inv $GATE_E2E_HELPER
wait $l
'`)
}

// TestGateE2EHelper is TestGateTproxyDelivers's two ends; it does
// nothing unless GATE_E2E_ROLE is set.
func TestGateE2EHelper(t *testing.T) {
	switch os.Getenv("GATE_E2E_ROLE") {
	case "listen":
		lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
			var serr error
			if err := c.Control(func(fd uintptr) {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_IP, syscall.IP_TRANSPARENT, 1)
			}); err != nil {
				return err
			}
			return serr
		}}
		l, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0:14431")
		if err != nil {
			t.Fatal(err)
		}
		// bound: the dialer may start (no sleep guessing at readiness)
		//nolint:gosec // G703: the path is the test's own FIFO, set by TestGateTproxyDelivers
		if err := os.WriteFile(os.Getenv("GATE_E2E_READY"), []byte("listening\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tl, ok := l.(*net.TCPListener); ok {
			_ = tl.SetDeadline(time.Now().Add(10 * time.Second))
		}
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		fmt.Printf("E2E accepted %s -> %s\n", host, c.LocalAddr())
	case "dial":
		gateE2EDial(t)
	}
}

// gateE2EDial connects to GATE_E2E_DIAL, by default a cloud address.
func gateE2EDial(t *testing.T) {
	t.Helper()
	addr := os.Getenv("GATE_E2E_DIAL")
	if addr == "" {
		addr = "203.0.113.7:14431"
	}
	//nolint:gosec // G704: the address is the test's own, inside its network namespace
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}

// TestGateCheckTellsBlockedFromUnfiltered (DEF-012): the check found
// `foxess_gate` missing after each power cut and reported rule loss —
// "the inverter was unfiltered" — while the boot-time drop still blocked
// it. Boot drop only is its own result, not-applied; no table at all
// stays rule-loss. `show` says the same (exit 3 for boot drop only).
// The status file records whether the check's own apply worked
// (reapply=ok|failed): a failed repair is never reported as a recovery
// (Greptile, v0.10.0..9dc5486).
func TestGateCheckTellsBlockedFromUnfiltered(t *testing.T) {
	const (
		bootDrop   = "bash apply-gate.sh early >/dev/null"
		noTables   = ":"
		applyOK    = "/bin/true"
		applyFail  = "/bin/false"
		ruleLoss   = "result=rule-loss\n"
		notApplied = "result=not-applied\n"
	)
	for name, tc := range map[string]struct {
		setup, apply, result, detail, reapply string
		show                                  string
	}{
		"boot drop only":              {bootDrop, applyOK, notApplied, "boot-time drop", "reapply=ok\n", "== show 3"},
		"boot drop only, apply fails": {bootDrop, applyFail, notApplied, "boot-time drop", "reapply=failed\n", "== show 3"},
		"no tables":                   {noTables, applyOK, ruleLoss, "table ip foxess_gate missing", "reapply=ok\n", "== show 1"},
		"no tables, apply fails":      {noTables, applyFail, ruleLoss, "table ip foxess_gate missing", "reapply=failed\n", "== show 1"},
	} {
		status := filepath.Join(t.TempDir(), "status")
		env := append(gateEnv(t, ""), "CONNTRACK=/nonexistent/conntrack", "APPLY="+tc.apply, "STATUS_DIR="+status)
		out := gateNS(t, env, tc.setup+`
if bash check-gate.sh; then echo "== check ok"; else echo "== check failed"; fi
if bash apply-gate.sh show; then echo "== show 0"; else echo "== show $?"; fi
`)
		if !strings.Contains(out, "== check failed") || !strings.Contains(out, tc.show) {
			t.Errorf("%s: check/show:\n%s", name, out)
		}
		if strings.HasPrefix(name, "boot drop only") && !strings.Contains(out, "boot-time drop only") {
			t.Errorf("%s: show does not say so:\n%s", name, out)
		}
		b, err := os.ReadFile(filepath.Join(status, "status")) //nolint:gosec // G304: the test's own temp dir
		if err != nil {
			t.Fatalf("%s: no status file: %v", name, err)
		}
		if s := string(b); !strings.Contains(s, tc.result) || !strings.Contains(s, tc.detail) || !strings.Contains(s, tc.reapply) {
			t.Errorf("%s: status file:\n%s", name, s)
		}
	}
}
