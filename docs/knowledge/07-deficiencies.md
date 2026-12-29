---
project: foxesslocal
level: 7
last_verified: 2026-12-29
traces_up: [01-vision.md, 02-constraints.md, 03-architecture.md]
traces_down: []
---
# Deficiencies

Tree-level gaps that are not yet invariant-shaped. Graduation targets: C-NNN, new P-NNN, or OQ-*.

## Open

### DEF-002: Telemetry fidelity is not measurable
**Category**: mission-success
**Statement**: P-002 ("the local view is at least as complete as the cloud's") has no measurement — nothing defines when the field set is "at least as complete", so a codec regression that silently drops a field would not be caught by the tree.
**Why it matters**: P-002 — an unmeasurable priority decays silently; control decisions act on the reduced state without anyone noticing.
**Graduation path**: recon landed 2026-11-04 (profile filled): the channel is the TCP/14431 binary, not MQTT — the `foxess/inv/#` wording is obsolete. Define fidelity as "every field of the profile's telemetry classes (keepalive, 6-chunk snapshot series, RSSI heartbeat, Modbus read responses) appears in the local store"; promote to a C-NNN with a codec round-trip test against `docs/recon/captures/` plus the HA-oracle cross-check (see `06-tests.md`). 2026-11-05: the field set is now concrete (150 B telemetry table + snap61 TLV map + §5 command map; residual open items in profile §8) — graduation is unblocked once the plan-2 codec lands.
**Status**: open
**Blocked on**: nothing — the codec (plan 2) and the profile's field set are both landed (2026-11-14); the next step is defining fidelity against the profile field set and graduating to the C-NNN
**Note (2026-11-16)**: the field set must be defined per uplink form — the 150 B telemetry class is absent under the current cloud handshake (profile §4 note), so a fidelity gate over it would fail vacuously or forever; the live classes today are keepalive + the snapshot series (+ Modbus read responses once the app polls).
**Discovered**: 2026-11-02, init


