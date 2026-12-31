// @ts-check
import { $, API, CODE_TEXT, ROLES, S, apiFetch, applyRoleLocks, byId, esc, fmtTime, gate, problemOf, refreshUpdateBadge, setBusy, toast } from "./core.js";
import { METER2_TEXT, download, loadState, pageHead } from "./dashboard.js";
import { hooks } from "./hooks.js";
import { tr } from "./i18n.js";
import { bundlePeriods, reportPeriods } from "./periods.js";
import { knownSettings, loadCfg, loadSettings } from "./system.js";
import { fmtAgo, SOURCE_TEXT, accessPanel, capacityPanel, loadQuirks, loadSiteCtx, median, setupSave, stepHead, zonePanel } from "./shared.js";

// ---------- settings ----------

// tokensPanel: the access tokens (installer: list, create, revoke).
async function tokensPanel() {
  let tokens = null;
  let denied = null;
  const r = await apiFetch("/config/tokens");
  if (r.status === 401 && S.token) { gate(tr("the token was rejected — sign in again")); return null; }
  if (r.ok) tokens = await r.json();
  else denied = await problemOf(r);
  const body = tokens ? `
    <ul class="list compact">${(tokens.items ?? []).map((tk) => `
      <li class="item">
        <div class="item-main">
          <div class="item-title">${esc(tk.name)} <span class="chip">${esc(tk.role)}</span></div>
          <div class="item-meta muted small">${esc(tr("created {time}", { time: fmtTime(tk.created) }))} · ${esc(tr("last used {when}", { when: tk.last_used ? fmtAgo(tk.last_used) : tr("never") }))}</div>
        </div>
        <button type="button" class="ghost small-btn danger-text" data-cmd="token-revoke" data-name="${esc(tk.name)}" data-role="${esc(tk.role)}" data-confirm="tokenRevoke"
          hx-delete="${API}/config/tokens/${encodeURIComponent(tk.id)}" hx-swap="none">${esc(tr("Revoke"))}</button>
      </li>`).join("") || `<li class="empty muted">${esc(tr("No tokens."))}</li>`}</ul>
    <details class="sub">
      <summary>${esc(tr("Create a token"))}</summary>
      <form id="token-form" data-cmd="tokens" hx-post="${API}/config/tokens" hx-encoding="json" hx-swap="none">
        <div class="fields two">
          <label>${esc(tr("Name"))}<input type="text" name="name" required maxlength="64" pattern="[\\w.-]+" placeholder="${esc(tr("e.g. phone, home-assistant"))}"></label>
          <label>${esc(tr("Role"))}<select name="role">${ROLES.map((r) => `<option ${r === "standard" ? "selected" : ""}>${r}</option>`).join("")}</select></label>
        </div>
        <button type="submit" class="cmd" data-cmd="tokens">${esc(tr("Create"))}</button>
        <p class="muted small">${esc(tr("Read-only < standard (work mode, schedule) < expert (meter compensation, tuning) < installer (limits, cloud, tokens). Full-read-only sees everything an installer sees and changes nothing. The token is shown once."))}</p>
      </form>
    </details>`
    : `<p class="muted">${esc(denied?.code === "insufficient_role"
      ? tr("Token management needs the {need} role (yours: {have}).", { need: denied.required_role, have: denied.token_role })
      : denied?.status === 401 ? tr("Sign in with an installer token to manage tokens.")
      : tr("Cannot load the token list."))}</p>`;
  return `<article class="panel">
      <h3>${esc(tr("Access tokens"))}</h3>
      ${body}
    </article>`;
}

export async function renderAccess() {
  const ctx = await loadSiteCtx();
  const tokens = await tokensPanel();
  if (tokens === null) return null;
  return `
  ${pageHead(tr("Access"))}
  <section class="stack">
    ${accessPanel(ctx)}
    ${tokens}
  </section>`;
}

export async function renderNotifications() {
  const sets = await loadSettings();
  return `
  ${pageHead(tr("Notifications"))}
  <section class="stack">
    ${notifyPanel(sets)}
    ${tuningPanel(sets, ALERT_KEYS, tr("Battery alerts"), false)}
  </section>`;
}

export async function renderUpdates() {
  let upd = null;
  let status = 0; // the failed answer's status (0: no answer)
  try {
    const r = await apiFetch("/update");
    if (r.status === 401 && S.token) { gate(tr("the token was rejected — sign in again")); return ""; }
    if (r.ok) upd = await r.json();
    else status = r.status;
  } catch { /* the page says it cannot load */ }
  if (upd) refreshUpdateBadge(upd);
  const why = status === 401 ? tr("Sign in to see the update state.") : tr("Cannot load the update state.");
  return `
  ${pageHead(tr("Updates"))}
  <section class="stack">
    ${updatesPanel(upd) || `<p class="muted">${esc(why)}</p>`}
  </section>`;
}

