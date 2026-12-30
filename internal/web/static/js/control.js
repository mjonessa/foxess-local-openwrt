// @ts-check
import { $, API, IMMEDIATE_MODES, S, esc, feed } from "./core.js";
import { activeWhy, flowMarkup, limitsLegend, loadState, pageHead, writable, writeNote } from "./dashboard.js";
import { tr } from "./i18n.js";
import { SCHED_TEXT, hhmmMin } from "./schedule.js";
import { writeBudgetPanel } from "./settings.js";
import { ICO, deviceSummary, hubLink, loadSettings } from "./system.js";

const WORK_MODE_TEXT = {
  "self-use": [tr("Self-use"), tr("Solar and battery power the house first; surplus charges the battery, then exports.")],
  "feed-in": [tr("Feed-in first"), tr("Solar is exported first; the battery charges from what is left.")],
};

export async function renderControl() {
  if (!(await loadState())) return null;
  const st = S.state;
  const sets = await loadSettings();
  const wmOK = writable("work_mode");
  const wmBtn = (m) => {
    const active = m === st.work_mode;
    const [title, desc] = WORK_MODE_TEXT[m];
    // static JSON hx-vals (htmx parses it — no eval, CSP-safe)
    return `<button data-cmd="work-mode" type="button" class="choice" aria-pressed="${active}" ${wmOK ? "" : "disabled"}
        hx-put="${API}/work-mode" hx-encoding="json" hx-vals='{"work_mode":"${m}"}' hx-swap="none">
        <span class="choice-title">${esc(title)}${active
          ? (st.active_mode?.source === "schedule" ? ` <span class="chip">${esc(tr("set"))}</span>` : ` <span class="chip ok">${esc(tr("active"))}</span>`)
          : ""}</span>
        <span class="choice-desc">${esc(desc)}</span></button>`;
  };
  const am = st.active_mode ?? {};
  const allDay = (st.schedule?.enabled ? st.schedule.groups ?? [] : [])
    .find((g) => g.enabled && g.start === "00:00" && hhmmMin(g.end) >= 23 * 60 + 59);
  return `
  ${pageHead(tr("Inverter"), esc(tr("Changes are sent to the inverter and confirmed by reading them back.")))}
  <section class="stack inverter-page" aria-label="${esc(tr("controls"))}">
    <article class="panel running-panel">
      <h3>${esc(tr("Running now"))}</h3>
      <p class="running"><strong>${esc(SCHED_TEXT[am.mode] ?? am.mode ?? "—")}</strong>
        <span class="muted">${esc(activeWhy(st))}${am.source === "schedule" ? ` · <a href="#/schedule">${esc(tr("Schedule"))}</a>` : ""}</span></p>
      ${st.schedule_override?.active
        ? `<p><button data-cmd="override-end" type="button" class="cmd" hx-delete="${API}/schedule/override" hx-swap="none">${esc(tr("End override now"))}</button></p>`
        : ""}
      ${flowMarkup(true)}
      ${limitsLegend(st)}
    </article>

    <article class="panel mode-panel">
      <h3>${esc(tr("Base work mode"))}</h3>
      <p class="muted small">${esc(tr("Used when no schedule group covers the time."))}${allDay
        ? " " + esc(tr("Schedule group {n} runs all day ({mode}), so the base mode currently never applies — the FoxESS app's \"work mode\" is that group.", { n: allDay.index, mode: SCHED_TEXT[allDay.work_mode] ?? allDay.work_mode }))
        : ""}</p>
      <div class="choices">${IMMEDIATE_MODES.map(wmBtn).join("")}</div>
      ${writeNote("work_mode")}
      <p class="muted small">${esc(tr("Force charge / discharge and grid charging are time windows: see Schedule."))}</p>
    </article>

    ${limitsPanel(st)}
    ${writeBudgetPanel(st, sets)}
    <ul class="hub inv-links">
      ${hubLink("device", tr("About this inverter"), deviceSummary(st), ICO.device)}
      ${hubLink("quirks", tr("Inverter quirks"), esc(tr("compensate for known reading quirks")), ICO.quirks)}
    </ul>
  </section>`;
}

// ---------- the Inverter page's limits (markers 1–5) ----------

// the setting endpoints the limits panel writes (paths after API)
// numIn is one numeric field of a limits form.
function numIn(name, label, value, unit, min, max, step, ok) {
  return `<label>${esc(label)}<span class="unit-in"><input name="${name}" type="number" inputmode="decimal" min="${min}" max="${max}" step="${step}" value="${value ?? ""}" required ${ok ? "" : "disabled"}><span>${unit}</span></span></label>`;
}

// limitForm is one marker's form: fields, an apply button, the write note.
function limitForm(id, cmd, path, feature, fields, button) {
  const ok = writable(feature);
  return `<form id="${id}" data-cmd="${cmd}" hx-put="${API}${path}" hx-encoding="json" hx-swap="none">
      <div class="fields two">${fields(ok)}</div>
      <button data-cmd="${cmd}" type="submit" class="cmd" ${ok ? "" : "disabled"}>${esc(button)}</button>
    </form>${writeNote(feature)}`;
}