### DEF-005: full-mode cloud Modbus echoes are indistinguishable from local-command echoes
**Category**: accepted-residual-risk
**Statement**: in `full` mode (and an active installer-gated maintenance window) the cloud's own Modbus write pushes (profile §5: the cloud's read-modify-write) reach the inverter, and the inverter's echoes of those pushes arrive c2s as ordinary `mbecho` frames — same session, same shape as the echoes of locally injected commands. `ackInFlight` (internal/framesvc/service.go) accepts any `KindMbecho`/`KindCfg91` while a local command is in flight, and the gateway's write-ack match is addr+cnt only for fn10 (the echo carries no value; internal/gateway/ack.go). A cloud push overlapping a local command's in-flight window can therefore consume the ACK meant for the command (false-ack: the API reports success on a register the cloud just rewrote) or mismatch the local write (false-fail). The maintenance window is a transparent pass-through (internal/forward/maintenance.go), not an isolation mechanism.
**Why it matters**: C-003 (the gateway is the sole, validated write path) — the ack bookkeeping is what makes "the command applied" true. The hazard is bounded: the overlap window is the in-flight duration (seconds), cloud pushes are rare in the corpus, and the single in-flight slot already prevents local-local collisions — the ambiguity is local-vs-cloud only. The read phase is exact (length-correlated ×80 blocks after the F4 coalescing fix); the exposure is the write phase: a same-address fn10 cloud write false-acks the local command, and a cloud Modbus push to any register in the window false-fails it (the mismatched echo fails the in-flight match).
**Graduation path**: the code-level mitigation (ignore c2s echoes that do not match the in-flight command's write plan) was deliberately not implemented at the 2026-11-14 pre-cutover audit: the gateway's strict matching (fn06 addr+value, fn10 addr+cnt) already rejects most collisions: a **same-address** cloud write inside the in-flight window is the false-ack direction, a cloud push to **any** register in that window is the false-fail direction — both bounded by the seconds-long window and the rarity of cloud pushes. Accepted residual risk of `full` mode; if the audit log ever shows a false-ack (an `injected` mbwrite row whose register is rewritten by a cloud-originated write within the window), implement plan matching in `ackInFlight`.
**Status**: open (accepted residual risk)
**Blocked on**: none — observation item
**Discovered**: 2026-11-14, pre-cutover codebase audit


### DEF-006: Rootless upgrades — socket-activation endgame (interim CAP_NET_ADMIN)
**Category**: missing-feature-area
**Statement**: the app runs as a *system* unit (`User=foxess`) with `AmbientCapabilities=CAP_NET_ADMIN` — required for the TPROXY listener (the kernel's TPROXY delivery only sees sockets bound with `IP_TRANSPARENT`; prox's `transparentListen` sets it unconditionally). Consequence: user systemd + linger is out (the user manager cannot grant ambient capabilities; a file-caps workaround is void — a binary replacement wipes the caps), and the unit's restart is root-gated. The 2026-11-14 installer rework removed the per-upgrade root *staging*: `make all` builds the stamped binary + the standalone idempotent `installer.sh` (two files are the entire install surface — the gateway never needs a repo checkout), and the binary lives in foxess-owned `/var/lib/foxess-local/bin/` — most upgrades are a drop-in copy (no root) + `systemctl restart`. Root remains for the one-shot installer (the gate is inherently root) and for the restart until the capability is gone.
**Why it matters**: the frequently-upgraded part (the app) should not need root in its upgrade path — an upgrade-path bug is a root-context failure. Not a P-001/C-007 gap: the inverter's isolation and the gate itself are unaffected.
**Graduation path**: D-015 (owner-ratified 2026-11-13) — systemd socket activation: a `ListenStream=14431; Transparent=true` unit creates the TPROXY socket (systemd, as root, at socket creation); the app inherits it and runs with **zero capabilities** (the TPROXY gate mechanism is unchanged). The blocker is prox's listener-injection seam: prox creates its own socket in `transparentListen` and must instead accept the inherited fd / an external `net.Listener` (owner request to the prox repo — reported, not fixed there, per the repo rule). After it lands: drop `AmbientCapabilities` from the unit and add the `.socket` unit to the installer's embedded set. Sequenced post-1b.
**Status**: open
**Blocked on**: prox listener-injection seam (owner request)
**Discovered**: 2026-11-14, owner question (upgrade/reinstall without root)

## Graduated

### DEF-001 [GRADUATED]: No gateway self-health or alerting
**Category**: missing-feature-area
**Statement** (reclassified 2026-11-13, owner): the owned failure mode is **no inverter data** at the frame service — "if no data has been received from the inverter in the last 15 s, something is wrong." That one symptom subsumes: gate rules failed to apply (no tproxy — the app receives no packets, the inverter is unfiltered to the real cloud), the inverter no longer routing via the gateway host at all (config drift — invisible to the gate's own detector), inverter-down, and a zombie session (established, silent). App/the gateway host fully down stays the coarse HA-staleness case (systemd `Restart=always` re-lands the app in seconds; in all of these the inverter's isolation from the cloud is the safe state — the plant runs locally). The owner-facing signal is the app's own freshness: `State.online` is server-computed data freshness (data within 15 s), not session state (contract change 2026-11-13 in `api/openapi.yaml`); the web UI (final stage) must reflect it as a persistent stale indicator; HA sees it via the `connection` event and `inverter_offline` 503s. The gate trio (DEF-003) is the operational self-repair layer + journal record, not the owner alarm.
**Why it matters**: P-004 (nothing to babysit) — staleness must be unambiguous in the product the owner already watches, not in a journal they would have to go read; and data freshness is the only signal that catches the inverter drifting off the gateway host.
**Graduation path**: contract landed 2026-11-13 (`State.online` redefined server-computed at the 15 s threshold; `connection` fires on liveness transitions; `inverter_offline` = no data within 15 s). Implementation = plan 2 frame-service stage (freshness from the 5 s telemetry, never the ~293 s bursts; `synctest` per C-004) + web-UI stage. Promote to C-NNN ("no inverter data for >15 s ⇒ the API and web UI indicate staleness unambiguously") on owner ratification. The N-minute push-channel option is retired: the product surface (API + UI + HA via SSE) is the notification.
**Progress (2026-11-14)**: implemented end-to-end — `State.online` is server-computed from the 15 s telemetry freshness (internal/api/handlers_state.go, never the ~293 s bursts), SSE `connection` fires on liveness transitions, and the web-UI badge reflects it (internal/web). What remains is the C-NNN promotion above.
**Regression (2026-11-16, cutover log §3.8/§3.9)**: the implementation keys freshness on the 150 B telemetry (`TeleTS`, internal/api/handlers_state.go), and that stream is **absent under the current cloud handshake** (profile §4 note — none since 11-11, none in any foxess-local session). Live, `online` is permanently false while the session is healthy (30 s keepalives, ~5 min bursts), so the signal is currently useless. Fix options: base freshness on the newest inverter frame of any kind with a window matched to the 30 s keepalive, and/or restore a live telemetry source (the post-1b goal: local Modbus polling). Not "implemented end-to-end" until one lands.
**Fix (2026-11-16, live-verified 15:05 AEDT — cutover log §3.10)**: the live-value poller (framesvc, KH_PRE133 registers every 5 s — profile §5) records ordinary telemetry rows, so the unchanged `TeleTS` freshness rule has a live source again in every uplink form; a dead session stops the polls and `online` goes false within 15 s as designed.
**Status**: graduated (2026-12-29)
**Blocked on**: none
**Discovered**: 2026-11-02, init
**Graduated**: 2026-12-29 — promoted to C-009 by the owner; freshness from the live-value poller (`TestStateOfflineStale`, `TestStateOnlineFromTracker`).

### DEF-003 [GRADUATED]: Gate rule persistence and monitoring
**Category**: missing-feature-area
**Statement**: the gate's default-deny rules are host-level state on the gateway host. If the gateway host reboots (or the rules are otherwise lost) and the rule set is not re-applied, the inverter's egress silently reverts to **default-allow** — it reaches the real cloud unfiltered: a C-007 violation with no visible signal to the owner from the local side.
**Why it matters**: P-001 — the airtightness of "no uncontrolled channel" (C-007) depends on the rule set being live at all times; rule loss silently reopens exactly the channel the gate exists to close.
**Graduation path**: plan 2's resilience/ops design — a persisted rule set (nftables file + boot/restart re-apply, or container-managed rules) plus a detector for "inverter flow to a non-local destination". Promote to a C-007 extension or runbook gate when the owner commits to it.
**Status**: graduated (2026-12-29)
**Progress (2026-11-14)**: stage 1a is live on the gateway host — the `deploy/` set (`gate.nft` + `apply-gate.sh` + `check-gate.sh`, verified end-to-end in a disposable namespace before deploy) is up: default-deny + tproxy 14431 scoped to the inverter src IP, with `foxess-gate.service` (boot re-apply) and the `foxess-gate-check` timer + `RULE-LOSS` journal detector armed; role clarified by the DEF-001 reclassification — operational self-repair, not the owner-facing alarm (that is data freshness). Remaining: the reboot drill proving the boot re-apply (runbook 1a.2); the 1b data-path swap is done (2026-11-15/16, foxess-local on 14431).
**Re-check (2026-12-22, OpenStick journal)**: the reboot drill has run itself three times — power cuts on 2026-11-25, 2026-12-03 and 2026-12-21 — and the boot re-apply failed each time. Each unclean-restart notice was followed 5–7 min later by a gate-rule-loss notice: the 5-minute check, not `foxess-gate.service`, brought the gate back. Traced on the 2026-12-21 boot (the older boots are past the journal): DEF-012. The fail-closed half held: `foxess_gate_boot` was in place throughout, so the inverter was blocked, not unfiltered.
**Reboot drill (2026-12-22, OpenStick, v0.11.0-rc.1)**: passed. The boot re-apply loaded the gate at 7.4 s, before the network had an address; `foxess-gate.service` succeeded and the first 5-minute check found the rules in place (DEF-012 has the timeline). Both halves of the graduation path are live: a persisted rule set re-applied at boot (with the boot-time drop before it), and the 5-minute detector for rule loss and off-allowlist inverter flows.
**Blocked on**: none
**Discovered**: 2026-11-04, update workflow
**Graduated**: 2026-12-29 — promoted to C-010 by the owner; persisted rules re-applied at boot with the inverter blocked until then, rule loss detected and repaired within the check interval (reboot drill passed 2026-12-22).

### DEF-008 [GRADUATED]: Delayed bootstrap trio cannot be quiesced before store close
**Category**: other
**Statement** (discovered 2026-11-15 during DEF-007): the delayed bootstrap trio is a producer that cannot be quiesced before store close — if a 2a registration lands within trioDelay (~4 s) of shutdown, `emitTrio` fires after `st.Close()`: the write fails (conn force-closed) → `RecordAudit after Close` → panic on stop (same class as DEF-007, not covered by `WaitStreams` — it is not a persistStream).
**Why it matters**: P-004/P-005 — a panic at stop corrupts the graceful-shutdown path (systemd restart cycle) in exactly the race window (registration within ~4 s of stop) that a restart-during-registration creates.
**Graduation path**: cancel the trio timer's ctx in `handle.Shutdown` before `st.Close()`, with a deterministic red test (registration armed within trioDelay of shutdown). DEF-007's test deliberately never arms a trio (telemetry frames, no 2a registration) because of this race. Deferred — do not fix mid-cutover (2026-11-15 owner decision).
**Narrowed (2026-11-16)**: the cancellable injection waits (`waitGap` selects on `fl.hc.Done()`) now exit emitters on flow close; the residual is the waitGap-true → `writeS2C`-fail → `RecordAudit after Close` race (the emitter is an untracked goroutine — `WaitStreams` does not cover it). The ctx-cancel in `handle.Shutdown` remains the complete fix.
**Fixed (2026-11-17, audit R1)**: the service tracks its own goroutines (the bootstrap emitters and the flow activation); `Service.Quiesce` closes every flow's quit signal — the emitters' waits and pending writes end at once — and waits for them; `handle.Shutdown` calls it before `st.Close()`. The quit signal is per flow (made in `OnOpen`): under synctest a channel made outside the bubble never counts as durably blocked. Red test: `TestQuiesceStopsEmitters`.
**Status**: graduated (2026-12-29)
**Discovered**: 2026-11-15, during DEF-007 fix
**Graduated**: 2026-12-29 — fixed 2026-11-17 (audit R1) and moved here from Open; `Service.Quiesce` runs before `st.Close()`, pinned by `TestQuiesceStopsEmitters`.


### DEF-012 [GRADUATED]: The gate's boot re-apply fails silently before the network has an address; the check calls the blocked state "unfiltered"
**Category**: other
**Statement** (OpenStick, boot of 2026-12-21, seconds since boot): `foxess-gate-early` loaded the boot-time drop at 6.4 s. `network-online.target` was reached at 15.1 s — NetworkManager's `nm-online -s` waits for its start-up, not for an address — and `apply-gate.sh up` ran at 15.2 s. wlan0's IPv4 lease came at 60.9 s. `up` needs `ip -4 route get <inverter>` for the tproxy target. With no route it exited 1, and it logged nothing: under `set -e` the failing `gw="$(gateway_ip)"` substitution ended the script one line before its "cannot auto-detect GATEWAY_IP" message. `foxess-gate.service` stayed failed for 5.4 h, until a self-upgrade restarted `foxess-local` (whose `Wants=` started the gate again). The 5-minute check found `table ip foxess_gate missing` at 313 s, re-applied the gate and reported rule loss. The owner was sent a **critical** "Gate rule loss: the inverter was unfiltered". It was not unfiltered: the boot-time drop was still loaded (`up` deletes it only when it succeeds). The real impact was the opposite: no path from the inverter to the app, so no data for about 5 minutes after each power cut. `check-gate.sh` and `doctor` test only for `foxess_gate`, so they cannot tell "blocked by the boot-time drop" from "no filtering at all".
**Why it matters**: C-007 / P-001 — the one alarm that should mean "the cloud saw unfiltered traffic" has fired three times for a safe state. P-004 — a failed unit with no reason in the journal, and a recovery that depends on a timer.
**Graduation path**: `up` needs no route: the tproxy target is `:port` (the kernel uses the incoming interface's address; the listener is on 0.0.0.0), with `GATEWAY_IP` kept only as an explicit override; any failure of `up`/`early` logs its line and command; `foxess-gate.service` no longer waits for `network-online.target`. The check reports the boot-drop-only state as its own result (`not-applied`: the inverter is blocked and no data reaches the app), notified as a warning, not as rule loss; `apply-gate.sh show` and `doctor` say the same. Bug, not an invariant: the fix closes the entry.
**Fix (2026-12-22, in the tree, uncommitted)**: `gate.nft` tproxies to `@GATEWAY_IP@:port` with `GATEWAY_IP` empty by default; `apply-gate.sh` has no route lookup and an ERR trap (`set -E`) that names the failing line and command; `foxess-gate.service` is ordered `After=foxess-gate-early.service nftables.service`. `check-gate.sh` writes `result=not-applied` (journal `NOT-APPLIED`) for the boot drop alone; the app publishes `gate-not-applied` (warning, "Gate not applied: the inverter was blocked") and its readiness line warns; `apply-gate.sh show` exits 3 and `doctor` says "blocks the inverter". Red tests: `TestGateUpWithoutRoute` (the live failure, reproduced: exit 1, no output), `TestGateFailureSaysWhy`, `TestGateUnitNeedsNoNetwork`, `TestGateCheckTellsBlockedFromUnfiltered`, `TestGateStatusCheck`/`TestWatchGateNotApplied`, `TestGateNotAppliedNotice`, `TestDoctorBootDropOnly`; `TestGateTproxyDelivers` proves end to end (veth + namespaces) that a port-only tproxy hands the flow to a transparent 0.0.0.0 listener with its original destination. Release review (Greptile, v0.10.0..9dc5486): the check's own repair is recorded (`reapply=ok|failed` in the status file) and a failed one is never reported as a recovery (`TestGateStatusCheckFailedRepair`, `TestWatchGateFailedRepair`, the apply-fails cases of `TestGateCheckTellsBlockedFromUnfiltered`); `TestGateTproxyDelivers` waits on the listener's FIFO signal, not a sleep. Installed copies need `installer.sh` re-run (the gate files are root-owned; self-upgrade replaces only the binary).
**Live (2026-12-22, v0.11.0-rc.1, OpenStick)**: the installer re-run wrote the new gate files and the dongle's MAC to gate.env but left the running gate as it was: `enable --now` does nothing to an active unit, so the new rules waited for the reboot. Fixed with the same change set: `foxess-gate.service` has `ExecReload=apply-gate.sh up` and the installer runs `reload-or-restart` (never `restart`: its stop is `down`, an unfiltered moment); `TestInstallerReappliesGate`. Installs learn they need the re-run from the app: the installer stamps `gate-revision` next to the gate files, and a "Gate files" warning (readiness, setup checklist, `doctor`) plus a one-off `gate-files-outdated` notice name the reason and the command when the stamp is older than the build expects (`TestGateFilesCheck`, `TestGateFilesNotice`; `TestGateRevisionPinned` makes every change to the gate files a decision about the revision).
**Status**: graduated (2026-12-22)
**Blocked on**: none
**Discovered**: 2026-12-22, DEF-003 re-check against the OpenStick journal
**Graduated**: 2026-12-22 — reboot of the OpenStick at 01:31Z on v0.11.0-rc.1 with the rc.1 gate files: early drop at 5.6 s, gate applied at 7.4 s (tproxy `:14431`, IP and MAC), DHCP lease at 10.0 s, `network-online` at 13.9 s; `foxess-gate.service` succeeded, the inverter's session came up through the new rule with its original destination, `online` true, the first 5-minute check `result=ok`, no RULE-LOSS / NOT-APPLIED line and no notices. The 12-21 boot, for comparison: `up` failed at 15.2 s and the check applied the gate at 313 s.

### DEF-011 [GRADUATED]: A stray connection to the inverter port takes the poller's session
**Category**: other
**Statement** (observed live 2026-12-13 on the OpenStick, v0.7.3): every connection to the cloud-channel listener became the active flow as soon as its legs were up, whatever it sent. Four connections that were not the inverter (three from the gateway host itself, one from a LAN host) opened at 00:24–00:29Z, sent a few bytes that never formed a frame, and closed. The first took the session from the inverter; each close left no active flow. The inverter's own session stayed open (keepalives and snapshots kept arriving), so it never reconnected: no polls, `/state` `online: false`, readyz `inverter_connected` failing and an "Inverter offline" notice, for almost four hours until the service was restarted. The inverter still answered ping.
**Why it matters**: P-004 — the owner saw "offline" for an inverter that was connected and talking; any LAN host could silence the live values (and queue every write) by opening a TCP connection.
**Graduation path**: a flow becomes active only once it is ready and has sent a well-formed frame; when the active flow closes, the newest such flow still open takes over. Bug, not an invariant: the fix closes the entry.
**Status**: graduated (2026-12-13)
**Blocked on**: none
**Discovered**: 2026-12-13, live (owner: "reports .90 as being offline but I can ping it")
**Graduated**: 2026-12-13 — `chooseActive` (`internal/framesvc/service.go`); `TestActiveFlowNeedsInverter` pins it (a frameless connection never takes the session; closing the active flow falls back to the open inverter session).

### DEF-010 [GRADUATED]: The gate's presence checks read a live rule as missing (pipefail + `grep -q`)
**Category**: other
**Statement** (found by `tools/flakehunt`, 2026-12-06, after a release preflight failed once under load): `apply-gate.sh` and `check-gate.sh` tested for the fwmark rule and the local route with `ip … | grep -q` under `set -o pipefail`. grep exits at the first match; when ip still has output to write it dies of SIGPIPE, the pipeline fails, and a present rule reads as missing. `up` then re-added it and failed ("RTNETLINK answers: File exists", leaving `foxess-gate.service` failed), and the check reported a false rule-loss (and re-applied the gate). Timing-dependent: rare on a quiet machine, certain with a long rule table. Very likely also the cause of the 2026-11-19 OpenStick "File exists" failure, which the `up` lock (e89654a) was meant to fix.
**Why it matters**: P-004 — a false rule-loss alarm and a failed gate unit are noise the owner must chase; C-007 — a check that misreads the gate cannot be trusted to find a real loss.
**Graduation path**: read each listing whole, then match it (here-string). Bug, not an invariant: the fix closes the entry.
**Status**: graduated (2026-12-06)
**Blocked on**: none
**Discovered**: 2026-12-06, `TestGateConcurrentUp` and `TestGateCheckConntrackTuples` failing 1 run in 10 under `tools/flakehunt` load
**Graduated**: 2026-12-06 — both scripts capture the listing before matching; `TestGateSeesItsRuleInALongRuleTable` (thousands of rules after the gate's: deterministic red) pins it, and `TestNoPipeIntoQuietGrep` forbids piping into a quiet grep in any deploy script (17 instances converted, including the installer's Docker drop-policy and firewall checks).

### DEF-009 [GRADUATED]: Inverter-listener bind failure leaves the service UP but degraded
**Category**: missing-feature-area
**Statement** (observed live 2026-11-15 22:24 during the stage-1b cutover): an inverter-listener bind failure (EADDRINUSE — the tproxied inverter session's kernel socket, still live in FIN_WAIT 59 ms after the local FIN, blocked the `0.0.0.0:14431` bind; prox's `transparentListen` binds without SO_REUSEADDR, so FIN_WAIT and TIME_WAIT both block it, up to ~60 s on the gateway host (re-corrected 2026-11-16)) leaves the service UP but degraded: HTTP/REST alive, inverter leg silently dead, the journal is the only trace.
**Why it matters**: P-004 (nothing to babysit) — a degraded-but-UP state is invisible to the owner and to systemd; the data-freshness signal (DEF-001) would catch it only if the freshness watch runs, and the owner would see "no data" without knowing the listener never bound.
**Graduation path**: startup should fail loud (non-zero exit → systemd retries) or the healthz/state surface must report the dead leg. Interim: runbook 1b.2 carries the drain wait (~60–90 s, tcp_fin_timeout bound) + `ss` verification before restart.
**Status**: graduated (2026-11-16, owner chose fail-loud with a wait)
**Blocked on**: none
**Discovered**: 2026-11-15, live observation during the stage-1b cutover
**Graduated**: 2026-11-16 — `superviseListener` (cmd/foxess-local/listener.go): EADDRINUSE retried every 5 s for up to 120 s, then the process exits non-zero (systemd `Restart=always` retries); any other listener error, or the listener stopping while the service runs, is fatal at once. Tests: the `TestSuperviseListener*` synctest suite + `TestRunCmdExitsWhenListenerFails` (e2e). Residual (reported to prox, not worked around): no SO_REUSEADDR on the TPROXY bind, and no listener-ready signal (the "up" line covers HTTP only; prox's `listening` log line is the readiness proof).

### DEF-007 [GRADUATED]: Shutdown panic — RecordChunk after Close
**Category**: other
**Statement**: stopping the service while capture streams were still persisting raced `handle.Shutdown`'s `st.Close()` against the persisters: `store: RecordChunk after Close` → panic at stop.
**Why it matters**: P-004/P-005 — a panic at stop turns a clean shutdown into a crash-restart cycle (systemd) and risks a partially-persisted tail in the store.
**Graduation path**: quiesce-before-Close in `handle.Shutdown` (`st.WaitStreams()`, error-gated) + a deterministic red test. Bug, not an invariant: the fix closed the entry.
**Status**: graduated (c20f943, 2026-11-15)
**Blocked on**: none
**Discovered**: 2026-11-15, during the stage-1b cutover stop
**Graduated**: 2026-11-15 — quiesce-before-Close landed in c20f943 with `TestShutdownQuiescesCaptureStreams` (deterministic red); the repo-root binary was re-staged at c20f943.
**Reopened and closed again**: 2026-12-29 — the wait never ran with the prox the app owns (production): the test injects its own. The panic was already gone (a late stream is dropped), but a stop lost the last rows of a live session. `TestShutdownWaitsForStreamsWithItsOwnProx` covers it.

### DEF-004 [GRADUATED]: mon150 `-file` "newest" default never resolves
**Category**: tooling-defect
**Statement**: `docs/recon/tools/mon150/main.go` — the `-file` flag is documented as "c2s capture (default: newest under /var/lib/prox/conns)" and the tooling docs (CLAUDE.md, profile §9) describe live mode as following the newest capture with auto-switch on reconnect/rollover, but `newestCapture()` globs `/var/lib/prox/conns/*/c2s.bin` — one level shallower than the actual layout `/var/lib/prox/conns/<date>/<session>/c2s.bin`. The glob never matches, so the function always returns "" and: (a) a run without `-file` silently reads the hardcoded fallback `/var/lib/prox/conns/20261104/1793779365405-2/c2s.bin` (a stale 11-04 session), and (b) the live-mode rotation auto-switch (the `newestCapture()` check in the tailer loop) never fires. No warning or error is printed in either case.
**Why it matters**: P-002/P-005 — a session following the docs believes it is watching the live inverter but is replaying a stale 11-04 capture; decoded "live" values are wrong and the HA-oracle cross-check compares stale frames against live HA data (mismatch or false confidence). The 2026-11-05 session avoided this only by passing `-file` explicitly.
**Graduation path**: fix — glob `conns/*/*/c2s.bin` (or walk the tree) and fail loud instead of falling back to the hardcoded path when no capture exists. Bug, not an invariant: the fix closes this entry; no C-NNN promotion.
**Status**: graduated (e90b04b, 2026-11-06)
**Blocked on**: none (self-contained fix)
**Discovered**: 2026-11-05, owner report
**Graduated**: 2026-11-06 — fix landed in e90b04b (`newestCapture()` globs `conns/<date>/<session>/c2s.bin`, fails loud when no capture); verified in live-tail mode.

## Retired

(None yet.)