export async function renderSite() {
  const [cfg, ctx] = await Promise.all([loadCfg(), loadSiteCtx()]);
  return `
  ${pageHead(tr("Site"))}
  <section class="stack-flow">
    ${zonePanel(ctx, cfg)}
    ${clockTolerancePanel(ctx)}
    ${capacityPanel(ctx)}
    ${socEstimatePanel(ctx)}
    ${meter2Panel(ctx)}
  </section>`;
}

// SOC_ESTIMATE_TEXT: the battery.soc_estimate modes, [title, what it
// does] (owner, 2026-11-29).
const SOC_ESTIMATE_TEXT = () => ({
  follow: [tr("Follow the battery"),
    tr("Show the battery's own figure as soon as it sends one (about every 5 minutes): what the FoxESS cloud shows. When the battery corrects itself, the figure jumps.")],
  ease: [tr("Ease to the battery's figure"),
    tr("Follow the battery, but move to a corrected figure gradually: two thirds of the way in 10 minutes.")],
  full: [tr("Trust the battery only when full"),
    tr("Count the energy in and out from the battery's first figure, and take its figure again only when it reports 100 %. Its corrections in between are not shown; on days without a full charge the count can drift.")],
});

// socEstimatePanel: what the state of charge shown makes of the
// battery's own figure (an expert setting).
function socEstimatePanel(ctx) {
  const cur = ctx.val("battery.soc_estimate") ?? "follow";
  const text = SOC_ESTIMATE_TEXT();
  const choice = (k) => `<label class="choice radio"><input type="radio" name="soc-estimate" value="${k}" ${k === cur ? "checked" : ""}>
      <span class="choice-title">${esc(text[k][0])}${k === cur ? ` <span class="chip">${esc(tr("current"))}</span>` : ""}</span><span class="choice-desc">${esc(text[k][1])}</span></label>`;
  return `<article class="panel">
    <h3>${esc(tr("Battery state of charge"))} <span class="chip muted">${esc(tr("expert"))}</span></h3>
    <p class="muted small">${esc(tr("The battery sends its own state of charge about every 5 minutes, and now and then corrects it by several percent at once, for example when a forced charge or discharge stops. Choose what the pages show."))}</p>
    <div class="choices">${["follow", "ease", "full"].map(choice).join("")}</div>
    <p class="muted small">${esc(tr("Currently {label} ({source}).", { label: text[cur]?.[0] ?? cur, source: SOURCE_TEXT[ctx.src("battery.soc_estimate")] ?? "" }))}</p>
    <div class="btn-row">
      <button type="button" class="cmd" data-action="setup-soc-estimate">${esc(tr("Save"))}</button>
      ${ctx.src("battery.soc_estimate") === "ui" ? `<button type="button" class="ghost" data-action="setup-soc-estimate-reset">${esc(tr("Back to the default"))}</button>` : ""}
    </div>
  </article>`;
}

// clockTolerancePanel: how far the inverter's clock may be off before
// foxesslocal sets it (site.clock_tolerance_s, an installer setting).
function clockTolerancePanel(ctx) {
  const cur = ctx.val("site.clock_tolerance_s") ?? 5;
  return `<article class="panel field-panel">
    ${stepHead(null, tr("Clock keeping"))}
    <p class="muted small">${esc(tr("foxesslocal corrects the inverter's clock when it is off by at least this much (at most once an hour, and only while this machine's clock is synchronised). While the clock keeps drifting the same way, each correction sets it further the other way, up to almost this much, so corrections are needed less often. The inverter runs its schedule on its clock. The FoxESS cloud set it to the second every few hours."))}</p>
    <label>${esc(tr("Tolerance (seconds)"))}<input type="number" id="setup-clock-tol" min="2" max="60" step="1" value="${esc(String(cur))}"></label>
    <p class="muted small">${esc(tr("Currently {n} s ({source}).", { n: cur, source: SOURCE_TEXT[ctx.src("site.clock_tolerance_s")] ?? "" }))}</p>
    <div class="btn-row">
      <button type="button" class="cmd" data-action="setup-clock-tol">${esc(tr("Save"))}</button>
      ${ctx.src("site.clock_tolerance_s") === "ui" ? `<button type="button" class="ghost" data-action="setup-clock-tol-reset">${esc(tr("Back to the default"))}</button>` : ""}
    </div>
  </article>`;
}

