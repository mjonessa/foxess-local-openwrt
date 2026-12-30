// @ts-check
import { FORCE_MODES } from "./constants.js";
import { $, API, S, SCHED_MODES, esc, feed } from "./core.js";
import { loadState, pageHead, writable, writeNote } from "./dashboard.js";
import { locale, tr } from "./i18n.js";
import { windowKey } from "./profileform.js";
import { loadProfiles, profileEditBar, profilesPanel } from "./profiles.js";

export const SCHED_TEXT = {
  "self-use": tr("Self-use"), "feed-in": tr("Feed-in first"), "backup": tr("Backup"), "peak-shaving": tr("Peak shaving"),
  "power-station": tr("Power station"), "force-charge": tr("Force charge"), "force-discharge": tr("Force discharge"),
  "vpp-discharge": tr("Force discharge (VPP)"),
};
// vpp-discharge is work mode 9, Amber's force discharge (issue 1): shown
// and kept, offered only on the group that holds it (the API refuses it
// elsewhere).

export function schedKind(mode) {
  return mode === "force-charge" ? "chg" : mode === "force-discharge" || mode === "vpp-discharge" ? "dis" : "base";
}

export function hhmmMin(s) {
  const [h, m] = (s ?? "00:00").split(":").map(Number);
  return h * 60 + m;
}

// timeline: the enabled windows on one 24 h bar (identity by group
// number and mode word in the list below, never color alone)
function schedTimeline(groups, master) {
  const blocks = groups.filter((g) => g.enabled && !g.default).map((g) => {
    // a group runs through its end minute
    const a = hhmmMin(g.start), b = Math.max(hhmmMin(g.end) + 1, a + 1);
    // the position rides in data-*: the CSP forbids inline style attributes
    return `<div class="tl-block k-${schedKind(g.work_mode)}" data-a="${a}" data-b="${b}" title="${esc(tr("Group {n}", { n: g.index }))}: ${esc(SCHED_TEXT[g.work_mode] ?? g.work_mode)} ${esc(g.start)}–${esc(g.end)}"><span>${g.index}</span></div>`;
  }).join("");
  return `<div class="timeline${master ? "" : " off"}" aria-hidden="true">
      <div class="tl-bar">${blocks}</div>
      <div class="tl-ticks"><span>00</span><span>06</span><span>12</span><span>18</span><span>24</span></div>
    </div>`;
}

// fmtLimitW: a window's grid limit, compact ("35 kW"; ≥ 99 999 W reads
// as no limit — the cloud's 99999 / 100000 defaults)
export function fmtLimitW(w) {
  if (w == null) return "—";
  if (w >= 99999) return tr("no limit");
  return (w / 1000).toLocaleString(locale(), { maximumFractionDigits: 1 }) + " kW";
}

// schedDetail: a force window's detail line: what happens at the
// target, grid charging (power 0 = off), PV, and — for a charge
// window — how the app's priority options read on the wire. The
// window's own limits live in the summary and the editor, for every
// mode.
function schedDetail(g, chg) {
  if (!FORCE_MODES.includes(g.work_mode)) return "";
  const items = [];
  if (g.work_mode === "vpp-discharge") items.push(tr("set by a virtual power plant (work mode 9)"));
  if (g.after_cutoff) items.push(tr("after the target: {mode}", { mode: SCHED_TEXT[g.after_cutoff] ?? g.after_cutoff }));
  if (chg) items.push(g.fd_pwr_w > 0 ? tr("charges from the grid") : tr("no charging from the grid"));
  if (g.pv != null) items.push(chg ? (g.pv ? tr("charges from solar") : tr("no charging from solar")) : (g.pv ? tr("discharges with solar") : tr("solar not used")));
  if (chg) items.push(tr("The FoxESS app's Back up and Feed in priority options collapse to Self-use on the wire; foxess-local does not replicate their follow-up request."));
  if (!items.length) return "";
  return `<p class="muted small g-detail">${items.map(esc).join(" · ")}</p>`;
}

