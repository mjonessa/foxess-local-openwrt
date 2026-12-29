// @ts-check
// shared: panels and constants used by more than one page module.
// Imports only core (and i18n) so pages can share without cycles.

import { API, S, $, byId, esc, apiFetch, gate, fmtTime, problemOf, toast, CODE_TEXT } from "./core.js";
import { tr } from "./i18n.js";

// ---------- settings shared by Setup and their own pages ----------
// Each setting is edited in one place: the time zone and the battery
// capacity under System → Site, visitor access under System → Access,
// cloud forwarding under System → FoxESS cloud. The setup wizard walks
// through the same panels (step numbers in front).

// loadSiteCtx: what the shared panels need — the settings and, for an
// installer, the setup facts (the battery module count; passed in when
// the caller already has them).
export async function loadSiteCtx(known) {
  const [gr, sr] = await Promise.all([apiFetch("/settings"), known ? null : apiFetch("/setup")]);
  const set = gr.ok ? await gr.json() : { settings: [] };
  const setup = known ?? (sr?.ok ? await sr.json() : null);
  return {
    setup,
    val: (k) => set.settings.find((x) => x.key === k)?.value,
    src: (k) => set.settings.find((x) => x.key === k)?.source,
  };
}

export const stepHead = (n, title) => `<h3>${n ? n + " · " : ""}${esc(title)}</h3>`;

// zonePanel: the site time zone, and the inverter's clock against it.
export function zonePanel(ctx, cfg, n) {
  const zone = ctx.val("site.time_zone");
  const browserZone = Intl.DateTimeFormat().resolvedOptions().timeZone ?? "";
  const zones = Intl.supportedValuesOf?.("timeZone") ?? [];
  const pick = zone ?? browserZone;
  if (pick && !zones.includes(pick)) zones.unshift(pick);
  const off = cfg?.inverter_clock_offset_s;
  return `<article class="panel field-panel">
    ${stepHead(n, tr("Time zone"))}
    <p class="muted small">${esc(tr("The inverter's clock has no time zone: it shows local time, and its schedule runs on it. Choose where the inverter is — this machine's own time zone does not matter. foxesslocal keeps the inverter's clock to this zone, daylight saving included."))}</p>
    <label>${esc(tr("Time zone"))}${zones.length
      ? `<select id="setup-zone">${zones.map((z) => `<option value="${esc(z)}" ${z === pick ? "selected" : ""}>${esc(z)}</option>`).join("")}</select>`
      : `<input type="text" id="setup-zone" placeholder="Australia/Melbourne" value="${esc(pick)}">`}</label>
    <p class="muted small">${esc(zone ? tr("Currently {zone} ({source}).", { zone, source: SOURCE_TEXT[ctx.src("site.time_zone")] ?? "" })
      : browserZone ? tr("Not set yet. Suggested from this browser: {zone}.", { zone: browserZone }) : tr("Not set yet."))}</p>
    <button type="button" class="cmd" data-action="setup-zone">${esc(tr("Save time zone"))}</button>
    ${cfg ? `<dl class="kv">
      <div><dt>${esc(tr("Inverter clock"))}</dt><dd>${clockOffsetText(off, cfg.site_time_zone)}</dd></div>
      ${cfg.inverter_clock ? `<div><dt>${esc(tr("Inverter clock, measured"))}</dt><dd>${clockEstimateText(cfg.inverter_clock)}</dd></div>` : ""}
      <div><dt>${esc(tr("This machine's time zone"))}</dt><dd>${esc(cfg.time_zone)} ${utcOffset(cfg.utc_offset_s)}</dd></div>
    </dl>
    ${cfg.site_time_zone && off != null && Math.abs(off) >= 60
      ? `<button type="button" class="ghost" data-action="setup-set-clock">${esc(tr("Set the inverter's clock"))}</button>` : ""}` : ""}
  </article>`;
}