// meter2Panel: what the second CT (meter 2) measures — it names the
// reading on the dashboard and the history (issue #2).
function meter2Panel(ctx) {
  const cur = ctx.val("site.meter2_label") ?? "ac_solar";
  const own = METER2_TEXT[cur] ? "" : cur;
  const opt = (v, t) => `<option value="${v}" ${(own ? "own" : cur) === v ? "selected" : ""}>${esc(t)}</option>`;
  return `<article class="panel field-panel">
    ${stepHead(null, tr("Second CT (meter 2)"))}
    <p class="muted small">${esc(tr("Some sites have a second CT clamp on the inverter's meter: on AC-coupled solar (a separate solar inverter) or on a generator. The inverter counts it in the household load. Say what it measures, and the dashboard names it so; a site without one shows nothing."))}</p>
    <label>${esc(tr("It measures"))}<select id="setup-m2">${opt("ac_solar", METER2_TEXT.ac_solar)}${opt("generator", METER2_TEXT.generator)}${opt("own", tr("something else (name it)"))}</select></label>
    <label>${esc(tr("Name"))}<input type="text" id="setup-m2-own" maxlength="32" value="${esc(own)}" placeholder="${esc(tr("e.g. Shed solar"))}"></label>
    <p class="muted small">${esc(tr("Currently {label} ({source}).", { label: METER2_TEXT[cur] ?? cur, source: SOURCE_TEXT[ctx.src("site.meter2_label")] ?? "" }))}</p>
    <button type="button" class="cmd" data-action="setup-m2">${esc(tr("Save"))}</button>
  </article>`;
}

export async function renderStorage() {
  const cfg = await loadCfg();
  const sets = await loadSettings();
  return `
  ${pageHead(tr("Storage"))}
  <section class="stack">
    <article class="panel">
      <h3>${esc(tr("History"))}</h3>
      <dl class="kv">
        <div><dt>${esc(tr("Detailed history kept"))}</dt><dd>${cfg ? cfg.raw_hours + " h" : "—"}</dd></div>
        <div><dt>${esc(tr("Hourly history kept"))}</dt><dd>${cfg ? esc(tr("{n} days", { n: cfg.bucket_days })) : "—"}</dd></div>
      </dl>
    </article>
    ${tuningPanel(sets, STORAGE_KEYS, tr("Saving"), true)}
  </section>`;
}

// The diagnostics periods (hours) and their labels; periods.js decides
// which a retention allows.
const PERIOD_CHOICES = [6, 24, 72, 168];
const BUNDLE_PERIOD_LABELS = { 6: tr("last 6 hours"), 24: tr("last 24 hours"), 72: tr("last 3 days"), 168: tr("last 7 days") };
const REPORT_PERIOD_LABELS = { 6: tr("the last 6 hours"), 24: tr("the last 24 hours"), 72: tr("the last 3 days"), 168: tr("the last week") };

// periodOptions renders [hours, label] pairs; 24 h is preselected, or the
// longest when 24 h is not offered.
function periodOptions(pairs) {
  const pick = pairs.some(([h]) => h === 24) ? 24 : pairs.at(-1)?.[0];
  return pairs.map(([h, label]) => `<option value="${h}" ${h === pick ? "selected" : ""}>${esc(label)}</option>`).join("");
}

// retentionNote: how far back the bundle's messages reach (frames are
// kept retention.raw_hours after their connection closed; S.cfg).
function retentionNote() {
  const h = S.cfg?.raw_hours;
  return h ? `<p class="muted small">${esc(tr("Messages between the inverter and the cloud are kept for {hours} hours after each connection ends: an older period has its events but not its messages. Report a problem soon after it happens.", { hours: h }))}</p>` : "";
}

// deviceSummaryPanel: the de-identified device summary (installer).
function deviceSummaryPanel() {
  return `<article class="panel summary">
      <h3>${esc(tr("Device summary"))}</h3>
      <p class="small">${esc(tr("Download a de-identified device summary — recent messages and register readings, with serial numbers and dates removed — to help support your inverter model. For a problem, use Report a problem above instead: it also adds your description and the recent problem events. You can inspect it before sharing; nothing is uploaded."))}</p>
      <div class="fields two inline">
        <label>${esc(tr("Period"))}<select id="bundle-hours">${periodOptions(bundlePeriods(PERIOD_CHOICES, S.cfg?.raw_hours)
          .map((h) => [h, BUNDLE_PERIOD_LABELS[h] ?? tr("last {hours} hours", { hours: h })]))}</select></label>
        <button type="button" class="cmd" data-action="bundle-download">${esc(tr("Download device summary"))}</button>
      </div>
      <p class="muted small">${esc(tr("Installer role. Reporting a problem? Use Report a problem above — it adds your description and the app's checks."))}</p>
    </article>`;
}

// NOTIFY_KEYS: the notification targets (F2) — a secret: the API shows
// the URL to installers only ("(set)" to anyone else).
const NOTIFY_KEYS = [
  ["notify.webhook_url", tr("Webhook URL"), "http://homeassistant.local:8123/api/webhook/…",
    tr("A JSON POST per notice — e.g. a Home Assistant webhook trigger.")],
  ["notify.ntfy_url", tr("ntfy topic URL"), "https://ntfy.sh/your-hard-to-guess-topic",
    tr("A push to your phone through ntfy; pick a hard-to-guess topic.")],
];