// schedDefault: the default group (the cloud's "remaining time" mode) —
// what runs outside every window: its mode and SoC limits, the time is
// always the whole day. Its limits have no fields: they are kept here for
// a profile, which says everything (scheduleBody).
function schedDefault(g) {
  const i = g.index;
  const modes = SCHED_MODES.filter((m) => !FORCE_MODES.includes(m));
  return `<article class="panel default-mode" data-group="${i}" data-exp="${g.export_limit_w ?? ""}" data-imp="${g.import_limit_w ?? ""}">
    <input type="checkbox" name="g${i}-enabled" checked hidden>
    <input type="hidden" name="g${i}-start" value="00:00"><input type="hidden" name="g${i}-end" value="23:59">
    <input type="hidden" name="g${i}-fdsoc" value="${g.fd_soc_pct}"><input type="hidden" name="g${i}-fdpwr" value="${g.fd_pwr_w}">
    <h3>${esc(tr("Default mode"))}</h3>
    <p class="muted small">${esc(tr("Outside the windows below."))}</p>
    <label>${esc(tr("Mode"))}<select name="g${i}-mode">${modes.map((m) => `<option value="${m}" ${m === g.work_mode ? "selected" : ""}>${esc(SCHED_TEXT[m])}</option>`).join("")}</select></label>
    <div class="fields two">
      <label>${esc(tr("Max SoC from grid"))}<span class="unit-in"><input type="number" inputmode="numeric" min="10" max="100" name="g${i}-maxsoc" value="${g.max_soc_pct}"><span>%</span></span></label>
      <label>${esc(tr("Min SoC on grid"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="100" name="g${i}-minsoc" value="${g.min_soc_on_grid_pct}"><span>%</span></span></label>
    </div>
  </article>`;
}