// capacityPanel: the battery's usable capacity.
export function capacityPanel(ctx, n) {
  const capWh = ctx.val("battery.capacity_wh");
  const modules = ctx.setup?.battery?.modules;
  return `<article class="panel field-panel">
    ${stepHead(n, tr("Battery capacity"))}
    <p class="muted small">${esc(tr("The battery's usable energy, used to show how much is stored. It is the number of battery modules times the energy of one module."))} ${esc(modules
        ? tr("The inverter reports {n} modules — for EQ4800 modules (4.66 kWh each) that is {kwh} kWh.", { n: modules, kwh: (modules * 4.66).toFixed(2) })
        : tr("An EQ4800 module is 4.66 kWh. The module count shows here once the inverter has sent its battery details."))}</p>
    <label>${esc(tr("Usable capacity (kWh)"))}<input type="number" id="setup-capacity" min="0.1" max="200" step="0.01" value="${capWh ? (capWh / 1000).toFixed(2) : ""}"></label>
    <p class="muted small">${esc(capWh ? tr("Currently {kwh} kWh ({source}).", { kwh: (capWh / 1000).toFixed(2), source: SOURCE_TEXT[ctx.src("battery.capacity_wh")] ?? "" }) : tr("Not set yet."))}</p>
    <button type="button" class="cmd" data-action="setup-capacity">${esc(tr("Save capacity"))}</button>
  </article>`;
}

// accessPanel: what visitors without a token may see.
export function accessPanel(ctx, n) {
  return `<article class="panel field-panel">
    ${stepHead(n, tr("Visitors without a token"))}
    <p class="muted small">${esc(tr("Separate from cloud forwarding: this is about people on your own network opening this web page."))}</p>
    <label class="radio-row"><input type="checkbox" id="setup-public" ${ctx.val("access.public_read_only") ? "checked" : ""}>
      <span>${esc(tr("Can see the dashboard (read only)"))}</span></label>
    <label class="radio-row"><input type="checkbox" id="setup-public-all" ${ctx.val("access.public_all_pages") ? "checked" : ""}>
      <span>${esc(tr("…and every other page (still read only)"))}</span></label>
    <p class="muted small">${esc(tr("Anyone on your network can open this page. Changes always need a token."))}</p>
    <button type="button" class="cmd" data-action="setup-access">${esc(tr("Save access"))}</button>
  </article>`;
}

// forwardPanel: what the FoxESS cloud may receive and change.
export function forwardPanel(n) {
  const mode = S.forwardMode?.mode ?? S.state?.forward_mode;
  const choice = (k) => {
    const [t, d] = FORWARD_TEXT[k];
    return `<label class="choice radio"><input type="radio" name="mode" value="${k}" ${k === mode ? "checked" : ""}>
      <span class="choice-title">${esc(t)}${k === mode ? ` <span class="chip">${esc(tr("current"))}</span>` : ""}</span><span class="choice-desc">${esc(d)}</span></label>`;
  };
  return `<article class="panel">
      ${stepHead(n, tr("Cloud forwarding"))}
      <form id="forward-form" data-cmd="forward" hx-put="${API}/forward-mode" hx-encoding="json" hx-swap="none">
        <div class="choices">${["off", "telemetry_only", "full"].map(choice).join("")}</div>
        <button data-cmd="forward" data-confirm="forward" type="submit" class="cmd">${esc(tr("Apply"))}</button>
      </form>
      <p class="muted small">${esc(tr("Installer role. Applies at once: the inverter's connection is restarted under the new mode (a few seconds without live data)."))}</p>
    </article>`;
}

