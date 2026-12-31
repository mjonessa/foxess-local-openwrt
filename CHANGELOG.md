# Changelog

Notable changes to foxess-local, newest first. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions
follow [semantic versioning](https://semver.org/).

Add entries under **[Unreleased]** as changes land, under one of these
headings:
- **Breaking:** you must act when upgrading.
- **Added**
- **Changed**
- **Deprecated**
- **Removed**
- **Fixed**
- **Security**

`make tag` picks the next version from them. Breaking or Removed bumps
the major version (the minor one before 1.0); Added bumps the minor
version; anything else bumps the patch version.

## [Unreleased]

### Added

- OpenWrt support (`deploy/openwrt/`, see INSTALL-OPENWRT.md): an
  installer for OpenWrt 22.03+ routers (firewall4/nftables, apk or
  opkg) with procd init scripts for the app, the gate and the boot-time
  drop, a 5-minute cron gate check, state in `/opt/foxess-local`
  (OpenWrt's `/var` is RAM), and the upgrade guard run before every
  start. The app detects OpenWrt and its fix hints and `foxess-local
  doctor` name procd, `logread` and the init scripts instead of
  systemd.
- `foxess-local backup` and `foxess-local restore`: the database,
  tokens, certificates, settings and config in one file. A backup runs
  while the service does; a restore checks the file first and replaces
  everything or nothing. INSTALL.md shows a daily timer.
- `[retention] audit_days` (default 365): activity log entries older
  than this are deleted. 0 keeps them for ever, as before.
- Saving the schedule no longer undoes a change made elsewhere in the
  meantime: the web UI's save is refused and says so, with your edits
  still on the page. API and MCP clients get the same by sending back
  the schedule's new `revision` (`409 schedule_changed`); without it,
  `PUT /schedule` works as before. With the inverter offline, a save
  that carries one is refused instead of waiting to be sent.
- `PUT /schedule` takes the schedule exactly as `GET /state` shows it.
- Schedule profiles: save the Schedule page's windows under a name, and
  switch between them there or from an automation (`POST
  /schedule/profiles/{id}/apply`). Saving or changing a profile never
  writes to the inverter; applying one replaces the whole schedule.
  docs/home-assistant.md has an example. `GET /state` names the profile
  the inverter holds (`schedule_profile`). Editing a profile opens a
  page of its own, with a description field, and saves and applies in
  one step. See D-041.
- `GET /state` says the highest power the inverter accepts in a schedule
  window (`identity.schedule_power`), so far for the KH10. A higher one
  is refused before anything is written.

### Changed

- `installer-openwrt.sh` stamps the gate-files revision, so the "Gate
  files" check works on OpenWrt, and a re-run re-applies a running gate
  atomically instead of restarting it.
- `installer-openwrt.sh` follows the v0.12 installer: a new install
  needs a token to read, `ALLOW_NTP`/`ALLOW_DNS` in `gate.env` survive
  a re-run, and the binary is checked against `SHA256SUMS` when present.
- The gate scripts no longer need GNU grep (`grep -P`), so they run with
  busybox.
- `POST /api/v1/registers/read` now needs an expert token (was
  installer). It still writes nothing, and a `full-read-only` token
  still reads. `tools/probe-registers.sh` takes an expert token.
- New installs need a token to read anything (`[access]
  public_read_only = false`). Existing installs keep their setting.
- The inverter's serial number needs a token, on the API and on the
  live event stream. Home Assistant's foxess-control integration uses
  it to recognise the inverter: give the integration a token.
  Assistants connected over MCP never get it.
- The installer checks the release's signature before it runs the
  binary, so `SHA256SUMS` and `SHA256SUMS.minisig` must be next to it.
  `--allow-unsigned` is for a binary you built yourself.
- Live update streams are shared out: one device can no longer use up
  every stream and lock out Home Assistant or your browser.
- Updated libraries: SQLite (3.46 to a current version), TOML.
- The gate no longer lets the inverter reach time servers (NTP) or this
  machine's DNS resolver. The inverter needs neither, and each was a way
  out of the gate. `ALLOW_NTP=1` or `ALLOW_DNS=1` in
  `/etc/foxess-local/gate.env` brings one back. Existing installs get
  this, and the gate rule below, by re-running the installer: the app
  shows a "Gate files" warning until then.
- The readiness line and `doctor` warn when the gate knows the inverter
  by its address only (no MAC address): it then does not follow a
  changed address and does not filter IPv6.

- `[retention] raw_hours` counts from each record, not from the end of
  its connection: a connection that stays up for weeks no longer keeps
  all its raw data.

### Fixed

- The egress gate now lets the inverter's DHCP reach this machine. On a
  router that is also the DHCP server, the gate dropped the dongle's
  renewals, its lease expired and it fell off the network.

- The 5-minute gate check no longer reports the inverter's DHCP to this
  machine as an off-allowlist flow (a false RULE-LOSS that re-applied
  the gate).
- Clock keeping keeps its history across an update: the readings
  behind the sub-second estimate and the daily drift, and the last
  correction with where it landed. Before, the estimate and the drift
  started again from nothing, the Clock keeping check forgot the last
  correction and how many in a row it was, and the limit of one
  correction an hour started again. If the last correction cannot be
  read back, corrections wait and the check warns.
- The Schedule and Inverter pages appear at once over a slow connection
  or with many pages open. They used to stay on the previous page until
  the service had answered.
- Starting or ending a schedule override no longer undoes a schedule
  change made in the FoxESS app or on the inverter in the last few
  minutes.
- Open pages and event-stream clients learn at once when only a window's
  import or export limit changed.
- A full or failing disk no longer loses what was waiting to be written.
  Records wait in memory (up to 10,000) and are written once there is
  room, and old raw data is discarded at once instead of within the
  hour. One bad record no longer takes the rest of its batch with it.
- Energy in the history uses the real time between samples. It assumed 5
  seconds, but a poll takes longer, so it read too low. Only new history
  is affected.
- Stopping the service saves the last records of a connection that was
  still open.
- A malformed answer from the inverter can no longer crash the app. A
  fault while handling a frame now ends that connection, which comes
  back by itself, and is in the activity log.
- The command that checks a download works with minisign 2, which looks
  for the signature under another name.
- Stopping the service now ends its background work and running
  commands before the database closes: a stop at the wrong moment could
  crash instead.
- The service restarts by itself when its web server stops or when it is
  stuck. Before, it could stay up without answering. The second needs
  one installer re-run, for the updated service file.
- Memory no longer grows with every closed connection and every failed
  poll. Failed commands stay listed, the newest 256 of them. The
  service is also limited to 60% of the machine's memory.

### Security

- The installer no longer runs the installed app as root to read its
  version. The app's own user can change that file, so a compromised app
  could have gained root at the next installer run.
- A problem report no longer contains token names, real dates, or IPv6
  and MAC addresses in its event list.
- The cloud simulator (off by default) gives out its web token only to
  callers with the API key. Its writes are in the activity log, and are
  refused while a schedule override is active.
- Another device on your network can no longer pose as the inverter by
  connecting to the inverter port (14431) on this machine. It could take
  over the session, receive every command and feed in false readings.
  The app refuses connections that did not come through the gate, and
  the gate drops them.
- `full` mode checks the exact shape of each cloud frame, not only how
  it starts. A firmware push whose identifier looked like a settings
  write could pass without a maintenance window.
- Frames the policy blocks no longer influence how this app addresses
  its own writes to the inverter.

## [v0.11.0] - 2026-12-27

### Added

- A `gate-not-applied` notice (warning): the gate check found the
  gate missing while the boot-time drop still blocked the inverter,
  and applied it. Readiness and `doctor` say the same. When the
  check cannot put the gate back, its notice and readiness line say so
  instead of reporting a recovery.
- A "Gate files" check (System → Setup, readiness, `doctor`) and one
  `gate-files-outdated` notice when the gate files are older than the
  running version expects: a self-upgrade replaces only the binary,
  so they say why and how to re-run the installer. The installer
  stamps the revision it wrote. After setup, the System page's Setup
  link counts what needs attention.
- The schedule override (`GET /state`, `GET` and `PUT
  /schedule/override`) has `yours`: true when the caller's token
  holds it. A sidecar tells its own override from another's without
  knowing its token's name.

### Changed

- The dashboard no longer shows a “Battery” heading above
  the large state-of-charge value.
- The Help page's download panel is now “Device summary"
  (was “Diagnostics”). The problem-report panel is tinted
  amber and the device-summary panel green, so the two
  downloads are distinguishable at a glance.

### Fixed

- The gate now loads at boot. It waited for the network, then
  failed without a word when the address came later (OpenStick: 45 s
  later). The 5-minute check applied it, and after each power cut the
  owner got a critical "the inverter was unfiltered". It was blocked,
  not unfiltered, but sent no data for about 5 minutes. The gate now
  needs no route; a failure names its line. Re-run `installer.sh` to
  get the fixed gate scripts and unit (DEF-012).
- A re-run of the installer applies the new gate at once. It used to
  write the new files and leave the running gate as it was until a
  reboot. The gate unit reloads (one atomic replacement), never
  restarts (a stop would leave the inverter unfiltered for a moment).
- `examples/aemo-spike` recognises its own override from `yours`.
  With a token not named like `-name`, it took its override for
  another's: a spike's discharge ran on after the price fell, until
  its lease ended. It still matches `-name` on a foxess-local too old
  to say.
- `examples/aemo-spike` discharges at 10500 W by default (was 5000 W),
  the most foxess-local allows. A spike inside the owner's own force
  window no longer cuts its power; the export limit still caps what
  reaches the grid.

## [v0.10.0] - 2026-12-21

### Added

- `tls.identity_hint` (default on): local sessions present the captured
  cloud leaf identity — subject DN, SAN set unioned with the dialed
  destination IP, validity window — through prox's CA-chained mirror
  (`internal/leafhint`). The selector always speaks; prox's live mirror
  overrides it whenever an upstream observation exists, so the baked
  identity only fills the flows mirroring cannot serve (forward mode
  off, or a dial without a cloud hello). Every fallback (mirror
  failure, mint failure) is logged and audited with its decision
  trail.
- The client-leg TLS audit row carries the negotiated version, and
  non-success outcomes log at warn level.
- Problem reports carry the decision trail of a connection failure:
  identity-hint decisions (`hint`: spoke/fallback rows, plus a startup
  row when `tls.identity_hint` is off), inverter-bind retries (`bind`),
  upstream dial failures (`upstream-fail`) and client TLS alerts
  (`tls-alert`); the bundle manifest states the effective forward mode
  and whether `tls.identity_hint` is on.

### Changed

- Adopted prox v0.1.0, the first tagged release: upstream-mirroring
  handshake pipeline (negotiated selection, cert identity/structure
  mirroring, RSA/ECDSA leaf choice), evidence-based reject labelling and
  both-leg capture; conformance suite re-run green against the new pin.
- the previous pseudo-version pin (`359e3da`) is no longer reachable
  from any ref in the rewritten public history; moving to the `v0.1.0`
  tag retires that resolution risk for clean clones.
- The Energy section's four tiles stay on one row in windows down to
  about 660 px wide: the grid's minimum track is 140 px instead of
  150 px, so the fourth tile no longer orphans onto a second row;
  phone widths still stack them 2×2.

## [v0.9.0] - 2026-12-20

### Added

- `PUT /schedule` accepts per-window `import_limit_w` (0..100000): the
  group parameter block's r1:r2, read-modify-written like the export
  limit; absent keeps what the inverter holds. The Schedule page gets
  an Import limit field on each window (empty keeps the held value).
- Synthetic-ACK recon window (`POST /api/v1/synthetic-ack`, installer-
  gated, duration required, 15 min cap per call): while open, a
  telemetry-mode write the gate drops also draws its six-byte echo
  toward the cloud, so the cloud's push sequence continues past the
  drop and its later blocks (window params, mirrors) reach the wire for
  capture — optionally recorded byte-exact, like a maintenance window
  (`capture: true`). Nothing flows toward the inverter; every echo is
  audit-marked (`synthetic-ack`). The cloud is told the write applied
  when it did not: open only for as long as the capture needs. The
  Cloud page also gets its control: duration chips, capture toggle,
  live countdown and close.
- Schedule windows: the after-cutoff action (standby / self-use) and the
  from-PV flag are editable in the window editor; the force-charge row's
  power control is labelled Charge from grid, matching the wire.

### Changed

- The schedule windows' limit fields show the value the inverter
  holds, the 100000 "none" sentinel included, instead of leaving the
  box blank; a group whose parameter block has not been read is
  labelled "not read yet" rather than passing blank or "no limit"
  off as a state.

### Fixed

- The from-solar checkbox in a schedule window's editor displayed above
  its label instead of beside it: the label lacked the row modifier the
  form's other checkbox labels use.
- A window's recording ends at its deadline even with no endpoint
  read: a claim-aware sweep runs on a tick, replacing the command-layer
  watcher that stopped the shared capturer on every maintenance close
  or expiry — including while another window still wanted the
  recording. An expired window's claim does not survive a reopen —
  including the maintenance machine's one-second reap lag:
  capture:false on the reopened window records nothing.

## [v0.8.0] - 2026-12-16

### Added

- When the inverter refuses a write, the error says so: the Modbus
  exception and its meaning, in the web UI and in the API
  (`command_failed` with `inverter_exception`). Before, the UI said only
  "no read-back from the inverter". A schedule save is several writes:
  when the inverter refuses one after taking earlier ones, `applied` is
  the new `partial`, in the response and in the activity log.

### Changed

- A schedule window's "Min SoC on grid" takes any value from 0 to 100.
  The 10 % floor from the installer's range is no longer applied in the
  UI, the API or the gateway: the inverter decides, and a refusal is
  reported (above). Max SoC and the target SoC keep their 10 % floor.

- The release preflight (`make prerelease` / `make final`) runs a
  Greptile review of everything since the last final release tag: any
  finding blocks the release (`GREPTILE_SKIP=1` ships anyway). An
  unreachable Greptile — CLI missing, not signed in, no network —
  warns and lets the release continue. A completed verdict is cached
  for that exact range and commit: preflight replays it instead of
  spending credits on the same diff again; `GREPTILE_FORCE=1`
  re-reviews, and an operational failure is never cached.

- Clock keeping leads the drift. While the inverter's clock keeps
  drifting the same way, each correction sets it further the other way
  (half the tolerance, then three quarters, and so on, up to the
  tolerance less a second), so it crosses the whole band before the
  next correction: up to half as many clock writes, and never further
  off than the tolerance. A correction the other way starts again.
- Clock corrections are timed to land on a whole second, and decided on
  the sub-second clock estimate, so a tolerance of a few seconds holds.
  The Clock keeping check says how far the last write landed from its
  aim.
- A schedule save's activity row says what changed: the master switch
  and each group's fields, old → new ("schedule push: G1 min SoC 10% →
  7%"), instead of only the registers it wrote. The diff is against the
  table the store knew before the write; with no table read yet there is
  nothing to diff against, and the row keeps the register-level summary.

### Fixed

- A correct clock could still be corrected during a repeated
  daylight-saving hour, and the run of corrections restarted the wrong
  way, when the sub-second estimate resolved the ambiguous wall time to
  the wrong occurrence, an hour off: an estimate that disagrees with the
  reading by a minute or more is now rejected in favour of the reading.
- A clock correction whose every retry met a busy poll still consumed
  the hour between automatic writes, leaving the inverter drifted for an
  hour: nothing reached the wire, so the gap is no longer consumed and
  the next tick tries again.
- POST /clock/set behind a poll read failed with a command-in-flight
  error instead of waiting for the slot: the handler now rebuilds the
  wall time from a fresh now and retries until the gateway is free.
- A clock correction whose echo was lost could still have reached the
  inverter: the landing check then measured the new setting against the
  previous write's aim and reported a landing error that never happened.
  A failed correction now clears the pending aim and the landing paired
  with it.
- A clock a whole minute out could be corrected inside its tolerance
  during a repeated daylight-saving hour: the sub-second estimate
  sometimes resolves the ambiguous wall time to the wrong occurrence, an
  hour off, and only the in-step verdict checked it against the reading.
  The reading is now checked against every use of the estimate.
- The Clock keeping check hid how a clock correction landed: it compared
  the planned landing time with the later echo that stamped the event,
  so a normal round trip never showed the measurement. A landing is now
  kept against its own write, and always reported.
- A clock correction planned across a daylight-saving change wrote the
  wrong wall time — an hour off — when the lead crossed the change: the
  target is now added to the wall time at the landing, not to the
  instant.
- With a 60 s tolerance, a whole-second reading exactly a minute off
  could trip a correction while the sub-second estimate still had the
  clock inside the tolerance: every correction now waits until the clock
  is certainly past it, drift readings included.
- A clock write sent while the gateway was mid-poll was queued behind
  the poll and landed seconds late — outside the tolerance it was aimed
  within, and held there for the hour between automatic writes: the
  gateway now refuses a clock write behind a poll, and the syncer
  re-aims and retries on a free slot.
- An installer deleting a firmware file the moment it was saved could
  get a spurious "still downloading" conflict: the store counted the
  download as running until just after it announced the save. The end
  of a download and its saved state are now recorded together, so a
  file is deletable the moment it is saved.
- The Clock keeping panel's Save and "Back to the default" buttons in
  Setup did nothing: their clicks never reached the handler. The
  tolerance can now be changed.
- Saving the schedule changed the page until the next reload: the
  confirmation read-back omits the read-only fields the page renders
  from (which group is the all-day default, each window's import and
  export limit), so the default group's card vanished and its group
  showed up as an ordinary window. The read-back is now merged into the
  stored schedule instead of replacing it, and the page stays whole
  after a save.
- The Activity page kept showing the list it fetched before a command
  ran: the row a save or any other command wrote only appeared after a
  full page reload. The list is now refetched when a command has
  completed since the last visit.

## [v0.7.4] - 2026-12-13

### Fixed

- A connection to the inverter port that was not the inverter (a port
  probe, say) no longer takes over the inverter's session. Before, the
  app showed the inverter offline, with no live values, until the
  inverter reconnected, which could take hours (DEF-011).

## [v0.7.3] - 2026-12-09

### Changed

- Dashboard: the battery's state of charge comes before the power-flow
  diagram on a phone and in the wide two-column view, and the
  instant / 5 min / 30 min choice and the "updated … ago" line sit under
  the diagram they apply to.
- The power-flow diagram's boxes no longer carry the small coloured key
  line beside their labels; the history charts' legends keep theirs.

## [v0.7.2] - 2026-12-06

### Fixed

- The gate could read its own routing rule as missing: now and then
  (more often on a busy machine or with many routing rules) a second
  `up` failed with "File exists", leaving `foxess-gate.service` failed,
  and the 5-minute check reported a false rule loss. The installer's
  Docker and firewall checks could misread their output the same way.

## [v0.7.1] - 2026-12-06

### Changed

- INSTALL.md: pointing the inverter at the gateway offers the router's
  DHCP reservation first, and says to check the dongle's model and
  manual for its default password before logging in (wrong passwords
  can lock you out until the inverter system is power-cycled).

## [v0.7.0] - 2026-12-04

### Added

- The automatic clock keeping says what it does. Each correction, a
  failed one and each hold (with its reason) is in the journal and in
  Activity (source "Clock keeping", API `clock-sync`; a hold has the
  action `hold`). A new check, "Clock keeping" (`/readyz`, Setup), warns
  while corrections are held or the last one failed, and otherwise shows
  the last correction.

- The inverter's clock is measured to a fraction of a second. Its
  clock shows whole seconds, so each 5-minute read is timed to land
  where the inverter's second is expected to turn over, and its answer
  halves the uncertainty: about ±0.08 s after half an hour, a few
  hundredths of a second after two hours. The drift rate follows once
  the readings span a few hours. System → Site shows it under
  "Inverter clock, measured"; API: `GET /api/v1/config`
  `inverter_clock`. The clock is now read on its own timer rather than
  with the settings (the same number of reads). Corrections still act
  on whole seconds.

- Firmware files are kept. When the cloud asks the inverter to update
  its firmware, foxess-local downloads the file from the task's address
  at once, whether the task was blocked or passed (the address dies
  with the task, about 30 minutes later). It keeps the file once its
  size and CRC match the task, and retries a failed download within
  that time. A file the cloud asks for again is not downloaded twice.
  FoxESS cloud → Firmware files lists them (expert) with a download
  button; an installer can delete them. The notices "Firmware file
  saved" and "Firmware file not saved" (with the reason) say how it
  went. Files are kept until deleted, at most 256 MiB in all. The
  download goes to public HTTPS addresses only, never the LAN or this
  host. Nothing is sent to the inverter (D-035). API: `GET
  /api/v1/firmware`, `GET` and `DELETE /api/v1/firmware/{id}`.

### Changed

- Site, About this inverter, FoxESS cloud and Help lay their panels in
  up to two columns that each run top to bottom, so a short panel no
  longer leaves a gap beside a tall one. On a phone they are one
  column, as before.
- Activity describes each cloud message in plain words: what it tried
  to do ("Set the inverter's clock to 2026-12-02 06:42:34", "Read the
  mode schedule", "Reply to the inverter's connection handshake") and
  why it was allowed or blocked ("cloud forwarding is “telemetry
  only”, which lets the cloud read the inverter but never change it").
  The register-level text stays below it. API: `GET /api/v1/audit`
  cloud entries carry `operation` (kind, target, decoded value) and
  `policy`.

### Fixed

- The inverter's clock is kept again. The write-safety checks never
  read the inverter's clock, so the clock feature stayed "pending" and
  every clock write was refused as "device not identified yet": the
  automatic correction, Setup's "Set the inverter's clock" and `POST
  /api/v1/clock/set`. With the cloud's own clock writes blocked outside
  `full` mode, the clock drifted (52 s fast on one site).
- The automatic clock correction runs under the service's sandbox. It
  writes only from a synchronised clock on this machine, and it asked
  the kernel, which the sandbox (`ProtectClock=yes`) does not allow:
  every correction was held, with nothing in the journal or Activity to
  say so. It now reads systemd-timesyncd's mark of a synchronised clock
  first, and a hold names what it could not read.
- The inverter's clock is set when it is 5 s or more off (it was 1
  minute), as the FoxESS cloud kept it. An installer can change this
  under System → Site → Clock keeping (2–60 s; setting
  `site.clock_tolerance_s`, config `[site] clock_tolerance_s`).
- A schedule window runs through its end minute, as the inverter does:
  12:00–12:29 covers 12:29, and 00:00–23:59 is all day. Before, "Running
  now" (`active_mode`) showed the default mode during each window's last
  minute while the inverter was still force charging, and the battery
  forecast ended a force discharge a minute early. A schedule override
  now ends on time (until 15:30 writes 15:00–15:29, not 15:00–15:30,
  which ran a minute longer) and needs a window of two minutes or more.
  Two windows that share a minute (12:00–12:30 and 12:30–13:00) are
  refused as overlapping; the inverter would run both at 12:30.
- A cloud read of input registers (fn04, e.g. 10110 ×28) shows in
  Activity as "read (addr=10110 x28)", not "mbread".

## [v0.6.0] - 2026-12-01

### Added

- A `full-read-only` token role: it reads everything an installer can
  (the raw message log, the cloud's decisions in the audit, the token
  list, notification targets, register reads, the device scan, problem
  reports) and changes nothing; every write answers 403. For an
  assistant or a support session. Create one under System → Access or
  with `foxess-local tokens create -role full-read-only`. `GET /setup`
  gains `writable`, and the setup wizard is not offered to a token that
  cannot finish it.

- The write budget's size and pace are settings (Inverter → Write
  budget, expert; `writes.burst` and `writes.recharge_per_hour`, also
  `[writes] burst` / `recharge_per_hour` in the config file). They apply
  at once. The same panel shows what each setting has left and when the
  next write comes back. An expert can refill every setting's budget
  with "Reset the budget" (`POST /api/v1/write-budget/reset`), which is
  recorded in the change log.

- A schedule window can have its own export limit, in any work mode,
  self-use included (Schedule → a window → Export limit; the API's
  `export_limit_w`). VPPs such as Amber use it to stop exports while
  feed-in prices are negative, without changing the inverter's export
  limit. An automation's override can now be a self-use window with an
  export limit (`mode: self-use`, `export_limit_w`). The limit goes back
  to none when the override ends. Not yet confirmed on a KH10: test it
  at midday before relying on it.

- A choice of what the battery's state of charge shows (System → Site,
  expert; `battery.soc_estimate`, also `[battery] soc_estimate` in the
  config file). The battery sends its own figure about every 5 minutes,
  and now and then corrects it by several percent at once: on one KH10
  by 13 % when a force charge or discharge stopped.
  - `follow` (the default, as before): each figure as it comes, as the
    cloud shows it.
  - `ease`: a corrected figure is reached gradually, two thirds of the
    way in 10 minutes, instead of in one step.
  - `full`: the energy in and out is counted from the battery's first
    figure, and its figure is taken again only when it reports 100 %.
    A restart continues the count.

  `tools/socreplay -mode` replays a database in each mode.
- The battery's full charges are recorded, for its health over months:
  `GET /api/v1/battery/full-charges` lists each time the battery's own
  SoC reached 100 %, with the charge it says it holds (its remaining
  charge figure) at the first and last reading at 100 % (the battery
  balances its cells meanwhile) and how much went in. A schema change
  (v16): an older version cannot open the database afterwards.

- `examples/aemo-spike` can push its metrics (the dispatch price, the
  SoC it saw, its override and decisions, failures) to an OpenTelemetry
  collector over OTLP/HTTP, for Grafana via Mimir or Prometheus. It is
  off unless `OTEL_EXPORTER_OTLP_ENDPOINT` or `-otlp` is set.
  foxess-local is not involved.
- AC-coupled solar on a second CT (issue #2). The KH's meter-2 reading
  (31051:31052, the cloud's "Gen Load") is `power.meter2_w` in the API
  (negative = into the site), a `meter2` series and `meter2_gen_wh`
  total in `/history`, and a `meter2` flow in `/metrics`. The dashboard
  draws it above the inverter's AC side, joining the line to the
  switchboard. History shows it as its own chart. Name what it measures
  under System → Site (`site.meter2_label`: AC-coupled solar,
  generator, or your own words).
- `/state` says which optional sources the site has (`present.pv`,
  `present.meter2`). The dashboard and history leave out DC solar on a
  site without PV strings, and meter 2 on a site without a second CT.
- A cloud message that is not delivered to the inverter (held in `full`,
  denied in `telemetry_only`) is now logged to the journal and recorded
  as a `cloud-drop` event, once per reason per connection. The event
  outlives the raw message log and is included in problem reports.
  In `full`, a hold logs at warning level.
- The diagnostic bundle's manifest states how long messages are kept
  (`frames_kept_hours`), and the Help page says to report a problem
  within that time.

### Changed

- The write budget is a token bucket. Each setting may make up to
  `writes.burst` real writes back to back (default 10), and gets one
  back every hour / `writes.recharge_per_hour` (default 10 an hour: one
  every 6 minutes). Before, it allowed 10 per rolling hour and a spent
  budget came back all at once. `[writes] per_hour` still sets both.
  `state.write_budget` gains `recharge_s`. Its `next_free_at` is when
  the next write comes back, and `window_s` is an empty budget's time to
  full.

- When the cloud asks the inverter to update its firmware, the notice
  (Activity → Notices, ntfy, webhook) now ends with the download
  address: `Download: <url>`. In the web UI it is a link. The cloud's
  task URL dies with the task (about 30 minutes), so the file must be
  grabbed soon after the request. The address was kept out of the
  notice before; it is a CDN file tied to the owner's account, so only
  enable notification targets you trust with it.

- The Help page's period choices follow the message retention
  (`retention.raw_hours`, 72 h by default). The diagnostic bundle no
  longer offers a period longer than the messages are kept. A problem
  report still offers the last week, because its events reach that far,
  and the label says its messages stop at the retention.

### Fixed

- The SoC estimate's `full` mode no longer drifts several percent from
  the battery over a day without a full charge. It counted the
  inverter's battery-power reading, which overstates a slow discharge
  and understates charging: on 2026-11-30 it ended 7.25 % below the
  battery's own figure. Where the battery's snapshot carries its charge
  counters (the KH10), `full` now counts the charge the battery itself
  measured between snapshots (the largest gap that day: 2.25 %); the
  battery-power reading only fills in the ~5 minutes between them. It
  still ignores the battery's sudden SoC corrections. The percent per
  counter step is learnt from the battery's own SoC.

- The Home figure no longer reads up to a few hundred watts more than
  the inverter's output plus the grid (issue #3). With little or no
  solar (evenings, nights, a force discharge) the inverter's own
  household-load register reads 100–360 W high, while its AC output
  still matches its voltage × current. The household load (`load_w`, the
  dashboard, history, Home Assistant, `/metrics`) is now that measured
  balance: AC output + grid − meter 2. The register stays in `/state`
  as `load_register_w`. History recorded before the upgrade keeps the
  old figure, so night-time load energy drops by up to ~0.1–0.4 kWh per
  hour from the upgrade on.

- Every schedule save since v0.6.0-rc.10 failed with "no response from
  the inverter within 10s" when a window had its own export limit. The
  save sent all its register reads at once, 14 with the extra one for
  the window's limit, and the inverter dropped one (13 had worked).
  Reads now go out one at a time, each after the previous one is
  answered, as writes already did. A schedule override is fixed too.

- The dashboard's power-flow diagram hid its arrows on any line reading
  below 30 W (e.g. a grid line at 5 W). The arrow is now drawn in the
  flow's direction whenever the reading is non-zero; the line stays thin
  and the caption stays "balanced" / "idle" until the threshold.
- A force discharge Amber starts through the FoxESS cloud is shown as a
  force discharge ("Force discharge (VPP)"), not as self-use. Amber
  writes schedule work mode 9, which is outside FoxESS's documented
  modes. Saving the schedule, or an automation's override, while
  Amber's window runs now keeps it. Before, it was rewritten as
  self-use, which ended Amber's discharge. foxess-local does not set
  mode 9 itself. The battery forecast counts the window as a discharge.
- The device check's power balance counts the second CT. On a site
  with AC-coupled solar it failed while that solar generated, and the
  live values dropped to unknown.
- The diagnostic bundle no longer gives the real date away: the clock
  in a message's header (the cloud's handshake replies carry one) is
  shifted with the dates.
- Problem reports replace LAN addresses in event details and in the
  description with placeholders (`lan-1`, …). Public addresses such as
  the cloud's are kept.
- Problem reports keep network errors intact: "connection reset by
  peer" no longer reads "connection reset by a token".
- Stopping the service no longer panics ("store: RecordChunk after
  Close") when the drain force-closes the inverter's session and its
  capture finishes after the database closed. That capture is dropped
  and logged instead.
- Switching back to the web UI's tab no longer flashes "reconnecting…"
  while the live feed resumes. A connection problem shows once it has
  lasted 3 seconds; time spent in the background does not count.
- The Updates page says why it cannot show the update state: a token
  the service rejects leads to the sign-in page ("the token was
  rejected"), and without a token it asks you to sign in. Settings and
  inverter quirks handle a rejected token the same way.
- On a phone the dashboard's power-flow diagram no longer has wide
  empty bands above, between and below its rows, so the battery's state
  of charge moves about 110 px up the screen.

## [v0.5.0] - 2026-11-25

### Added

- A schedule override's start and end are notified (webhook / ntfy, at
  info: ntfy's default priority), naming the holder, the mode, the
  power, the window and the cut-off SoC, and for the end, why it ended.
  The `examples/aemo-spike` automation no longer sends its own
  start/end notices: only a short "Price spike" one with the price when
  it starts a discharge (and a refusal, as before).

- The UI language can be chosen from the header: a globe icon shows the
  current language, the switcher changes it — on every page and for
  every visitor, including the tokenless dashboard (the System → Site
  language panel is replaced by it). Until a language is picked on a
  device, the page follows the request's Accept-Language.

### Fixed

- The Inverter page's "Running now" panel now updates live when the
  schedule changes — an override set, ended or expired, a schedule
  edit — not only when the running mode changes at a minute boundary.
- Multi-write commands (notably the schedule push) are paced on the
  inverter's echoes: one write in flight at a time, the next sent only
  after the previous one is confirmed. The old burst could overflow the
  KH10's write pipeline, which silently drops the overflow — a schedule
  push could lose its tail while reporting success.
- A browser no longer keeps running an older release's UI after an
  update. Assets kept one URL across releases, and a browser may reuse a
  cached file without asking (back/forward, a restored or discarded
  tab), so a page could show an old dashboard from a new service. The
  shell now names every asset under a tag of the UI's content (a new
  release is new URLs, cached for good), and the page compares its tag
  with the service's on load, on reconnect and when shown again, and
  reloads when they differ.
- "Running now" (and every other live change) no longer goes stale in
  a tab that was in the background. The browser pauses the live feed
  while a tab is hidden and resumes it from the last event id it saw;
  snapshots carried no id, so a page that had seen only snapshots
  resumed with none, and the change published meanwhile (a schedule
  window starting) was lost. Each snapshot now carries the id of the
  last change sent to that client.
- The power-flow diagram's arrows sit in the middle of the visible part
  of each line, not at a fixed point that the boxes could push off
  centre.
- A paced schedule push counts as one schedule write against the write
  budget again, not one per frame: since the pacing (v0.5.0-rc.2) each
  push spent 13, so one edit used up the default budget of 10 and
  refused every schedule write and override for the next hour.
- The in-flight timeout runs from the inverter's last response rather
  than from command start, so a steady paced push is not timed out
  mid-flight; a silent inverter still fails the command.
- Failed and expired commands record the gateway's failure detail in
  the command audit row, not only in the HTTP response.

### Changed

- The power-flow diagram (Home and the Inverter page) draws the inverter
  as its two sides: solar and the battery meet its DC side (straight
  down, as the grid and the home meet the switchboard), the switchboard
  and the backup port hang off its AC side, and the conversion sits
  between them, with its loss: arrows either side of the inverter
  symbol show which way it converts (DC → AC or AC → DC). On a phone
  the diagram is taller, so its rows stand apart; each row's boxes line
  up.

## [v0.4.1] - 2026-11-22

### Changed

- The low-battery forecast (`battery-forecast-low`) is not sent while
  an enabled force-charge window will run before the expected breach.
  It follows if the window is disabled or passes without lifting the
  charge.
- The low-battery forecast's times name their time zone: the site's
  (Setup → Time zone), or UTC until one is chosen ("by about 13:40
  AEDT").
- The power-flow diagram puts the grid, the switchboard and the home on
  one vertical line and moves the inverter left, so the "switchboard"
  label is no longer partly hidden on a phone.
- "Running now" says when a schedule window ends instead of naming its
  group, and for a force discharge or force charge the SoC it stops at:
  "Force discharge · until 20:00, down to 50 %".
- The dashboard's state of charge moves smoothly between readings: it is
  carried forward at the rate the battery's power gives, for up to 6 s,
  and it never steps back while the battery keeps going the same way.
- The live feed (`GET /api/v1/events`) no longer replays missed
  snapshots: a snapshot only says what the values are now. A reconnect
  replays the missed configuration, connection and system events, then
  sends the latest snapshot, which a fresh connection now also gets at
  once. Snapshots carry no `id`, and dropping them for a slow client is
  not reported as a `gap`. The replay window (1024 events) now covers
  days instead of about 85 minutes.

### Fixed

- The wide dashboard no longer shows a scrollbar when everything fits:
  the history panel stopped growing past its last chart, and the page
  no longer sits 8 px lower than the window.
- "Running now" changes when a schedule window starts or ends. It used
  to keep showing the previous mode until the page was reloaded. The
  live feed sends a `config` event with `changed: [active-mode]` at the
  change.
- The Schedule page lists a group that is off but comes before an
  enabled one, as "off · free for an override". The inverter runs the
  first enabled group by number, so such a group is where an
  automation's override goes; the page hid it like an unused group.
- Coming back to the web UI after a while no longer replays the missed
  readings on the dashboard at speed.

## [v0.4.0] - 2026-11-21

### Added

- Schedule override for automations (`PUT /api/v1/schedule/override`): a
  force discharge or force charge from now until a given time, with a
  cut-off SoC that the inverter enforces. foxess-local puts the window
  in a free schedule group without moving yours, and clears it again
  when it ends, when it is cancelled, or after a restart. The token that
  started it renews it by asking again with a later end; if the
  automation stops, the override lapses. "Running now" shows who holds
  it and until when, with "End override now".
- Notices from automations (`POST /api/v1/notices`): a sidecar sends a
  notice with its own token, and it reaches your webhook and ntfy like
  foxess-local's own, labelled with the token's name. At most 20 an hour
  per token.
- Activity → Notices lists every notice from the last 30 days, from
  foxess-local and from automations, whether or not a notification
  target is set (`GET /api/v1/notices`). The database schema is now v14.
- `examples/aemo-spike`: an example sidecar that force-discharges while
  the NEM's dispatch price for your region is high, and tells you
  through notices. It is a starting point for your own automations,
  small enough for an OpenStick.

### Fixed

- Cloud forwarding `full` works again. Since 2026-11-20 08:08 UTC it
  held the cloud's replies to the inverter's registration, so the
  inverter never finished connecting and sent no data until you switched
  back. A byte in those replies is a clock, and it ticked over from `6a`
  to `6b` that morning; foxess-local had taken it for a constant. `off`
  mode had the same fault: its commands went out without the session's
  clock bytes. foxess-local's own replies now carry the clock as the
  cloud's do.
- Activity → Messages and `GET /api/v1/messages` show each frame's
  header (its device bytes and function byte), not only its payload.
- Opening another page in the web UI starts at its top. It kept the
  previous page's scroll position, so after scrolling down Activity, the
  Inverter page opened part-way down.
- "Running now" (Home and the Inverter page) names the schedule's
  default group as the default mode, instead of its 00:00–23:59 window.
- The low-battery forecast no longer warns about a scheduled force
  discharge as if it ran on forever. During one, it takes the measured
  discharge rate until the discharge is expected to end — the window's
  end or its cut-off SoC, whichever comes first — and the house's recent
  usage (its load less solar) from there. It has a forecast within a
  minute of a session starting. After a session, its readings are left
  out of the forecast.

## [v0.3.0] - 2026-11-20

### Added

- The state of charge between the inverter's whole-percent readings,
  estimated from the battery power. The dashboard shows it with two
  decimals; the API has it as
  `battery.soc_estimate_pct` beside `soc_pct` (in `/state` and the live
  events), and `/metrics` as `foxess_battery_soc_estimate_percent`. It
  needs the battery capacity.
- The battery's measured capacity: the energy between whole-percent
  steps, learnt separately for charging and discharging and kept across
  restarts. It corrects the estimate for a pack that has lost health or
  a capacity set wrong, and is in `/state` (`battery.measured_capacity`)
  and `/metrics`.
- The SoC estimate follows the battery's own SoC. The battery reports
  its state of charge to 0.1 % about every 5 minutes, and the estimate
  starts again from each report. Without those reports it follows the
  inverter's whole-percent reading, which trails the battery by up to a
  percent. Measured on a KH10, the estimate was within 0.04 % of the
  battery's figure at the median and 0.14 % at the 95th percentile.
- History: the SoC estimate is stored with each reading. The State of
  charge chart draws it, with the inverter's whole-percent reading
  dashed beside it; `GET /api/v1/history` has it as `soc_est`, and the
  data table and exports as "SoC estimate". Readings stored before this
  version have none.

### Changed

- The web UI's pages are grouped by what you come to do. **Inverter**
  (was Control) holds the inverter's settings, with links to **About
  this inverter** (was More → Device) and its quirks. **Activity** shows
  the change log and, one tap away, the raw messages (was More → Frame
  messages). **System** (was More) is a hub: FoxESS cloud,
  Notifications (now with the battery alerts, which were under Tuning),
  Access (tokens and visitor access), Updates, Site (time zone, clock,
  language), Storage, Help (report a problem, the diagnostic bundle,
  the API description) and Setup. Settings is split across these.
  Old links still open the right page.
- The foxesslocal name in the header goes to Home; on wide screens the
  separate Home tab is gone (phones keep it in the bottom bar). The
  cloud badge opens System → FoxESS cloud, the update badge System →
  Updates.
- Each setting has one home, and Setup walks through the same panels:
  the time zone, inverter clock and battery capacity are under System →
  Site, visitor access under System → Access, cloud forwarding under
  System → FoxESS cloud (the wizard's own "Nothing / Readings only /
  Everything" wording is gone; it uses Off / Telemetry only / Full like
  the rest). Until setup is marked done, System shows "Finish setting
  up" first, with what is still to do.
- Home says what the inverter is running now and why (a schedule group
  and its window, or the base work mode), linked to the schedule.

### Fixed

- Pages load faster, especially through a reverse proxy or over a slow
  link. The page files are sent compressed (the app's script shrinks
  from 175 KB to 53 KB), a repeat visit re-downloads only what changed,
  and the two modules the app needs are fetched alongside it rather than
  after it.
- The dashboard no longer jumps as it loads. A scrollbar appearing when
  the history filled in narrowed the page, which shrank the flow diagram
  and moved everything below it.
- Inverter page on a wide screen: the page uses the width. The diagram
  stays on the left; the work mode, the limits (their groups side by
  side) and the links fill the right, so the whole page fits a
  1080-pixel-high screen.
- Dashboard: the two-column layout (the live view beside the history)
  is used only when the whole live view fits the window's height. On a
  wide but short window the bottom of the live view was cut off; it now
  stays one column there, and switches as the window is resized.
- The web UI rides out a restart. A page loaded while foxess-local was
  restarting (after an update, say) signed you out, even with "keep me
  signed in"; it now keeps the stored token and tries again until the
  service answers. Only a rejected token still signs you out.
- After an update, an open page reloads into the new version by itself
  once the service is back, so it no longer runs the old version's
  pages. With an unsaved edit it waits until that is saved or
  discarded.
- Schedule: a window in groups 4–8 shows its grid import and export
  limits and whether it uses solar. Only groups 1–3 were read, so a
  default (remaining-time) window that the cloud placed in group 4
  showed none of them.
- The "battery running low" forecast works on a slow discharge. It fits
  the estimated state of charge: whole-percent readings at about 1 %/h
  never warned, or warned early from a single step.
- History charts: a legend entry's line sample no longer wraps away from
  its name on narrow screens.
- Settings written from foxess-local reach the inverter. Every write
  (work mode, limits, the schedule, the backup-port mode, the clock) was
  sent with the frame header of a read, and the inverter ignored it
  without an answer, so the change was reported as unconfirmed. Writes
  now carry the header the FoxESS cloud uses.
- Control → Backup (EPS) port: choosing the other mode works. Clicking a
  mode asked to switch to the current one, and confirming did nothing.

## [v0.2.0] - 2026-11-19

### Added
- A site time zone, and foxess-local keeps the inverter's clock. Setup
  asks where the inverter is (`site.time_zone`, or `[site] time_zone`):
  the inverter's clock and schedule follow that zone, never the zone of
  the machine foxess-local runs on, so a gateway on UTC works. The
  FoxESS cloud used to set the inverter's clock; with its writes blocked
  the clock drifted and would have missed daylight saving. foxess-local
  now corrects drift and daylight-saving changes by itself, from an
  NTP-synchronised clock, at most hourly and audited; a larger
  difference waits for you (Setup offers to set the clock,
  `POST /api/v1/clock/set`). A zone the inverter's clock disagrees with
  needs confirming.
- Cloud firmware updates are visible. When the cloud asks the inverter
  to update a firmware component (master, slave, manager or the
  datalogger), Frame messages shows a "Firmware update task" with the
  component, file, size, CRC and download address (expert and
  installer); Activity names the file and component instead of "other";
  and a notification says what was requested and whether it was blocked
  (outside a maintenance window) or passed. The notification and
  Activity leave out the download address, which is tied to your
  account.
- OpenStick provisioning (`provision-openstick.sh`, in every release):
  turns a UZ801-class MSM8916 4G USB stick running the OpenStick Debian
  image into the inverter's gateway, then installs foxess-local.
  Idempotent (`--check` reports only). It builds the TPROXY modules the
  stick's kernel lacks from pinned kernel.org source, pins the package
  sources to the installed Debian release, adds zram swap, caps the
  journal, turns Wi-Fi power saving off, and warns about the image's
  default password (`--ssh-keys-only`). INSTALL.md: "On an OpenStick".
- A write delay for fragile storage (SD cards, eMMC: OpenStick-class
  boards). New readings wait in memory and are written in fewer, larger
  batches, every 60 s by default (`[store] write_delay_s`, 0–900;
  also under More → Settings → Tuning, expert).
  - A power cut loses at most what was waiting.
  - Commands and setting changes are written at once, a clean stop
    writes everything, and History and Messages are never behind.
- Battery alerts (`battery-low`, `battery-forecast-low`): a notice
  when the charge is at or below the alert level (20 % by default), and
  when a line fitted to the last 30 minutes says, with 95 % confidence,
  that it will be there within 2 hours. All four knobs are in
  `[alerts]` and under Tuning (expert); a level of 0 turns them off.
- Expert tokens can change the tuning settings; the other settings
  still need an installer.
- Lifetime energy counters in `/state` and in every SSE snapshot
  (`energy`: grid export / import, PV, battery charge / discharge, load,
  inverter output, in kWh). They come from the inverter's own registers,
  read every 30 s, and never decrease; a real reset is announced with a
  `counter-reset` system event. For the foxess-control local backend and
  the Home Assistant Energy dashboard.
- The write budget is visible: `/state.write_budget` per setting
  (`limit`, `remaining`, `window_s`, `next_free_at`), and config events
  carry it. A refused write's 429 names the `setting` and
  `next_free_at`, with a `Retry-After` header. The limits are
  configurable (`[writes] per_hour`, `[writes.per_setting]`).
- `/config.time_zone_name`: the host's IANA time zone.
- Prereleases: `make tag PRE=1` tags `vX.Y.Z-rc.N`, and CI drafts it as
  a GitHub prerelease. Installations are offered prereleases only when
  an installer opts in, and an installation on a prerelease is offered
  the release that follows it.
- Update choices (installer, More → Settings → Updates, and `[update]`
  in the config file): how often to check (default a week; never is a
  choice), prereleases, and installing updates automatically — each new
  update tried once, never again after a rollback.

- A header badge when a newer version is available ("update ↑" on a
  phone), linked to Settings → Updates.
- `/update` carries `reason_code`, so a UI can translate why an update
  cannot be applied here.

- History: the Home chart draws the backup (EPS) port's share beside the
  whole household load (which includes it), when the range has any; the
  history table, CSV/JSON export and `/history` (`eps`) carry it too.
  History buckets keep it from now on (schema v12); older buckets get it
  from their raw samples while those are kept (30 days by default).

- Inverter quirks (More → Inverter quirks, `[quirks]` in the config
  file, `GET /quirks`): switches for reading behaviours seen in the
  field, off until reports show them on other installations. The first,
  `eps_dropouts`, shows the backup port on the dashboard as the median
  of its last 5 readings. Problem reports say which quirks were on.

### Changed
- The schedule's "active now" (`/state.active_mode`) and the app's own
  force-charge windows (`[scheduler]`) follow the inverter's clock (else
  the site time zone) instead of the host's zone; `active_mode` is null
  until either is known. `/config.inverter_clock_offset_s` is measured
  against the site time zone (null until one is chosen), and `/config`
  gains `site_time_zone`. A missing site zone does not make `/readyz`
  fail.
- Release checks run weekly by default (they were daily).
- Frame-level data needs the expert or installer role. The raw frame
  log (`GET /messages`, More → Frame messages) refuses read-only tokens
  and public access. Activity (`GET /audit`) shows them the operator
  actions only, without the cloud's individual messages, and says so
  (`cloud_hidden`).
- On a very wide screen (1400 px and up) the dashboard uses two columns:
  the header, live view and footer on the left, the energy history on
  the right with its own scrolling, so the live view stays in sight.
- The web UI in German, French, Italian, Spanish and Simplified Chinese.
  It follows the browser's language, with a picker under More →
  Settings → Language that is remembered on the device. Dates follow the
  chosen language. The translations are machine-made (one JSON file per
  language; corrections welcome). The API, logs and notifications stay
  English.
- `CHANGELOG.md`, and `make tag`. `make tag` picks the next version
  from the entries under Unreleased, dates them, commits and creates
  the tag. Each draft release's notes are its changelog section.

### Fixed
- Live data no longer stops for five minutes after one lost read. On a
  lossy link (an OpenStick on Wi-Fi) a lost version read during the
  5-minute model check threw away the inverter's identified layout, and
  live polling paused until the next check.
- The first install could leave the egress gate failed, or with every
  rule doubled: the installer starts the gate and its rule-loss check
  together, and the check re-applies a missing gate at the same moment.
  Gate changes now take a lock. Seen on an OpenStick; any slow machine
  could hit it.
- The web UI works behind a reverse proxy under a path prefix
  (`/foxess/`): it loaded its files and called the API at absolute
  paths. INSTALL.md has the nginx block.
- The dashboard's main-board load (household − backup port) never shows
  below 0, and the history's backup line never rises above the household
  line: the difference is measurement error (the grid meter's offset),
  not a load.
- The Update choices ran together on one line; the reason an update
  cannot be applied ("a source build: update by rebuilding") was not
  translated.
- The web UI did not load at all (a syntax error in the translated
  More page, unreleased). A test now checks every UI script as an ES
  module; `node --check` on a `.js` file had silently passed it.
- A write whose frame could not be sent no longer counts against the
  write budget.
- The API description now lists every problem code the API returns
  (a test keeps them in step), the 429 on every write endpoint, and the
  fields `/state.ts`, `/config.forward_mode` and the compatibility
  report's `layout` and `third_party`, which were returned but
  undocumented.
- Two garbled sentences on the Device page (the register scan's
  description).
- The release workflow uploads the release files by name. It used to
  upload everything in `dist/`, including the empty signature
  placeholder, which GitHub refused. That left the v0.1.1 draft with
  only `SHA256SUMS`, and its files had to be added by hand.

## [v0.1.1] - 2026-11-18

### Fixed
- Key IDs read as minisign prints them (`553C34FE26291351`). They were
  printed byte-reversed, in `verify-release` and in the "signed by
  another key" error.

### Changed
- `make sign` uses the key in the signing account (`SIGN_KEY`), and
  `make release` leaves a signature file that account can write.

## [v0.1.0] - 2026-11-18

### Added
- First public release:
  - local monitoring and control of FoxESS hybrid inverters (verified
    on the KH10), behind a default-deny egress gate;
  - a REST API, a web UI and an MCP endpoint;
  - notifications that survive restarts (webhook, ntfy), including a
    lost grid and a restart after a power cut;
  - maintenance windows, which can record their traffic;
  - cloud forwarding off, read-only or full;
  - signed, reproducible releases that upgrade themselves, with an
    automatic rollback.