// schedGroup renders one group. gap: it is off, but an enabled group
// comes after it — the inverter runs the first enabled group by number,
// so it is a slot an automation's override can take (D-029), and it is
// shown (owner, 2026-11-21). An off group with nothing after it is
// unused: kept in the form (the save sends all eight), hidden until "Add
// a window" brings it up.
function schedGroup(g, gap, override) {
  const i = g.index;
  const on = g.enabled;
  const dis = on ? "" : " disabled";
  const force = FORCE_MODES.includes(g.work_mode);
  const chg = g.work_mode === "force-charge";
  // the after-cutoff action the inverter holds: the select needs a
  // matching selected attribute, or the browser renders the first
  // option ("standby") while data-init claims otherwise — an
  // untouched save would then rewrite the held action (scheduleBody)
  const afterInit = g.after_cutoff ?? "self-use";
  const modes = g.work_mode === "vpp-discharge" ? [...SCHED_MODES, "vpp-discharge"] : SCHED_MODES;
  // the window's own export/import limits (its parameter block, not the
  // inverter's): the field shows the held value as read, the 100000
  // sentinel included; an unread block is labelled "not read yet"; sent
  // only when they change (scheduleBody)
  const limited = g.export_limit_w != null && g.export_limit_w < 99999;
  const imited = g.import_limit_w != null && g.import_limit_w < 99999;
  const summary = on
    ? `${esc(SCHED_TEXT[g.work_mode] ?? g.work_mode)} · <span class="num">${esc(g.start)}–${esc(g.end)}</span>${imited ? ` · ${esc(tr("import {w}", { w: fmtLimitW(g.import_limit_w) }))}` : ""}${limited ? ` · ${esc(tr("export {w}", { w: fmtLimitW(g.export_limit_w) }))}` : ""}`
    : `<span class="muted">${esc(gap ? tr("off · free for an override") : tr("off"))}</span>`;
  return `<div class="group k-${schedKind(g.work_mode)}${on ? " on" : ""}" data-group="${i}"${on || gap ? "" : " data-unused hidden"}${g.export_limit_w == null ? " data-unread" : ""}${override ? ` data-override="${esc(windowKey(g))}"` : ""}>
    <input type="checkbox" switch name="g${i}-enabled" ${on ? "checked" : ""} aria-label="${esc(tr("Group {n} enabled", { n: i }))}">
    <details>
      <summary><span class="g-title">${esc(tr("Group {n}", { n: i }))}</span><span class="g-sum">${summary}</span></summary>
      <div class="fields two">
        <label>${esc(tr("Start"))}<input type="time" name="g${i}-start" value="${esc(g.start)}"${dis}></label>
        <label>${esc(tr("End"))}<input type="time" name="g${i}-end" value="${esc(g.end)}"${dis}></label>
      </div>
      <label>${esc(tr("Mode"))}<select name="g${i}-mode"${dis}>${modes.map((m) => `<option value="${m}" ${m === g.work_mode ? "selected" : ""}>${esc(SCHED_TEXT[m])}</option>`).join("")}</select></label>
      <div class="fields two">
        <label>${esc(tr("Max SoC from grid"))}<span class="unit-in"><input type="number" inputmode="numeric" min="10" max="100" name="g${i}-maxsoc" value="${g.max_soc_pct}"${dis}><span>%</span></span></label>
        <label>${esc(tr("Min SoC on grid"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="100" name="g${i}-minsoc" value="${g.min_soc_on_grid_pct}"${dis}><span>%</span></span></label>
      </div>
      <div class="fields two">
        <label>${esc(tr("Export limit"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="100000" step="1" name="g${i}-exp" value="${g.export_limit_w ?? ""}" placeholder="${esc(g.export_limit_w == null ? tr("not read yet") : tr("no limit"))}" data-held="${g.export_limit_w ?? ""}"${dis}><span>W</span></span></label>
        <label>${esc(tr("Import limit"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="100000" step="1" name="g${i}-imp" value="${g.import_limit_w ?? ""}" placeholder="${esc(g.import_limit_w == null ? tr("not read yet") : "")}"${dis}><span>W</span></span></label>
      </div>
      <div class="fields two force"${force ? "" : " hidden"}>
        <label>${esc(tr("Target SoC"))}<span class="unit-in"><input type="number" inputmode="numeric" min="10" max="100" name="g${i}-fdsoc" value="${g.fd_soc_pct}"${dis}><span>%</span></span></label>
        <label>${esc(chg ? tr("Charge from grid") : tr("Power"))}<span class="unit-in"><input type="number" inputmode="numeric" min="0" max="10500" step="1" name="g${i}-fdpwr" value="${g.fd_pwr_w}"${dis}><span>W</span></span></label>
      </div>
      <div class="fields two force"${force ? "" : " hidden"}>
        <label>${esc(tr("After cutoff"))}<select name="g${i}-after" data-held="${esc(g.after_cutoff ?? "")}" data-init="${esc(afterInit)}"${dis}>
          <option value="standby"${afterInit === "standby" ? " selected" : ""}>${esc(tr("Standby"))}</option>
          <option value="self-use"${afterInit === "self-use" ? " selected" : ""}>${esc(tr("Self-use"))}</option>
        </select></label>
        <label class="row"><input type="checkbox" name="g${i}-pv" data-held="${g.pv == null ? "" : (g.pv ? "1" : "0")}" data-init="${g.pv == null ? "0" : (g.pv ? "1" : "0")}"${dis}${g.pv ? " checked" : ""}> ${esc(chg ? tr("Charge from solar") : tr("Discharge with solar"))}</label>
      </div>
      ${schedDetail(g, chg)}
    </details>
  </div>`;
}

