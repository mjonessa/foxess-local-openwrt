# Automations (sidecars)

An automation (a "sidecar") is a separate program that decides *when*
the inverter should do something, from data foxess-local does not have:
wholesale prices, the weather. It acts through the
REST API with its own named token, like Home Assistant does, and it can
run on the gateway host beside foxess-local. foxess-local stays the only
write path (C-003): a sidecar never talks to the inverter.

`examples/aemo-spike/` is the worked example: a force discharge while
the NEM's dispatch price is high.

### D-029: The schedule override — a force window with an expiry, owned by foxess-local
**Context** (owner, 2026-11-21): a sidecar should force-discharge while
the price spikes, unless the SoC is too low. On the KH a force
discharge is a schedule window: `PUT /work-mode` has only self-use and
feed-in. Splicing a window into the table from outside means a blind
full-table replace (racing the owner's edits), avoiding windows that
cross (`schedule_overlap`), the 8-group limit, and midnight. Worst,
windows repeat daily: a sidecar that dies mid-discharge leaves a window
that runs again tomorrow at the same time.
**Decision** (owner, 2026-11-21): `PUT /schedule/override` takes a mode
(force discharge or force charge), an `until`, the cut-off SoC and the
power. foxess-local places and clears the window:
- **Placement.** The first enabled group by index whose window holds the
  time runs (`activeMode`), and enabled windows may nest but not cross.
  The window is cut short where another group's window begins inside
  it, or where a window it starts inside ends first, so it lies inside
  (or beside) every group it meets. It takes the lowest free group below
  every group it lies inside. The owner's groups never move: each
  group's parameter block (57000 + 50·(k−1): import / export limit, PV)
  belongs to its slot; the API writes only a window's export limit in
  it (D-034). No free
  group in front is `409 override_no_group`; a scheduler that is off is
  `409 override_unavailable` (turning it on would start every group).
- **Convention: keep group 1 disabled** (owner, 2026-11-21). A disabled
  group is taken to be free for an override; group 1 runs before every
  other group, so with it free an override always has a place. Nothing
  enforces it: a reservation setting with a `PUT /schedule` guard was
  rejected (the owner prefers the convention; the cloud can rewrite the
  table in `full` or a window anyway). When group 1 is in use, placement
  falls back to the rule above.
- **The inverter enforces the SoC.** The window's cut-off SoC
  (`fd_soc_pct`) stops a force discharge at that SoC; the sidecar does
  not watch it to stop in time. Max SoC and min SoC on grid come from
  the group it runs inside (else 100 / 10).
- **A lease.** One override at a time, held by the token that started it
  (another token: `409 override_held`). The holder renews by sending the
  same request with a later `until`: the group and start stay, the end
  moves. A holder that stops lets it lapse at `until`. The group runs
  through its end minute, so it is written ending the minute before
  `until` (until 15:30 → 15:00–15:29), and a window under two minutes is
  refused (end must be after start). The window ends at the inverter's
  23:59 at the latest; the holder renews after midnight.
- **Clearing.** At the window's end (plus 5 s), on `DELETE` (the holder,
  an expert or an installer), and after a restart, foxess-local clears
  the group: one schedule write, the rest of the table as stored. The
  override is stored (`settings` key `schedule_override.active`) *before*
  its write, so a group on the inverter is always one the expiry loop
  knows; a write confirmed not applied restores the previous state. A
  failed clear is retried every minute (the window recurs only the next
  day). A group the table shows changed by someone else since the last
  confirmed write is left as it is.
- **Never queued.** With no inverter session it is `503
  inverter_offline` and nothing is written: a queued override would land
  after its caller gave up.
- **Writes.** Each start, renewal (when the end changes), and clear is
  one `schedule` write against its budget (10 an hour). A renewal that
  asks for the same minute is not written. A sidecar renews in steps
  (the example: 30-minute leases, renewed when under 10 minutes remain).
- The audit names the holder; `GET /state` carries `schedule_override`;
  the system events `schedule-override-started` / `-ended` reach the UI
  and are notified at `info` (ntfy priority 3): the holder, mode, power,
  window and cut-off; the end gives why (expired, ended by …). A renewal
  is not news. (Owner, 2026-11-25; until then only the sidecar notified,
  D-030. The example now sends only what foxess-local cannot know: a
  short "Price spike" notice with the price at the start, and a refusal;
  no notice at the end.)
  "Running now" names the holder and the end, with "End override now".