// notifyPanel: where notices go (F2) — an installer edits and tests the
// targets; anyone else sees whether each is set.
function notifyPanel(sets) {
  if (!sets) return "";
  const item = (k) => sets.settings?.find((s) => s.key === k);
  const hidden = NOTIFY_KEYS.some(([k]) => item(k)?.value === "(set)");
  const fields = NOTIFY_KEYS.map(([k, label, ph, help]) => {
    const it = item(k);
    if (hidden) {
      return `<div><dt>${esc(label)}</dt><dd>${esc(it?.value ? tr("set") : tr("not set"))}</dd></div>`;
    }
    return `<label>${esc(label)}<input type="url" id="notify-${k.split(".")[1]}" value="${esc(it?.value ?? "")}"
      placeholder="${esc(ph)}" maxlength="2048" autocomplete="off"><span class="muted small">${esc(help)}${
      it?.source === "config" ? " " + esc(tr("Set in the config file; a value saved here wins.")) : ""}</span></label>`;
  }).join("");
  return `
    <article class="panel">
      <h3>${esc(tr("Where notices go"))}</h3>
      <p class="small">${esc(tr("Hear about a problem without this page open: the inverter offline for 10 minutes (and back), the gate losing its rules, a failed command or schedule, a write refused by the write budget, low disk, an upgrade rolled back, cloud-forwarding or maintenance-window changes, a lost grid, a restart after a power cut, and a low or falling battery (see Battery alerts below)."))}</p>
      ${hidden ? `<dl class="kv">${fields}</dl><p class="muted small">${esc(tr("Sign in with an installer token to change or test them."))}</p>`
        : `<div class="fields stacked-fields">${fields}</div>
      <div class="row-actions">
        <button type="button" class="cmd" data-action="notify-save">${esc(tr("Save"))}</button>
        <button type="button" class="ghost" data-action="notify-test">${esc(tr("Send a test"))}</button>
      </div>
      <p class="muted small">${esc(tr("Empty turns a target off. The URLs are kept from other users: only installers see them."))}</p>`}
    </article>`;
}

// ---------- the write budget (owner, 2026-12-01) ----------

// each budgeted setting's name (the API's feature names)
const WRITE_FEATURE_TEXT = {
  work_mode: tr("Work mode"), schedule: tr("Schedule"), power_limits: tr("Import / export limits"),
  current_limits: tr("Grid current limits"), meter_compensation: tr("Meter compensation"),
  battery_currents: tr("Battery currents"), power_limit: tr("Power limit"), port_limits: tr("Grid-port limits"),
  eps_mode: tr("EPS mode"), clock: tr("Inverter clock"),
};

// fmtEvery is a recharge interval in seconds, in words.
function fmtEvery(sec) {
  if (sec < 60) return tr("{n} seconds", { n: sec });
  if (sec < 3600) return tr("{n} minutes", { n: Math.round(sec / 60) });
  return tr("{n} hours", { n: Math.round(sec / 360) / 10 });
}

// refreshBudget reads the settings for the write budget panel already
// shown and redraws it, unless its fields are being changed.
export async function refreshBudget() {
  const before = JSON.stringify(knownSettings);
  await loadSettings();
  const box = byId("write-budget");
  if (!box) return;
  const inputs = [...box.querySelectorAll("input")];
  if (JSON.stringify(knownSettings) === before && inputs.length > 0) return;
  if (inputs.some((el) => el === document.activeElement || el.value !== el.dataset.orig)) return;
  box.outerHTML = writeBudgetPanel(S.state, knownSettings);
  const drawn = byId("write-budget");
  htmx.process(drawn);
  applyRoleLocks(drawn);
  setBusy(S.cmdBusy > 0);
}

// writeBudgetPanel: how many writes each setting has left, the burst and
// recharge knobs, and the reset (expert).
export function writeBudgetPanel(st, sets) {
  const wb = st.write_budget ?? {};
  const names = Object.keys(WRITE_FEATURE_TEXT).filter((k) => wb[k]);
  const anyB = names.length > 0;
  // only the settings that have spent writes get a row
  const spent = names.filter((k) => wb[k].remaining < wb[k].limit);
  const rows = spent.map((k) => {
    const b = wb[k];
    const next = b.next_free_at ? " · " + esc(tr("one more at {time}", { time: fmtTime(b.next_free_at) })) : "";
    return `<div><dt>${esc(WRITE_FEATURE_TEXT[k])}</dt><dd><span class="num">${esc(tr("{left} of {limit} left", { left: b.remaining, limit: b.limit }))}</span>${next}</dd></div>`;
  }).join("") + (spent.length < names.length
    ? `<div><dt>${esc(spent.length ? tr("Every other setting") : tr("Every setting"))}</dt><dd>${esc(tr("nothing spent"))}</dd></div>`
    : "");
  // the recharge most settings have (a per-setting override may differ)
  const counts = {};
  for (const k of names) counts[wb[k].recharge_s] = (counts[wb[k].recharge_s] ?? 0) + 1;
  const common = Object.keys(counts).sort((a, b) => counts[b] - counts[a])[0];
  const every = common ? fmtEvery(Number(common)) : "";
  const lead = anyB
    ? tr("Each change is stored in the inverter's memory, which wears out. Each setting may change up to its limit in a row; after that one more change is allowed every {every}. A change the inverter already holds costs nothing.", { every })
    : tr("Each change is stored in the inverter's memory, which wears out. There is no limit on changes now (a limit of 0).");
  return `<article class="panel" id="write-budget">
      <h3>${esc(tr("Write budget"))}</h3>
      <p class="muted small">${esc(lead)}</p>
      ${anyB ? `<dl class="kv">${rows}</dl>` : ""}
      ${sets ? `<h4>${esc(tr("Limits"))} <span class="chip muted">${esc(tr("expert"))}</span></h4>
      <div class="fields stacked-fields">${tuningFields(sets, WRITE_KEYS)}</div>` : ""}
      <div class="row-actions">
        ${sets ? `<button type="button" class="cmd" data-action="tuning-save">${esc(tr("Save"))}</button>` : ""}
        <button type="button" class="ghost" data-cmd="budget-reset" data-confirm="budgetReset" hx-post="${API}/write-budget/reset" hx-swap="none">${esc(tr("Reset the budget"))}</button>
      </div>
    </article>`;
}

