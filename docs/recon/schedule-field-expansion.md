# Schedule field expansion — capture session checklist

Goal: collect the wire and device evidence needed to widen the set of
per-window schedule fields foxess-local lets users edit safely. Today the
writable set (`internal/gateway/params.go` SlotFields + limits) is:
enabled, start/end, work mode, max/min SoC, force-discharge SoC and power,
export limit, import limit, after-cutoff action (force windows) and
from-PV power. The candidates below are the ones with evidence
gaps; closing a gap means meeting the acceptance criteria at the end.

Evidence lives in two phases, because telemetry mode drops every write:

- **Phase A — wire.** `telemetry_only` with a synthetic-ACK window open
  (`capture: true`). Writes drop toward the inverter, but each drop draws its
  six-byte echo, so the cloud's whole push sequence — follow-up blocks,
  mirrors — rides the wire. Modbus reads still pass (D-024), so baseline and
  post-save register dumps are valid in this phase.
- **Phase B — device.** Full mode inside a maintenance window with capture.
  Echoes, post-write read-backs and retention exist only here; read-backs in
  telemetry mode prove nothing about acceptance.

## Controls, every session

- Baseline register dump before the first save: the 48010 schedule table
  (fn 3, addr 48010, count 80) and the 57000 window blocks, straight from
  `POST /api/v1/registers/read` with a full-read-only token — the endpoint
  is `x-full-read-only`, and `tools/probe-registers.sh`'s fixed block list
  does not cover these addresses.
- One **no-op save** first: a change-less save still triggers a push, and it
  is the clean-baseline reference for the burst shape.
- Decoding is post-hoc, not a live tail: embedded prox has no filesystem
  side effects, so there is no c2s.bin to tail; the `capture: true` traffic
  lives in the window capturer, served by the `/captures` endpoints. After
  the session, download the window capture through the gateway API and run
  `mon150 -file` on the downloaded bytes; archive with the session date.
- Record each save's local time in the Log at the bottom.
- Poll `scheduler/get` and `setting/get?key=k121__charge_time` around each
  save (installer credential; full header family; >=2 s apart): whether the
  cloud store carries the edited value is now observable without the wire.
- **One field changed per save.** Bundling is what made the 2026-12-18
  18:13 charge-from-grid edit invisible on the wire.
- Open the ACK window at the full 15 min cap per call and keep every save
  inside an open window: while it is closed, writes drop without the echo
  (the cloud sequence stalls at the first drop) and the capture misses them.
  Watch the UI's live countdown (or `GET /synthetic-ack` for state); re-open
  before the next save whenever a session runs past a window. Open from the
  web UI's Cloud page (duration chips + capture checkbox) or
  `POST /api/v1/synthetic-ack` `{"duration": "15m", "capture": true}`
  (installer role).

## Portal retrieval findings (2026-12-19)

Installer-portal reads with the user-supplied session (cookie + token +
`X-Auth-Platform`). The full captured header family is the reliable set:
enforcement flapped between nodes for the minimal set, and ~40 rapid probes
coincided with it — pace further calls >=2 s apart.

- `GET /dew/v0/device/scheduler/get` answers: `schedulerList` (six entries),
  `schedulerMode`, `modeList` (seven modes with display names, incl. Feed-in
  Priority), `fieldUnits` (SoC 10..100, fdpwr 0..10500 — the installer gate
  ranges). Entry schema: enable, start/end H+M, workMode, minsocongrid,
  fdsoc, fdpwr, maxsoc — **no after-cutoff field and no per-window limits**
  (union across all six entries). Leading hypothesis, unproven: those ride
  the wire client-side and the store drops them — supported by the absence,
  the reset-on-reopen and the collapsed after-code enum; op 1's post-save
  store poll is the confirmation test. Lean, not decisive: no entry carries
  workMode Feedin although the 17:50 edit targeted feed-in near entry 4's
  window; modeList gives the canonical cloud label set to map against wire
  codes {1,3}.