// utcOffset formats a zone offset in seconds as UTC±hh:mm.
export function utcOffset(s) {
  const a = Math.abs(s), h = Math.floor(a / 3600), m = Math.floor((a % 3600) / 60);
  return `UTC${s < 0 ? "−" : "+"}${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
}

// clockEstimateText: the inverter clock's offset to a fraction of a
// second (GET /config inverter_clock): "+52.43 s ± 0.04 s · drifts
// +1.2 s a day · 23 of 24 readings agree".
export function clockEstimateText(e) {
  const sign = (x, n) => (x >= 0 ? "+" : "−") + Math.abs(x).toFixed(n);
  const parts = [tr("{off} s ± {pm} s", { off: sign(e.offset_s, 2), pm: ((e.hi_s - e.lo_s) / 2).toFixed(2) })];
  parts.push(e.drift_s_per_day == null ? tr("drift not known yet")
    : tr("drifts {d} s a day", { d: sign(e.drift_s_per_day, 1) }));
  parts.push(tr("{n} of {m} readings agree", { n: e.readings_agreeing, m: e.readings }));
  return esc(parts.join(" · "));
}

// clockOffsetText: the inverter's clock against this machine's (audit
// R8). Schedule windows run on this machine's clock; a large difference
// means a wrong host zone or an inverter clock to set.
export function clockOffsetText(d, zone) {
  if (!zone) return esc(tr("not compared: no site time zone"));
  if (d == null) return esc(tr("not read yet"));
  const a = Math.abs(d);
  if (a < 1) return esc(tr("in step with the site's time"));
  if (a < 60) return esc(d > 0 ? tr("{n} s ahead of the site's time", { n: Math.round(a) }) : tr("{n} s behind the site's time", { n: Math.round(a) }));
  const t = a >= 3600 ? (a / 3600).toFixed(1) + " h" : Math.round(a / 60) + " min";
  return `<span class="warn">${esc(d > 0
    ? tr("{d} ahead of the site's time — see Setup", { d: t })
    : tr("{d} behind the site's time — see Setup", { d: t }))}</span>`;
}

// UPDATE_INTERVALS: the check-interval choices, in hours.

// EPS_MEDIAN_N: the backup-port readings the eps_dropouts quirk takes the
// median of (5 × ~5 s: up to two dropouts in a row are ignored).
export const EPS_MEDIAN_N = 5;

export function median(xs) {
  const s = [...xs].sort((a, b) => a - b);
  const m = s.length >> 1;
  return s.length % 2 ? s[m] : Math.round((s[m - 1] + s[m]) / 2);
}

// loadQuirks reads which inverter quirks are on (the dashboard applies
// them); without it every quirk counts as off.
export async function loadQuirks() {
  try {
    const r = await apiFetch("/quirks");
    if (r.status === 401 && S.token) { gate(tr("the token was rejected — sign in again")); return null; }
    if (!r.ok) return null;
    const b = await r.json();
    S.quirks = Object.fromEntries(b.quirks.map((q) => [q.id, q.enabled]));
    return b.quirks;
  } catch { return null; }
}


export const SETTING_PATHS = ["/current-limits", "/port-limits", "/battery-currents", "/power-limit", "/eps-mode"];

export const SETTING_LABEL = {
  import_current_a: tr("import current (A)"), export_current_a: tr("export current (A)"),
  load_limit_w: tr("load limit (W)"), generation_limit_w: tr("generation limit (W)"),
  max_charge_current_a: tr("max charge current (A)"), max_discharge_current_a: tr("max discharge current (A)"),
  power_limit_pct: tr("power limit (%)"), eps_mode: tr("EPS mode"),
};



// FORWARD_NAME: the cloud-forwarding modes' display names.
export const FORWARD_NAME = () => ({ off: tr("off"), telemetry_only: tr("telemetry only"), full: tr("full") });

export const SOURCE_TEXT = { ui: tr("set here"), config: tr("from the config file"), default: tr("built-in default") };

// setupSave sends one setup change and reports the outcome.
export async function setupSave(path, method, body, okMsg) {
  const r = await apiFetch(path, { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  if (!r.ok) {
    const p = await problemOf(r);
    toast(tr("not saved"), "err", (CODE_TEXT[p.code] ?? (() => p.detail ?? p.title))(p));
    return false;
  }
  toast(okMsg);
  return true;
}


export const FORWARD_TEXT = {
  off: [tr("Off"), tr("The inverter's cloud channel is blocked at the gate. The FoxESS app shows no live data; local monitoring and control continue.")],
  telemetry_only: [tr("Telemetry only"), tr("The cloud receives the inverter's data but cannot change anything.")],
  full: [tr("Full"), tr("The cloud has its normal access, including settings. A firmware update needs a maintenance window: anything the cloud is not known to send is held until one is open.")],
};

export function fmtAgo(ts) {
  if (!ts) return "—";
  const s = (Date.now() - new Date(ts).getTime()) / 1000;
  if (s < 45) return tr("just now");
  if (s < 3600) return tr("{n} min ago", { n: Math.round(s / 60) });
  if (s < 86400) return tr("{n} h ago", { n: Math.round(s / 3600) });
  return tr("{n} d ago", { n: Math.round(s / 86400) });
}