// The write budget's knobs (expert): the burst and the recharge rate.
const WRITE_KEYS = [
  ["writes.burst", tr("Changes in a row"), "", 0, 1000, 1,
    tr("How many changes each setting may make back to back. 0 turns the limit off.")],
  ["writes.recharge_per_hour", tr("Recharge"), tr("per hour"), 1, 3600, 1,
    tr("How many changes per hour each setting gets back, one at a time.")],
];

// The adjustable knobs (owner, 2026-11-18): [key, label, unit, min, max,
// step, help]. Storage holds the expert one; Notifications the battery
// alerts.
const STORAGE_KEYS = [
  ["store.write_delay_s", tr("Write delay"), "s", 0, 900, 1,
    tr("How long new readings may wait in memory before they are saved. Longer is gentler on an SD card or eMMC; a power cut loses what waits. Commands and setting changes are always saved at once. 0 saves at once.")],
];
const ALERT_KEYS = [
  ["alerts.soc_threshold_pct", tr("Battery alert level"), "%", 0, 95, 1,
    tr("Notify when the battery is at or below this charge, or is forecast to reach it. 0 turns the battery alerts off.")],
  ["alerts.soc_horizon_min", tr("Forecast horizon"), "min", 10, 1440, 1,
    tr("How far ahead the forecast looks.")],
  ["alerts.soc_window_min", tr("Forecast window"), "min", 5, 240, 1,
    tr("How much recent history the forecast fits its line to.")],
  ["alerts.soc_p_value", tr("Forecast p-value"), "", 0.001, 0.5, 0.001,
    tr("How sure the forecast must be: 0.05 means 95 % confident. Smaller means fewer, later warnings.")],
];
const TUNING_KEYS = [...STORAGE_KEYS, ...ALERT_KEYS, ...WRITE_KEYS];

// tuningPanel: a set of knobs — anyone may look; saving needs an expert
// token (the API refuses otherwise, and the toast says so).
function tuningPanel(sets, keys, title, expert) {
  if (!sets) return "";
  const fields = tuningFields(sets, keys);
  return `
    <article class="panel">
      <h3>${esc(title)}${expert ? ` <span class="chip muted">${esc(tr("expert"))}</span>` : ""}</h3>
      <div class="fields stacked-fields">${fields}</div>
      <div class="row-actions">
        <button type="button" class="cmd" data-action="tuning-save">${esc(tr("Save"))}</button>
      </div>
    </article>`;
}

// tuningFields are the knobs' inputs (tuningSave reads them by id).
function tuningFields(sets, keys) {
  const item = (k) => sets.settings?.find((s) => s.key === k);
  return keys.map(([k, label, unit, min, max, step, help]) => {
    const it = item(k);
    return `<label>${esc(label)}${unit ? ` <span class="muted small">(${esc(unit)})</span>` : ""}
      <input type="number" id="tune-${k.replace(/\./g, "-")}" value="${esc(it?.value ?? "")}" data-orig="${esc(it?.value ?? "")}" min="${min}" max="${max}" step="${step}" inputmode="decimal">
      <span class="muted small">${esc(help)}${it?.source === "config" ? " " + esc(tr("Set in the config file; a value saved here wins.")) : ""}</span></label>`;
  }).join("");
}

// tuningSave stores the knobs that changed (empty = back to the file's
// or the default). Unchanged ones are not sent: saving them would pin
// today's default as a UI value.
export async function tuningSave() {
  const body = {};
  for (const [k] of TUNING_KEYS) {
    const el = byId("tune-" + k.replace(/\./g, "-"));
    if (!el) continue; // on another page
    const v = el.value.trim();
    if (v === el.dataset.orig) continue;
    body[k] = v === "" ? null : Number(v);
  }
  if (Object.keys(body).length === 0) { toast(tr("nothing changed")); return; }
  if (!(await setupSave("/settings", "PUT", body, tr("saved")))) return;
  await loadSettings(); // the Inverter page draws from it
  hooks.render();
}