- Every `fdpwr` in the store is 10500: store-state evidence only — the
  ghost is not there now (transient or already cleaned), not a resolution.
- `setting/get?key=k121__charge_time` is the ChargingTime dump §8 asked for:
  grid_flag1/2 plus start/end time1/2 (all zero/false here); no PV-side flag
  in this family.

## Operations

| # | Operation (consumer app unless noted) | Phase | Gap closed | Status |
|---|---|---|---|---|
| 1 | Isolated save: FD-window power 10500→9000 | A | Does a change-save faithfully carry its edit — the ghost-fdpwr=4250 / pre-edit-state ambiguity (§8) | done 2026-12-19 save 1: wire faithful (9000 on main+mirrors), store drops the edit |
| 1b | Recall or repeat: what did the app show after the 2026-12-18 17:50 feed-in confirm (post-save list/detail state)? | none | Clean discriminator for the ghost hypotheses; zero instrumentation. The 17:49/17:50 screenshots are no longer on disk | pending |
| 2 | After-cutoff label cycle on the FD row: three isolated saves Backup→Self-use→Feed-in, each from the previous save's result | A | Per-label wire code; whether Feed-in ever leaves 3 on an FD row (§8's undone probe) | A done with deviation 2026-12-19 saves 2/3/5: the cycle ran Standby→Back Up→Feed-in, not the planned Backup→Self-use→Feed-in — Standby=1, Back Up=3, Feed-in=3; the Self-use leg never ran as a change save (reset-on-reopen no-op), its code 3 standing from Test 1; B via op 3 |
| 3 | Repeat the op-2 cycle in full mode, read-back row0 code after each | B | Whether the device distinguishes the labels at runtime, or only the app collapses them | B leg done 2026-12-19 (full-mode cycle, wire codes, 15200 r3); runtime distinction still unobserved - needs a cutoff event; foxess-local now writes it: the writable subset is {standby, self-use}, Back Up and Feed-in Priority collapsing to self-use (their 15200 r3 follow-up is not replicated) |
| 4 | Installer portal: dump the ChargingTime JSON (baseline) | — | Register map for the grid-charge flag (§8) | done 2026-12-19: dump in the portal findings above |
| 5 | Isolated saves: charge-from-PV off, then on; installer JSON diff + burst after each | A+B | 57000 r6 encoding round-trip and retention | A partial 2026-12-19 save 6 (off leg: 57000 r6 20000→0; on leg skipped as a reset-on-reopen no-op); B retention closed 2026-12-19 (r6=0 held >=5 min at 20:33:47) |
| 6 | Isolated save: charge-from-grid off; installer JSON diff + burst | A | Identifies the flag register the invisible 18:13 save touched | closed: grid charge is the row +6 free-W word, 0 = off — 9310 rode as itself (2026-12-18); save 8: fd_pwr (48010 slot-1 r6) 10500→0 in main+mirrors |
| 7 | Full-mode set export limit 4973 (or import 25001); read registers back **before** any further change | B | Rounding/scale step: does the device rewrite? (§8 "repeat with a read before reverting") | done 2026-12-19: window 4973 and global 5025 both held raw; no rounding step on either path |
| 8 | Full-mode write min-SoC-on-grid 5 on one window; read 48010 back | B | Floor behaviour: refuse (exception), clamp, or hold | pending; 2026-12-19: the app floor of 11 belongs to the cutoff field and the min-SoC field was never reached - still untested |
| 9 | Full-mode export limit on a **self-use** window; read 57000 r3:r4 back | B | Whether KH10 holds export on self-use groups at all (D-034) | reframed 2026-12-19: consumer app exposes no SU-row export limit (global only); wire target known (57250 r3:r4); device hold on SU groups testable only via a foxess-local write |
| 10 | Maintenance window open; three sequential isolated saves on different fields | B | Full-mode accumulation: mirror advances per save, pushes accumulate — the assumption our RMW replication rests on | done 2026-12-19: B9/B10/B11-alt sequential isolated saves in one window; every burst re-pushed the whole table including prior edits |
| 11 | Full-mode read-back of 15200 ×50 after each after-action selection | B | Ground or discard the 15200 r3 correlation from the 2026-12-19 decode — candidate carrier of the Back Up / Feed-in distinction the 48010 row collapses into 3 | done 2026-12-19: r3 tracked 3/2/1 across two modes; Standby omits the block; carrier device role still open |