**Rejected**:
- a sidecar editing `PUT /schedule` itself: the races and the daily
  recurrence above, re-solved by every sidecar;
- shifting the owner's groups down to put the override in group 1: the
  parameter blocks would no longer match their windows;
- an inverter window longer than the lease, ended early by foxess-local:
  if foxess-local stops, the inverter would run on to the long end.
**Traces**: `internal/schedule::TestPlanOverride`, `TestScheduleOverrideStart`,
`TestScheduleOverrideRenew`, `TestScheduleOverrideDelete`,
`TestScheduleOverrideExpiry`, `TestScheduleOverrideOwnerChanged`,
`TestScheduleOverrideRefusals`, `TestRunOverridesExpiry` (synctest);
`cmd/foxess-local::TestScheduleOverrideNotices`.

### D-039: A schedule write can name the table it was made from
**Context** (owner, 2026-12-30): `PUT /schedule` replaces the whole
8-group table, and its clients read, edit and write back: the web UI,
Home Assistant, an MCP assistant, scripts. Two of them at once, or one
and the FoxESS app, and the last write undid the other's change without
a word. The worst case needed only one client: a Schedule page loaded
while an override ran (D-029) still had its window, and saving it after
the override ended put a force discharge back that runs every day. The
override itself did the same, from the other side: it writes the whole
table as last polled, up to 5 minutes old.
**Decision**:
- **A revision of the content.** The schedule in `GET /state`, the
  `config` events and the write's answer carries `revision`: a hash of
  the registers a client sees (48000 r0; each group's row but the
  reserved word and the undocumented +9; its import / export limit and
  from-PV word). It survives a restart, and a table changed back is the
  same table again. A group's parameter block is covered where it is
  known (the inverter may refuse groups 6–8's), and the revision says
  which. There is none until the table has been read whole.
- **In the body, not `If-Match`.** `/state` is not the schedule's own
  resource, and an MCP tool sends no headers: a client that sends back
  what it read is protected without doing anything for it.
- **The gateway compares** (C-003), with its own read just before the
  write (`Command.Expect`), not the API with the last poll: a change at
  the inverter's panel is seen too. Another table: `409
  schedule_changed`, nothing written, nothing on the write budget, no
  alert. The registers just read go to the store, so the client's next
  `GET /state` has the change. A parameter block the inverter no longer
  serves is a conflict too, and is forgotten: the next revision leaves it
  out, where a failure would keep an override from ever ending. A write whose values the inverter already
  holds succeeds whatever the revision: a retry after a lost answer
  undoes nothing.
- **Optional.** Without a `revision` the write replaces whatever is
  there, as before: existing clients keep working. One that is not a
  revision is refused, never ignored.
- **Never queued.** With no inverter session a write with a revision is
  `503 inverter_offline`, and one waiting behind a poll read fails with
  its session: on the next one it could conflict with nobody there to be
  told. (Without a revision it is queued, as before.)
- **Sent back as read.** `PUT /schedule` takes the schedule exactly as
  `GET /state` shows it: `default` is ignored, and a window without a
  from-PV flag of its own may repeat the held one.
- **The override** always writes over the table it was planned on. After
  a conflict it is planned once more, on the table just read; a second
  one is the caller's `409`. An end that finds its group taken by
  someone else leaves it.
- **The web UI** sends the revision its form was filled from. A refused
  save keeps the edits on the page; Reset shows the current schedule.
- **Left**: a cloud write relayed in `full` mode between the gateway's
  read and its write (under a second or two) is not seen; the inverter
  has no compare-and-write.
**Rejected**:
- requiring it: it breaks every existing client for a race most never
  meet;
- merging the two edits: windows may not cross and their order decides
  which one runs, so a merge can mean what neither client asked for;
- the same for work mode, meter compensation, limits, forward mode and
  `PUT /settings`: each write sets only the values it names, and the
  last one is what its sender wants, whatever was there.
**Traces**: `internal/gateway::TestScheduleRevision`,
`TestScheduleExpectHolds`, `TestScheduleExpectStale`,
`TestScheduleExpectAlreadyHeld`, `TestScheduleExpectStaleMode`,
`TestScheduleExpectNeverQueues`, `TestScheduleExpectStaleFlushes`,
`TestScheduleExpectUnreadableBlock`,
`TestScheduleExpectUnreadableUnchanged`, `TestScheduleExpectBusy`,
`TestExpectValidated`;
`internal/store::TestForgetRegisters`, `TestRecordRegistersAsOf`;
`internal/api::TestScheduleRevisionTwoClients`,
`TestScheduleRevisionChains`, `TestScheduleRevisionSeesTheInverter`,
`TestScheduleWithoutRevision`, `TestScheduleSaveAfterOverrideEnds`,
`TestOverrideKeepsConcurrentChange`, `TestOverrideEndLeavesATakenGroup`,
`TestOverrideEndsWithoutAnUnreadableBlock`, `TestUnreadableBlockIsAnnounced`,
`TestOverrideRefusedAfterConflict`, `TestScheduleVerbatimRoundTrip`,
`TestScheduleRevisionNotQueued`, `TestConflictKeepsNewerRegisters`,
`TestSectionsOf`; `cmd/foxess-local::TestGwObsReadsPublishNothing`.

### D-041: Schedule profiles — a named schedule, applied by name
**Context** (owner, 2026-12-30): switching between a cautious schedule and
a bolder one (a holiday, say) means remembering every window's details. An
automation can already send a whole table, but then the windows live in its
code: nobody can try them in the web UI first, or adjust them without
editing the automation. Users who manage their windows from Home Assistant
do not need this, and nothing changes for them.
**Decision**:
- **A profile is a named copy of the 8 groups**, each in its own slot (the
  order decides which window runs), with an optional description: the
  owner's notes, up to 500 characters, shown in the list and never written
  to the inverter. It is kept in the store (`settings` key
  `schedule_profiles`), so a backup has it. It holds the schedule only, not
  the base work mode, which runs wherever no window does.
- **The id is fixed when the profile is created** (made from its name), and
  a rename changes only the name: automations use the id. Names are unique,
  whatever their case. At most 20 profiles are kept.
- **Every window in use says everything.** An absent field of `PUT
  /schedule` keeps what the inverter holds; in a profile it would let the
  last profile's setting into the next one. So a save is refused unless
  each enabled group has its import and export limit and, for a force
  window, its after-cutoff action and from-PV flag. In the web UI a cleared
  export limit is none (100000), as today; an empty import limit has to be
  filled in. Limits are kept as the number, 99999 and 100000 included.
  Three exceptions:
  - a from-PV flag on a window that is not a force window is dropped, as
    `GET /state` shows one there but no write can set it;
  - groups 6–8, whose parameter blocks an inverter may refuse: a limit or
    flag that cannot be read is left out, and applying leaves it alone;
  - a group that is off is stored as an unused one, and applying leaves its
    parameter block alone. No window uses it.
- **`vpp-discharge` is refused**: foxess-local keeps that mode where the
  inverter holds it and never creates it.
- **Otherwise a profile is checked as `PUT /schedule` is**, when it is saved
  and again when it is applied: the inverter may have changed in between.
- **Defining one never writes to the inverter.** Updating the profile that
  is running changes nothing until it is applied again.
- **An override is left out.** A profile made from the current schedule has
  the override's group (D-029) as off. The API does it for the window of the
  running override, so a client may send back what `GET /state` shows. The
  web UI also marks that group when it fills the form, so it is left out
  even if the override has ended since.
- **Applying replaces the whole table** and turns the scheduler on, as one
  `schedule` write through the gateway (C-003): the same write checks
  (C-008), budget and audit, which names the profile. A profile the inverter
  already holds is not written and costs no budget, so asking again is safe.
- **Refused while an override runs**: `409 override_active` with the time it
  ends (`until`), whoever holds it. The caller tries again after that, or
  ends the override first.
- **Never queued.** Applying always names the revision of the table it
  replaces (D-039), since a schedule write without one is queued when the
  session is lost. No revision (the table has not been read whole, as after
  a restart) is `503 schedule_unknown`; no session is `503
  inverter_offline`. When the table has changed it is read and tried once
  more, then `409 schedule_changed`. In all of these nothing is written.
- **A write that stops part-way** is reported as any schedule write's
  (`applied: partial`, or `unknown` without a read-back). Applying again
  completes it.
- **What runs is worked out, never stored.** `GET /state` has
  `schedule_profile` (id and name): the profile whose windows the inverter
  holds, the override's group left out. It is `null` when none matches, the
  scheduler is off or the table is not known. The cloud, the panel and other
  clients all change the table, so a stored "active" flag would lie.

| Request | Role | |
|---|---|---|
| `GET /schedule/profiles` | as `GET /state` | every profile, whole |
| `POST /schedule/profiles` | standard | create; answers with the id |
| `PUT /schedule/profiles/{id}` | standard | replace its name and windows |
| `DELETE /schedule/profiles/{id}` | standard | the inverter keeps its schedule |
| `POST /schedule/profiles/{id}/apply` | standard | write it to the inverter |

**Web UI** (the Schedule page):
- *Save as profile* stores the form as it is, saved to the inverter or not.
- *Edit* opens a page of its own for that profile: name, description and
  the windows, and nothing that is not the profile's — no scheduler
  switch, and no *Save schedule* that would write the inverter. *Save
  profile* stores it; *Save and apply* previews what would change and,
  confirmed, stores and applies. *Cancel* leaves it as it was. Leaving
  the page ends the edit. A profile saved by the earlier version has no
  description.
- *Apply* lists what would change and asks first. It is off while the form
  has unsaved changes.
- *Delete*; a rename is an edit of the name. The id is shown, for
  automations.

**Home Assistant**: a `rest_command`. `docs/home-assistant.md` gets the
recipe with the feature: retry until the answer is `200`, and a `timeout`
above the 30 s a write may take (Home Assistant's default is 10 s).
**Priority served**: P-004.
**Trades against**: P-005.
**Rejected**:
- ending a running override to apply a profile: a holiday toggle would cut
  a price-spike discharge short;
- queueing an apply, or holding it until the override ends: it would land
  after its caller gave up (as D-029);
- profiles that hold only some windows or fields: windows may not cross and
  their order decides which runs, so what a merge does depends on what was
  there before.
**Left out of the first version**: switching at a time or date; MCP tools;
a profile selector in foxess-control.
**Traces**: `internal/api::TestProfileSwitch`, `TestProfileTurnsTheSchedulerOn`,
`TestProfileWithoutTheOverride`, `TestProfileNeverQueued`,
`TestProfileOverAChangedTable`, `TestProfileSaysEverything`,
`TestProfileRefusals`, `TestProfileNames`; `internal/web::TestProfileForm`.

### D-030: Notices from automations, and a kept list of every notice
**Context** (owner, 2026-11-21): a sidecar should tell the owner what it
did (a discharge started, ended, or was refused) through the same
webhook / ntfy targets, attributed to it, without its own notification
setup. The notifier dropped a notice when no target was set, and the
outbox forgot a notice once delivered, so the web UI had nothing to list.
**Decision** (owner, 2026-11-21):
- `POST /notices` (standard): event (`[a-z0-9][a-z0-9-]{0,39}`),
  severity, a one-line title (≤ 120), a message (≤ 1000, no control
  characters but newlines: the title becomes ntfy's `Title` header). It
  goes through the notifier like foxess-local's own notices: the outbox
  (survives a restart, retried), both targets, and the 15-minute dedup
  (keyed by origin, event and message).
- **Origin** is the token's name: the webhook body carries `origin`
  (absent on foxess-local's own), ntfy's title is `origin: title`. The
  event is delivered as `sidecar.<event>`, so a sidecar can never pass
  for one of foxess-local's events (`inverter-offline`, `grid-lost`) in an
  HA automation. `critical` (ntfy priority 5) needs an expert or
  installer token.
- **Budget**: 20 an hour per token (rolling, in memory: a restart resets
  it), `429 notice_rate` with Retry-After.
- **The list**: every notice that is news (not a repeat) is journalled
  (`notify.WithJournal`) before the target check, into the `notices`
  table (schema v14; the newest 500, none older than 30 days), whether or
  not a target is set. `GET /notices` (read-only) pages it newest first;
  Activity → Notices shows it, refreshed on the `notice` system event (an
  automation's notice is also toasted; foxess-local's own already has its
  own event). The outbox gains `origin` (schema v14).
**Rejected**: a separate notice channel per sidecar (its own targets):
the owner configures notifications once; a sidecar-chosen severity
without a cap: a standard token could page the owner at priority 5.
**Traces**: `internal/notify::TestNotifyJournalAndOrigin`;
`internal/store::TestNotices`, `TestOutboxSurvivesReopen`;
`internal/api::TestNoticePost`, `TestNoticeRefusals`.

### D-031: An automation's own data goes to the owner's metrics stack, not into foxess-local
**Context** (owner, 2026-11-26): graph the price an automation acts on
beside the battery. A sidecar API that stores its series in
foxess-local, kept and shown like the inverter's, was weighed and
dropped: the inverter's series are fixed columns (one migration each),
retention is per inverter session, the 15-minute rollup assumes 5 s
samples, a third standard-token write path would land on fragile
storage, and a sidecar's titles cannot be translated.
**Decision** (owner, 2026-11-26): a sidecar exports its own metrics
over OTLP/HTTP to the owner's collector (otelcol → Mimir / Prometheus →
Grafana). foxess-local is not involved. The example does it with the
standard library (`otlp.go`): off unless an endpoint is set (`-otlp` or
the standard `OTEL_EXPORTER_OTLP_*` variables), one push per tick, a
failed push only logged.
**Rejected**: `PUT /series/{name}/points` with namespaced, capped series
and their own rollup: a second store inside foxess-local for one
example's data; the OTel SDK: a much larger binary and RSS on an
OpenStick, for one small request every 5 minutes.
**Traces**: `examples/aemo-spike::TestOTLPFromEnv`,
`TestTickExportsMetrics`, `TestTickExportsErrors`.

## The worked example: `examples/aemo-spike`

A force discharge on NEM price spikes (AEMO's NEMWeb DispatchIS reports,
the `DISPATCH,PRICE` table's `RRP`): some plans reward exporting while
the wholesale price is high. Its only network sources are NEMWeb and
the foxess-local API, plus an OTLP collector when metrics are on
(D-031). Policy (`Policy.Decide`) is a pure
function with a table test; the loop holds a 30-minute lease, renewed
under 10 minutes left, with ends rounded to 5 minutes. Standard library
only; ~7 MB static, ~14 MB peak RSS for one decision; a systemd unit
with `DynamicUser`, `MemoryMax=48M`. It is not shipped: an example to
copy.
**Traces**: `examples/aemo-spike::TestParseDispatchCSV` (a real report's
rows, public data), `TestNEMWebLatest`, `TestDecide`,
`TestTickStartsAndNotifies`, `TestNextTick`; metrics: D-031.

### D-034: A window's own export limit, a self-use override included
**Context** (owner, 2026-11-29): VPPs such as Amber stop a site
exporting while feed-in prices are negative, when the battery and the
house cannot absorb the solar, without changing the inverter's export
limit: they set the export limit of a schedule window, a self-use one
included. Each group's parameter block (57000 + 50·(k−1), profile §5)
carries that limit at r3:r4 (U32 W, high word first; 100000 = none),
apart from the inverter's own (41023). foxess-local showed it read-only.
**Decision** (owner, 2026-11-29):
- **Schedule.** `PUT /schedule` takes `export_limit_w` (0..100000) on
  any group, any work mode; absent keeps what the inverter holds. The
  gateway (C-003) reads the group's parameter block in the read phase
  and writes it back with only r3:r4 changed, after the mirror blocks;
  the rest as read, r49 included (the inverter keeps it). It skips the
  block when it already holds the limit. (Owner, 2026-12-19:)
  `import_limit_w` (r1:r2, same scale) joins it: absent keeps the held
  value; the UI sends it only as typed (0 is a real value; no
  clear-to-none path until import's 100000 meaning is confirmed). PV
  stays read-only.
- **Override.** `PUT /schedule/override` also takes `self-use`, which
  needs `export_limit_w` and no cut-off or power (the group gets the
  unused-group shape: fd SoC 10, power 0). A force override may give
  one. An override's group always carries a limit: the asked one, else
  none, so a group whose block still holds an earlier window's 0 W does
  not pass it on; clearing the group puts it back to none.
- **Evidence (C-008).** The encoding is the cloud's own (its writes of
  57000–57250 on the verified KH10 profile, profile §5) and falls under
  the `schedule` capability. That the inverter honours the limit in a
  self-use window is not yet observed (every non-default export limit
  seen was on a force-discharge group); the owner tests it at midday
  (profile §8) before automations rely on it.
- The Schedule page has an "Export limit" field on each window (empty:
  none; cleared: back to none) and an "Import limit" field (empty:
  keeps the held value). The field shows the held value as read, the
  100000 sentinel included; an unread block is labelled "not read
  yet" rather than shown blank (2026-12-20).
**Rejected**: changing the inverter's export limit (41023) for the
window: it is the site's legal limit (here 5 kW), and a foxess-local or
sidecar that stops would leave it changed.
**Traces**: `internal/gateway::TestScheduleReadsGroupParams`, `TestScheduleWritesExportLimit`,
`TestScheduleExportLimitHeldOrMissing`; `internal/api::TestPutScheduleExportLimit`,
`TestPutScheduleExportLimitBounds`, `TestScheduleOverrideSelfUseExport`,
`TestScheduleOverrideNoStaleLimit`, `TestScheduleOverrideSelfUseNeedsLimit`.