// notifySave stores both targets ("" = off).
export async function notifySave() {
  const body = {};
  for (const [k] of NOTIFY_KEYS) body[k] = byId("notify-" + k.split(".")[1]).value.trim();
  if (await setupSave("/settings", "PUT", body, tr("notifications saved"))) hooks.render();
}

// notifyTest sends a test notice to each saved target and reports each.
export async function notifyTest() {
  const r = await apiFetch("/notify/test", { method: "POST" });
  if (!r.ok) {
    const p = await problemOf(r);
    toast(tr("no test sent"), "warn", p.detail ?? p.title);
    return;
  }
  const res = (await r.json()).results ?? [];
  const bad = res.filter((x) => x.error);
  if (bad.length === 0) toast(tr("test sent to {targets}", { targets: res.map((x) => x.target).join(", ") }));
  else toast(tr("test failed"), "err", bad.map((x) => `${x.target}: ${x.error}`).join("; "));
}

const UPDATE_INTERVALS = [[0, tr("Never")], [6, tr("Every 6 hours")], [24, tr("Daily")], [168, tr("Weekly")], [720, tr("Every 30 days")]];

// updatesPanel: the release check and the no-root self-upgrade (D-023).
export function updatesPanel(u) {
  if (!u) return "";
  const checked = esc(u.checked_at ? tr("checked {when}", { when: fmtAgo(u.checked_at) }) : tr("not checked yet"));
  let status;
  if (u.available) {
    status = `<p class="note ok">${esc(tr("{latest} is available (you have {current}).", { latest: u.latest, current: u.current }))}${u.latest_prerelease ? ` <span class="chip warn">${esc(tr("prerelease"))}</span>` : ""} ${u.url ? `<a href="${esc(u.url)}" target="_blank" rel="noopener">${esc(tr("Release notes"))}</a>` : ""}</p>
      ${u.can_apply
        ? `<button type="button" class="cmd" data-cmd="update-apply" data-confirm="updateApply" data-to="${esc(u.latest)}" hx-post="${API}/update/apply" hx-swap="none">${esc(tr("Update now"))}</button>`
        : `<p class="muted small">${esc(updateReason(u))}</p>`}`;
  } else if (u.latest) {
    status = `<p class="small">${esc(tr("Up to date (latest release {v}).", { v: u.latest }))}</p>`;
  } else {
    const why = u.checks_enabled ? tr("No release information yet.")
      : u.reason ? updateReason(u)
      : tr("Scheduled checks are off.");
    status = `<p class="muted small">${esc(why)}</p>`;
  }
  const rolled = u.rolled_back
    ? `<p class="note warn">${esc(tr("The update to {to} did not start correctly and was rolled back to {from}.", { to: u.rolled_back.to, from: u.rolled_back.from }))}
        <button type="button" class="ghost small-btn" data-cmd="update-dismiss" hx-delete="${API}/update/rolled-back" hx-swap="none">${esc(tr("Dismiss"))}</button></p>` : "";
  const pending = u.pending && u.pending.to === u.current
    ? `<p class="muted small">${esc(tr("Running the new version; it is kept once the inverter is back with fresh readings."))}</p>` : "";
  return `<article class="panel">
      <div class="card-head"><h3>${esc(tr("Updates"))}</h3><span class="chip">${esc(u.current)}</span></div>
      ${rolled}${status}${pending}
      <p class="muted small">${checked}${u.next_check_at ? " · " + esc(tr("next check {when}", { when: fmtTime(u.next_check_at) })) : ""}${u.error ? " · " + esc(tr("last check failed: {err}", { err: u.error })) : ""} ·
        <button type="button" class="linkbtn" data-cmd="update-check" hx-post="${API}/update/check" hx-swap="none">${esc(tr("check now"))}</button></p>
      ${updateChoices(u)}
      <p class="muted small">${esc(tr("Updates are signature-checked before they are installed, and the app restarts itself (installer role). If the new version fails to start, the previous one is restored automatically."))}</p>
    </article>`;
}

// updateReason: why an update cannot be applied here, translated by its
// code (the server's English text when the code is unknown).
export function updateReason(u) {
  switch (u.reason_code) {
    case "container": return tr("Running in a container: update by pulling the new image.");
    case "source_build": return tr("A source build ({v}): update by rebuilding.", { v: u.current });
    case "no_key": return tr("This build carries no release signing key.");
    case "no_repo": return tr("No release repository is configured.");
    case "unavailable": return tr("Self-upgrade is not available in this host.");
  }
  const r = u.reason ?? "";
  return r ? r.charAt(0).toUpperCase() + r.slice(1) + "." : "";
}