Op 1 gates the rest: until a change-save is proven faithful on the wire,
per-field evidence from any save is suspect.

## What makes a field safe to edit

All five must hold for the candidate field:

1. the exact register pair and read-modify-write pattern identified from
   Phase A bursts;
2. enum/scaling confirmed by a Phase B device read-back;
3. no follow-up writes beyond the captured ones (the ACK echo is what
   guarantees completeness);
4. retention confirmed post-write in full mode;
5. the out-of-range refusal shape known.

Until then the field stays flagged-not-implemented; after-cutoff action was
the last one — the 2026-12-19 evidence (ops 2/3, B legs) closed it and
foxess-local now writes it.

## Log

Filled in as sessions run: date, op, local times, observer notes, capture
file. Prior evidence (2026-12-18 sessions, Test 1 enum, three-push ghost
comparison) lives in `protocol-profile.md` §7/§8 and is not repeated here.

| Date | Op | Local time | Notes | Capture |
|---|---|---|---|---|
| 2026-12-19 | 0 | 18:51 | control save, no changes; post-save store poll shows no diff vs the pre-session snapshot (schedulerList and k121__charge_time both clean) | decoded: baseline burst = 48010 x80 + six 57xxx x50 + 15200 x50 + eleven mirrors; slot-5 after-code r48=3, 15200 r3=1 |
| 2026-12-19 | 1 | 18:52 | FD row power 10500->9000; store poll (immediate and 45 s late) still shows fdpwr 10500 — the store did not carry the edit; the wire burst is the record | decoded: the wire carries fd_pwr 9000 at slot 5 (48010 r46) and in every mirror while the store held 10500 — the store drops power edits; the wire is the record |
| 2026-12-19 | 2 | 18:53 | FD row after-action Self Use->Standby (pre-edit label Self Use = wire code 3 per Test 1; Standby submits 1, giving the contrast); store poll clean, as expected with no after-cutoff field in the entry schema | decoded: r48 3->1 (Standby=1 confirmed); r46 re-submitted at the baseline 10500 after save 1's 9000 — third reset-on-reopen confirmation; mirrors 48090/48170 r48 3->1, the other mirrors' r48 2->0 |
| 2026-12-19 | 3 | 18:54 | FD row after-action -> Back Up; operator reports the editor showed Self Use before it although save 2 submitted Standby — in-session reset-on-reopen or a misremembering; the wire code disambiguates (Back Up submits 3 either way); store poll clean | decoded: Back Up rides as 3 in 48010 r48 — the same code as the Self Use baseline, so Back Up is indistinguishable from Self Use on the row; 15200 r3 1->3; mirrors 48090/48170 back to 3 |
| 2026-12-19 | 4 | — | skipped by operator: the editor already showed Self Use after save 3, so the planned Self Use save would be a no-op change save — itself consistent with reset-on-reopen (the editor re-shows the baseline label, not the last submitted one) | — |
| 2026-12-19 | 5 | 18:55 | FD row after-action -> Feed-in Priority from the displayed Self Use baseline; whether feed-in rides as 3 on a discharging row is answered by the wire decode; store poll clean | decoded: Feed-in Priority also rides as 3 in 48010 r48; the feed-in/backup distinction instead appears in 15200 r3 (3->2), whose role stays open |
| 2026-12-19 | 6 | 18:56 | FC row (11:02-11:59) charge-from-PV off; store polls clean including k121__charge_time — the per-window toggle does not move the device-level ChargingTime family, which stays reserved for the grid flags; the wire burst attributes the register (the 11-18 owner session saw it as 57000 r6) | decoded: 57000 r6 20000->0 — charge-from-PV off is the group-1 parameter block's from-PV power, as the 11-18 session attributed |
| 2026-12-19 | 7 | — | skipped by operator: the editor re-showed charge-from-PV ON after save 6 submitted off, so turning it back on would be a no-op — second in-session confirmation of reset-on-reopen (the editor re-shows baseline values, not last-submitted ones) | — |
| 2026-12-19 | 8 | 18:57 | FC row charge-from-grid off (editor showed the baseline state first; the save re-submitted PV=on alongside, one deliberate change plus one baseline-equal field); store polls clean including k121__charge_time, as for save 6 | decoded: charge-from-grid off rides as fd_pwr (48010 slot-1 r6) 10500->0 in main and mirrors, confirming the 11-18 row; the 57xxx blocks stay untouched |
| 2026-12-19 | B1-B4 | 20:27-20:28 | FD after-action cycle Standby->Back Up->Feed-in->Self Use in full mode inside a 1 h maintenance window with capture; wire collapse reproduces (Standby=1, Back Up=3, Feed-in=3); 15200 r3 discriminates 3/2/1 and the Standby save omits the 15200 block entirely; live reads agree on the final state | cap 20261219T092620Z: bursts 20:27:18/20:27:43/20:27:54/20:28:22 + mirror resends 20:27:28/20:28:29/20:29:11 |
| 2026-12-19 | B5 | 20:28:47 | FC charge-from-PV off: 57000 r6 20000->0 on wire; retention re-read 20:33:47 (>=+5 min) still 0 -> op 5 closed | same capture |
| 2026-12-19 | B6 | 20:29:35 | FC export limit 4973: U32 pair 0:4973 on wire; device holds 4973 raw, no rewrite; pair persists through later reads -> op 7 closed | same capture |
| 2026-12-19 | B7 | 20:34:17 | operator intended min-SoC-on-grid 5 but the app field was Discharging Cut-off SOC: wire moved time5 fd_soc (48055) 50->11; device holds 11 -> fd_soc is app-mutable raw; op 8 untouched | same capture |
| 2026-12-19 | B8 | - | SU-row export limit not editable in the consumer app (global export limit only); no wire burst -> op 9 reframed: app path unreachable | - |
| 2026-12-19 | B9 | 20:36:32 | FD force-discharge power 9000: wire r46 10500->9000, held raw | same capture |
| 2026-12-19 | B10 | 20:36:58 | FC start 11:02->11:07: wire time1 r1 2818->2823, end unchanged 11:59 | same capture |
| 2026-12-19 | B11-alt | 20:39:39 | operator believed max-SoC 50->45; wire moved time1 r5 (the FC SoC field, fd_soc per section 5) 50->45; r4 pack untouched -> app-label vs wire-field mismatch flagged; true max-SoC edit untested | same capture |
| 2026-12-19 | export probe | 20:44:12 | installer UI global export limit 5030->5025: fn10 @41023 x2 U32 high-word-first (0000 13A1); device holds 5025 raw -> the Nov-23 rounding note does not reproduce on this path | same capture |
| 2026-12-19 | revert save | 20:45:54 | one save bundling both rows (first observed multi-row single save): FD fully restored; FC start + PV restored; FC export and time1 r5 not submitted (reset-on-reopen) -> waived by operator | same capture |
| 2026-12-19 | waivers + final check | 20:47 | operator waived time1 r5=45, 57000 r3:r4=0:4973, global export=5025; r49 excluded as volatile; final dump equals bbase/ within exclusions -> PASS; forward_mode confirmed telemetry_only afterwards | - |
| 2026-12-19 | oddity | 20:44:08 | mbecho @41023 precedes the sole captured 41023 write by 4.2 s with no matching request in capture or message log; unresolved, value evidence unaffected | same capture |