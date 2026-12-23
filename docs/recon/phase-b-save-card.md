# Phase B save card — full-mode device session

One sitting, one operator at the consumer app, one agent on the gateway API.
Every save below is **one field changed**, in order. Report each save's local
time as you go; the agent records it against this card afterwards.

## Preconditions (agent, before the first save)

- foxess-local in `full` mode; maintenance window open with `capture: true`
  (operator switches, installer role). The order of the two switches is
  free — `policy.Decide` lets an active window override any mode and `full`
  passes known kinds without one — but full-first keeps the exposure gap
  between the switches minimal (full-without-window passes only known
  kinds; window-over-telemetry passes everything transparently), starts
  the capture nearest the first save (the mode switch is uncapped, the
  window is not), and keeps known-kind pushes flowing if a capped window
  lapses mid-sitting — under telemetry_only those would drop until the
  re-open. Note the window subsumes `full` entirely while it is open
  (`Decide` step 1 passes every frame regardless of mode), so `full` is
  continuity insurance, not a gate requirement: a telemetry-only sitting
  collects the same evidence, at the cost of an app-visible failure and a
  retry whenever a window lapses mid-save. Window cap is 4 h per call (30 min
  default): the agent watches `GET /api/v1/maintenance` and asks for a
  re-open before expiry. Expect **two windows** for this script.
- Baseline dump (agent): `POST /api/v1/registers/read` — 48010 ×80,
  57000/57050/57100/57150/57200/57250 ×50, 15200 ×50. Saved as
  `B-baseline`; every revert target below is "the baseline value", read from
  this dump, not from memory.
- Agent confirms mode + window state and reports ready.

## Rules during the sitting

- One field per save. Never bundle (bundling is what hid the 2026-12-18
  18:13 edit).
- If the app refuses or errors a save, **stop and report the exact message** —
  the refusal shape is evidence (op 8), not an inconvenience.
- Do not revert anything until the revert block at the end.
- The editor re-shows baseline values on reopen (reset-on-reopen, confirmed
  three times): ignore what the form displays; set the listed value
  deliberately.

## Saves

Rows: FD = force-discharge row 17:59–20:01 · FC = force-charge row
11:02–11:59 · SU = self-use row 00:00–23:59.

| # | Row | Field | Value | Agent reads back straight after | Expected signature |
|---|---|---|---|---|---|
| B1 | FD | after-action | Standby | 48010 ×80, 15200 ×50 | device slot-5 r48 = 1; 15200 r3 sampled for op 11 |
| B2 | FD | after-action | Back Up | 48010 ×80, 15200 ×50 | r48 = 3 expected (wire collapse); a 2 on the device would mean the device distinguishes labels at runtime (op 3's question) |
| B3 | FD | after-action | Feed-in Priority | 48010 ×80, 15200 ×50 | r48 = 3 expected; same runtime-distinction test as B2 |
| B4 | FD | after-action | Self Use | 48010 ×80, 15200 ×50 | r48 = 3; completes the label cycle from the previous save's result |
| B5 | FC | charge-from-PV | off | 57000 ×50 (r6), then again at +5 min | r6 = 0 now and still 0 at +5 min (op 5 retention) |
| B6 | FC | export limit | 4973 | 57000 ×50 (r3:r4) **before any revert** | raw 4973, or a rewritten/clamped variant — the exact words are op 7's answer |
| B7 | FD | min SoC on grid | 5 | 48010 ×80 (slot-5 r4) + any app error | three possible shapes: refusal (record message verbatim), clamp to 10, or hold 5 (op 8) |
| B8 | SU | export limit | 4973 | 57250 ×50 (r3:r4) | holds 4973, or stays at no-limit — the D-034 answer (op 9) |
| B9 | FD | force-discharge power | 9000 | 48010 ×80 | r46 = 9000 on the device (wire faithfulness already proven in Phase A) |
| B10 | FC | start time | 11:02 → 11:07 | 48010 ×80 | slot-1 start word moves; no overlap with the 12:00 window |
| B11 | FC | max SoC | 100 → 90 | 48010 ×80 | slot-1 r4 high byte 90 |

B9–B11 exist for op 10: three sequential isolated saves on different fields
inside one open window, so the capture can show mirror advance per save and
push accumulation — the assumption our RMW replication rests on.

## Revert (after B11, one save per row)

| # | Row | Save |
|---|---|---|
| R1 | FC | restore FC to `B-baseline`: charge-from-PV on, start 11:02 - done; export limit and time1 r5 WAIVED by operator 2026-12-19 (stay 0:4973 and 45; trivial, no real effect) |
| R2 | FD | restore FD to `B-baseline`: min SoC to baseline, power to baseline, and fdsoc (slot5 r5) back to 50 - B7 landed in fd_soc, not min-SoC-on-grid |
| R3 | SU | restore SU export limit to baseline, and SU min-SoC-on-grid to 11 if the B7 fallback save touched it |
| R4 | global | WAIVED by operator 2026-12-19: global export limit stays 5025 W (trivial; operator can change it later) |

One save per row: no Phase A evidence shows the app submitting multi-row
edits in one save — every observed save touched exactly one row. Bundling
*within* a row is fine (no evidence is collected from a revert save); set
each value deliberately, the form's displayed labels are unreliable
(reset-on-reopen).

Then the agent takes a final full dump and confirms the device equals
`B-baseline`, excluding r49 in every 57xxx block (volatile, role open), the two waived FC deltas (time1 r5, 57000 r3:r4) and the waived global export limit (41023 stays 5025).

## After the sitting (agent)

- Download both window captures through `/api/v1/captures/<id>`, decode with
  `mon150 -file … -from 0 -to <seconds>`, cluster bursts per save time.
- Fill the Log in `schedule-field-expansion.md`, close ops 3, 5, 7, 8, 9, 10,
  11 there and in `protocol-profile.md` §5/§8 as the evidence allows.
- Any field whose acceptance criteria are still unmet stays
  flagged-not-implemented.
- Operator reverts the forward mode to `telemetry_only` in the UI once the
  final dump confirms the device equals `B-baseline`: `full` persists past
  window close, and known-kind cloud writes keep passing until it is
  flipped back.