// limitsPanel: every inverter limit, numbered like the diagram's markers.
// Installer role except meter compensation (expert).
function limitsPanel(st) {
  const l = st.limits ?? {};
  const head = (n, title) => `<h4 class="lim-head"><span class="lim-num" aria-hidden="true">${n}</span>${esc(title)}</h4>`;
  const compOK = writable("meter_compensation");
  const epsOK = writable("eps_mode");
  const eps = st.eps_mode;
  return `<article class="panel limits">
      <h3>${esc(tr("Limits"))}</h3>
      <p class="muted small">${esc(tr("Numbered as on the diagram above. Installer role, except meter compensation (expert). Each change is read back from the inverter; the inverter may round values."))}</p>
      <div class="lim-groups">
      <section class="lim-group">
      ${head(1, tr("Grid connection"))}
      ${limitForm("limits-form", "limits", "/limits", "power_limits", (ok) =>
        numIn("import_w", tr("Import limit"), l.import_w, "W", 0, 30000, 1, ok) +
        numIn("export_w", tr("Export limit"), l.export_w, "W", 0, 30000, 1, ok), tr("Apply power limits"))}
      ${limitForm("current-form", "current-limits", "/current-limits", "current_limits", (ok) =>
        numIn("import_current_a", tr("Import current limit"), l.import_current_a, "A", 2, 100, 0.1, ok) +
        numIn("export_current_a", tr("Export current limit"), l.export_current_a, "A", 2, 100, 0.1, ok), tr("Apply current limits"))}
      <form id="comp-form" data-cmd="meter-comp" hx-put="${API}/meter-compensation" hx-encoding="json" hx-swap="none">
        <div class="fields two">${numIn("w", tr("Meter compensation"), st.meter_compensation_w ?? 0, "W", -500, 500, 1, compOK)}</div>
        <p class="muted small">${esc(tr("Corrects a steady offset between the CT meter and the real flow (−500 to 500 W). Export limiting uses the corrected reading, so real export can exceed the export limit by up to this amount."))}</p>
        <button data-cmd="meter-comp" type="submit" class="cmd" ${compOK ? "" : "disabled"}>${esc(tr("Apply compensation"))}</button>
      </form>${writeNote("meter_compensation")}
      </section>
      <section class="lim-group">
      ${head(2, tr("Inverter grid port"))}
      ${limitForm("port-form", "port-limits", "/port-limits", "port_limits", (ok) =>
        numIn("load_limit_w", tr("Load limit"), l.load_limit_w, "W", 0, 65535, 1, ok) +
        numIn("generation_limit_w", tr("Generation limit"), l.generation_limit_w, "W", 0, 65535, 1, ok), tr("Apply port limits"))}
      <p class="muted small">${esc(tr("The load limit caps what the inverter draws from the switchboard — battery charging plus backup pass-through (verified 17 Nov); keep it within the inverter's supply breaker. The generation limit's effect is untested."))}</p>
      </section>
      <section class="lim-group">
      ${head(3, tr("Battery"))}
      ${limitForm("batt-form", "battery-currents", "/battery-currents", "battery_currents", (ok) =>
        numIn("max_charge_current_a", tr("Max charge current"), l.max_charge_current_a, "A", 0, 50, 0.1, ok) +
        numIn("max_discharge_current_a", tr("Max discharge current"), l.max_discharge_current_a, "A", 0, 50, 0.1, ok), tr("Apply battery currents"))}
      </section>
      <section class="lim-group">
      ${head(4, tr("Inverter output"))}
      ${limitForm("plim-form", "power-limit", "/power-limit", "power_limit", (ok) =>
        numIn("power_limit_pct", tr("Power limit"), l.power_limit_pct, esc(tr("% of rating")), 0, 100, 1, ok), tr("Apply power limit"))}
      </section>
      <section class="lim-group">
      ${head(5, tr("Backup (EPS) port"))}
      <form id="eps-form" data-cmd="eps-mode" data-confirm="epsMode" hx-put="${API}/eps-mode" hx-encoding="json" hx-swap="none">
        <div class="radio-list">${[["ups", tr("UPS mode"), tr("switches the backup circuits to the battery within milliseconds when the grid fails")],
          ["eps", tr("EPS mode"), tr("switches over more slowly when the grid fails")]].map(([v, t, d]) => `
          <label class="radio-row"><input type="radio" name="eps_mode" value="${v}" ${eps === v ? "checked" : ""} ${epsOK ? "" : "disabled"}>
            <span><strong>${esc(t)}</strong><span class="desc muted small">${esc(d)}</span></span></label>`).join("")}
        </div>
        ${eps === "disabled" ? `<p class="muted small">${esc(tr("The port is currently disabled; enabling and disabling it from here is not offered until that has been verified on this inverter."))}</p>` : ""}
        <button data-cmd="eps-mode" type="submit" class="cmd" ${epsOK ? "" : "disabled"}>${esc(tr("Apply EPS mode"))}</button>
      </form>${writeNote("eps_mode")}
      </section>
      </div>
    </article>`;
}

// ---------- schedule ----------