// updateChoices: the installer's update settings (saving needs an
// installer token; the API refuses otherwise and the toast says so).
function updateChoices(u) {
  const iv = u.check_interval_h ?? 168;
  const opts = UPDATE_INTERVALS.some(([h]) => h === iv) ? UPDATE_INTERVALS : [...UPDATE_INTERVALS, [iv, tr("Every {n} hours", { n: iv })]];
  return `<details class="sub update-choices">
      <summary>${esc(tr("Update choices"))}</summary>
      <label class="field">${esc(tr("Check for updates"))}<select id="upd-interval">
        ${opts.map(([h, l]) => `<option value="${h}" ${h === iv ? "selected" : ""}>${esc(l)}</option>`).join("")}
      </select></label>
      <label class="radio-row"><input type="checkbox" id="upd-pre" ${u.prerelease ? "checked" : ""}>
        <span>${esc(tr("Offer prereleases"))}<span class="desc muted small">${esc(tr("Test versions before a release. They may have bugs."))}</span></span></label>
      <label class="radio-row"><input type="checkbox" id="upd-auto" ${u.auto_apply ? "checked" : ""}>
        <span>${esc(tr("Install updates automatically"))}<span class="desc muted small">${esc(tr("Each new update is tried once, when a check finds it. If it fails to start, the previous version comes back and that update is not tried again."))}</span></span></label>
      <button type="button" class="cmd" data-action="update-choices">${esc(tr("Save"))}</button>
    </details>`;
}

// updateChoicesSave stores the three update settings.
export async function updateChoicesSave() {
  const body = {
    "update.check_interval_h": Number(byId("upd-interval").value),
    "update.prerelease": byId("upd-pre").checked,
    "update.auto_apply": byId("upd-auto").checked,
  };
  if (await setupSave("/settings", "PUT", body, tr("update choices saved"))) hooks.render();
}