export async function renderSchedule() {
  if (!(await loadState())) return null;
  const list = await loadProfiles();
  // a profile being edited fills the form; the revision stays the
  // inverter's, for a save there
  const ed = S.profileEdit;
  // editing a profile fills the form from the profile; nothing here
  // touches the inverter, so the form is not a save target and the
  // scheduler switch (a live setting, not a profile's) is not shown
  const sch = ed ? { ...S.state.schedule, enabled: true, groups: ed.groups } : S.state.schedule;
  const ov = !ed && S.state.schedule_override?.active ? S.state.schedule_override.group : 0;
  const groups = [];
  for (let i = 1; i <= 8; i++) {
    groups.push((sch?.groups ?? []).find((x) => x.index === i) ??
      { index: i, enabled: false, start: "00:00", end: "00:00", work_mode: "self-use", max_soc_pct: 100, min_soc_on_grid_pct: 10, fd_soc_pct: 10, fd_pwr_w: 0 });
  }
  const ok = writable("schedule");
  const def = groups.find((g) => g.default);
  const windows = groups.filter((g) => !g.default);
  // an off group with an enabled group after it is a gap (schedGroup)
  const lastOn = Math.max(0, ...groups.filter((g) => g.enabled).map((g) => g.index));
  const gap = (g) => !g.enabled && g.index < lastOn;
  const spare = windows.some((g) => !g.enabled && !gap(g));
  const shown = windows.filter((g) => g.enabled || gap(g)).length;
  return `
  ${ed ? profileEditHead(ed) : pageHead(tr("Schedule"), esc(def
    ? tr("Daily time windows, and the default mode that runs outside them.")
    : tr("Daily time windows. Outside them the inverter follows its work mode.")))}
  <form id="schedule-form"${ed ? "" : ` data-cmd="schedule" data-revision="${esc(sch?.revision ?? "")}" hx-put="${API}/schedule" hx-encoding="json" hx-swap="none"`}>
    <article class="panel">
      ${ed ? "" : `<label class="row"><input id="sched-enabled" name="enabled" type="checkbox" switch ${sch?.enabled ? "checked" : ""}> <strong>${esc(tr("Scheduler"))}</strong> <span class="muted small">${esc(sch?.enabled ? tr("on") : tr("off — the schedule below is ignored"))}</span></label>`}
      ${schedTimeline(groups, sch?.enabled)}
      <p class="legend small"><span><i class="lg k-chg"></i>${esc(tr("Force charge"))}</span><span><i class="lg k-dis"></i>${esc(tr("Force discharge"))}</span><span><i class="lg k-base"></i>${esc(tr("Other modes"))}</span>${def ? `<span>${esc(tr("Otherwise: {mode}", { mode: SCHED_TEXT[def.work_mode] ?? def.work_mode }))}</span>` : ""}</p>
    </article>
    ${def ? `<div class="groups${ed || sch?.enabled ? "" : " master-off"}">${schedDefault(def)}</div>` : ""}
    <h3 class="sub-head">${esc(tr("Windows"))}</h3>
    <div class="groups${ed || sch?.enabled ? "" : " master-off"}">${windows.map((g) => schedGroup(g, gap(g), g.index === ov)).join("")}
      ${shown ? "" : `<p class="muted small" id="sched-none">${esc(def ? tr("No windows: the default mode runs all day.") : tr("No windows: the work mode runs all day."))}</p>`}
    </div>
    <button type="button" class="ghost" data-action="sched-add" ${spare ? "" : "disabled"}>${esc(tr("Add a window"))}</button>
    <p class="muted small">${esc(tr("Windows may nest (a narrow window inside a long one) or touch, but not partly overlap. End must be after start."))}</p>
    ${ed ? profileEditBar(ed, ok) : writeNote("schedule")}
    ${ed ? "" : `<div class="savebar">
      <span id="sched-dirty" class="muted small">${esc(tr("No changes"))}</span>
      <button type="button" class="ghost" data-action="sched-reset">${esc(tr("Reset"))}</button>
      <button data-cmd="schedule" type="submit" class="cmd" ${ok ? "" : "disabled"}>${esc(tr("Save schedule"))}</button>
    </div>`}
  </form>
  ${ed ? "" : profilesPanel(list, ok)}`;
}

// profileEditHead: the editor is a page of its own, not the Schedule
// page with a banner on it.
function profileEditHead(ed) {
  return `<h2>${esc(tr("Edit profile"))}</h2><p class="muted">${esc(tr("Editing \"{name}\". Save stores the profile only; the inverter keeps its schedule until you save and apply it.", { name: ed.name }))}</p>`;
}