// bundleDownload fetches the archive with the token header and saves it.
export async function bundleDownload() {
  const hours = byId("bundle-hours")?.value ?? "24";
  const resp = await apiFetch("/bundle?hours=" + encodeURIComponent(hours));
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${CODE_TEXT[p.code] ? CODE_TEXT[p.code](p) : (p.detail ?? p.title)}`, "error");
    return;
  }
  const name = await saveBlob(resp, "foxess-bundle.tar.gz");
  toast(tr("device summary saved: {name}", { name }));
}

// saveBlob saves a file response under its Content-Disposition name.
export async function saveBlob(resp, fallback) {
  const name = /filename="([^"]+)"/.exec(resp.headers.get("Content-Disposition") ?? "")?.[1] ?? fallback;
  const url = URL.createObjectURL(await resp.blob());
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
  return name;
}

// ---------- problem report (F8) ----------

export async function renderReport() {
  if (!(await loadState())) return null;
  await loadCfg();
  const id = S.state.identity ?? {};
  return `
  ${pageHead(tr("Help"))}
  <section class="stack-flow">
  <article class="panel report">
    <h3>${esc(tr("Report a problem"))}</h3>
    <p class="small">${esc(tr("Builds one file with your description and what this app knows about the problem, for the developers."))}</p>
    <form id="report-form" data-cmd="report">
      <label>${esc(tr("What went wrong?"))}<textarea id="report-desc" name="description" rows="6" maxlength="4000"
        placeholder="${esc(tr("What you saw, when it started, and what you expected instead."))}"></textarea></label>
      <label>${esc(tr("History to include"))}<select id="report-hours">${periodOptions(reportPeriods(PERIOD_CHOICES, S.cfg?.raw_hours)
        .map(({ hours, beyond }) => {
          const label = REPORT_PERIOD_LABELS[hours] ?? tr("the last {hours} hours", { hours });
          return [hours, beyond ? tr("{period} (messages only from the last {hours} hours)", { period: label, hours: S.cfg?.raw_hours ?? 72 }) : label];
        }))}</select></label>
      <button type="button" class="cmd" data-action="report-download">${esc(tr("Download report"))}</button>
    </form>
    ${retentionNote()}
    <p class="muted small">${esc(tr("The file contains your description, the app's version, settings and checks, recent errors, and the raw messages between the inverter and the cloud. Serial numbers are replaced, dates are shifted, and token names are left out — you can open it (a .tar.gz) and read everything before sharing. Nothing is sent anywhere by this page. Installer role."))}</p>
    <div id="report-next" hidden></div>
  </article>
  ${deviceSummaryPanel()}
  <article class="panel">
    <h3>${esc(tr("API description"))}</h3>
    <p class="small"><a href="${API}/openapi.yaml" target="_blank" rel="noopener">openapi.yaml</a></p>
  </article>
  </section>`;
}

// QUIRK_TEXT: the quirks' translated texts by id (the server's English
// is the fallback for a quirk this page does not know yet).
const QUIRK_TEXT = () => ({
  eps_dropouts: {
    title: tr("Backup-port reading dropouts"),
    symptom: tr("The backup (EPS) port reading drops by about a quarter for a reading or two, while the inverter's AC output, which includes it, stays steady. The household split on the dashboard then jumps around."),
    effect: tr("The dashboard shows the backup port as the median of its last 5 readings (about 25 s), so such single low readings are ignored. A real change shows within about 15 s."),
    seen: tr("KH10, firmware 1.73: one installation (2026-11-19)"),
  },
});

// renderQuirks: the known inverter quirks, each on or off (expert).
export async function renderQuirks() {
  const qs = await loadQuirks();
  const body = qs == null
    ? `<p class="muted">${esc(tr("Cannot load the quirks."))}</p>`
    : qs.map((q) => {
      const t = QUIRK_TEXT()[q.id] ?? { title: q.title, effect: q.effect };
      const def = q.default ? tr("on") : tr("off");
      return `<article class="panel quirk">
        <div class="card-head"><h3>${esc(t.title)}</h3>
          <span class="chip ${q.enabled ? "ok" : ""}">${esc(q.enabled ? tr("on") : tr("off"))}</span></div>
        ${t.symptom ? `<p>${esc(t.symptom)}</p>` : ""}
        <p><strong>${esc(tr("When on:"))}</strong> ${esc(t.effect)}</p>
        <p class="muted small">${esc(tr("Seen on: {where}", { where: t.seen ?? q.seen }))} · ${esc(tr("default: {v}", { v: def }))} · ${esc(SOURCE_TEXT[q.source] ?? q.source)}</p>
        <label class="radio-row"><input type="checkbox" data-quirk="${esc(q.id)}" ${q.enabled ? "checked" : ""}>
          <span>${esc(tr("Compensate for this quirk"))}</span></label>
        <div class="btn-row">
          <button type="button" class="cmd" data-action="quirk-save" data-id="${esc(q.id)}">${esc(tr("Save"))}</button>
          ${q.source === "ui" ? `<button type="button" class="ghost" data-action="quirk-reset" data-id="${esc(q.id)}">${esc(tr("Back to the default"))}</button>` : ""}
        </div>
      </article>`;
    }).join("");
  return `
  ${pageHead(tr("Inverter quirks"), esc(tr("Behaviours seen on some inverters that this app can compensate for. A quirk changes only what the web pages show: the history, the API and exports keep the inverter's own values.")))}
  <section class="stack quirks">${body}</section>
  <p class="muted small">${esc(tr("New quirks start off until reports show they are common to a model or firmware. If you see one of these (or something like it) on your inverter, please say so: System → Help. Changing a quirk needs the expert role."))}</p>`;
}

// quirkSave sets (on/off) or resets one quirk, then reloads the page.
export async function quirkSave(id, reset) {
  const box = document.querySelector(`input[data-quirk="${CSS.escape(id)}"]`);
  const body = { ["quirks." + id]: reset ? null : !!box?.checked };
  if (await setupSave("/settings", "PUT", body, tr("quirk saved"))) hooks.render();
}

// reportIssueURL is a prefilled GitHub issue for a downloaded report.
function reportIssueURL(file, desc) {
  const base = S.cfg?.issue_url;
  if (!base) return "";
  const id = S.state?.identity ?? {};
  const fw = id.firmware ?? {};
  const title = `Problem: ${desc.split("\n")[0].slice(0, 80) || "(no description)"}`;
  const body = [
    "**What went wrong**", "", desc || "(no description)", "",
    "**Setup**", "",
    `- foxess-local: ${S.cfg?.version ?? "?"}`,
    `- Inverter: ${id.model || "not identified"}, firmware ${fw.master ?? "?"} / ${fw.slave ?? "?"} / ${fw.manager ?? "?"}` +
      (id.verified_profile ? " (verified model)" : " (not verified)"),
    `- Cloud forwarding: ${S.state?.forward_mode ?? "?"}`, "",
    `**Report file:** drag \`${file}\` into this issue to attach it.`,
  ].join("\n");
  return `${base}?title=${encodeURIComponent(title)}&body=${encodeURIComponent(body)}`;
}

export async function reportDownload() {
  const desc = byId("report-desc")?.value.trim() ?? "";
  const hours = Number(byId("report-hours")?.value ?? 24);
  const resp = await apiFetch("/report", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ description: desc, hours }),
  });
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${CODE_TEXT[p.code] ? CODE_TEXT[p.code](p) : (p.detail ?? p.title)}`, "error");
    return;
  }
  const name = await saveBlob(resp, "foxess-report.tar.gz");
  toast(tr("report saved: {name}", { name }));
  const next = byId("report-next");
  if (!next) return;
  const url = reportIssueURL(name, desc);
  next.innerHTML = url
    ? `<p>${esc(tr("Next: open an issue and attach {file} to it.", { file: name }))}</p>
       <a class="cmd" href="${esc(url)}" target="_blank" rel="noopener">${esc(tr("Open a GitHub issue"))}</a>`
    : `<p>${esc(tr("Next: send {file} to the developers the way you were told to.", { file: name }))}</p>`;
  next.hidden = false;
}

