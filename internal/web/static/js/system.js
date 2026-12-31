// @ts-check
import { $, API, S, apiFetch, esc, fmtTime, gate, linkText } from "./core.js";
import { dayLabel, download, loadState, pageHead, writable } from "./dashboard.js";
import { tr } from "./i18n.js";
import { FORWARD_NAME } from "./shared.js";
import { fmtAgo } from "./shared.js";

// hub icons (24×24 strokes)
export const ICO = {
  device: '<rect x="5" y="3" width="14" height="18" rx="2"/><path d="M9 7h6M9 11h6"/>',
  quirks: '<path d="M4 12h3l2-5 3 10 2-5h6"/><circle cx="19" cy="6" r="1.5"/>',
  cloud: '<path d="M7 18a4 4 0 0 1-.5-8 6 6 0 0 1 11.5 1.5A3.5 3.5 0 0 1 17.5 18z"/>',
  bell: '<path d="M6 16V11a6 6 0 0 1 12 0v5l1.5 2h-15zM10 20.5a2 2 0 0 0 4 0"/>',
  key: '<circle cx="8" cy="15" r="4"/><path d="m11 12 8-8M16 7l2 2M14 9l2 2"/>',
  update: '<path d="M12 4v10M8 10l4 4 4-4M5 19h14"/>',
  site: '<path d="M12 21s-6-5.5-6-11a6 6 0 0 1 12 0c0 5.5-6 11-6 11z"/><circle cx="12" cy="10" r="2.2"/>',
  storage: '<ellipse cx="12" cy="6" rx="7" ry="2.5"/><path d="M5 6v12c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5V6M5 12c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5"/>',
  help: '<circle cx="12" cy="12" r="9"/><path d="M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.6.3-1 .9-1 1.6v.6M12 17.5v.5"/>',
  setup: '<path d="M9 5h10M9 12h10M9 19h10"/><path d="m3.5 5 1.2 1.2L7 4M3.5 12l1.2 1.2L7 11"/><circle cx="5" cy="19" r="1.3"/>',
};

// hubLink is one row of a hub: icon, title, one-line summary, chevron.
export function hubLink(route, title, sub, ico) {
  return `<li><a class="hub-link" href="#/${route}">
      <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">${ico}</svg>
      <span><span class="hub-title">${esc(title)}</span><span class="hub-sub muted small">${sub}</span></span>
      <svg class="ico chev" viewBox="0 0 24 24" aria-hidden="true"><path d="m9 6 6 6-6 6"/></svg></a></li>`;
}

// deviceSummary: model · firmware · verified, for a hub row.
export function deviceSummary(st) {
  const id = st?.identity ?? {};
  return id.model
    ? `${esc(id.model)} · fw ${esc(id.firmware?.master ?? "?")} · ${esc(id.verified_profile ? tr("verified") : tr("unverified model"))}`
    : esc(tr("not identified yet"));
}

export async function renderSystem() {
  if (!(await loadState())) return null;
  const cfg = await loadCfg();
  // an installer whose setup is not marked done sees it first
  let setup = null;
  try {
    const r = await apiFetch("/setup");
    if (r.ok) setup = await r.json();
  } catch { /* the hub shows without it */ }
  const left = setup ? setup.checks.filter((c) => c.status === "fail" || c.status === "warn").length : 0;
  const todo = setup && !setup.completed && setup.writable !== false
    ? `<ul class="hub hub-todo">${hubLink("setup", tr("Finish setting up"),
        esc(left ? tr("{n} still to do", { n: left }) : tr("everything is in place — mark it as done")), ICO.setup)}</ul>` : "";
  return `
  ${pageHead(tr("System"), esc(tr("foxess-local itself: the cloud, notifications, access, updates and housekeeping.")))}
  ${todo}
  <ul class="hub">
    ${hubLink("cloud", tr("FoxESS cloud"), esc(tr("cloud forwarding: {mode}", { mode: FORWARD_NAME()[S.forwardMode?.mode] ?? "—" })), ICO.cloud)}
    ${hubLink("notifications", tr("Notifications"), esc(tr("where alerts go, and the battery alert level")), ICO.bell)}
    ${hubLink("access", tr("Access"), esc(tr("tokens, and what visitors without a token can see")), ICO.key)}
    ${hubLink("updates", tr("Updates"), esc(cfg?.version ?? "—"), ICO.update)}
    ${hubLink("site", tr("Site"), esc(tr("time zone, inverter clock, battery capacity")), ICO.site)}
    ${hubLink("storage", tr("Storage"), esc(tr("how much history is kept, and how often it is saved")), ICO.storage)}
    ${hubLink("help", tr("Help"), esc(tr("report a problem, device summary, API description")), ICO.help)}
    ${setup?.completed || !setup ? hubLink("setup", tr("Setup"),
        esc(left ? tr("{n} need attention", { n: left }) : tr("the first-run checks and choices, again")), ICO.setup) : ""}
  </ul>`;
}

// loadCfg: GET /config, kept in S.cfg (null when it cannot be read).
export async function loadCfg() {
  if (S.cfg) return S.cfg;
  try {
    const r = await apiFetch("/config");
    if (r.ok) S.cfg = await r.json();
  } catch { /* pages show "—" */ }
  return S.cfg;
}

// loadSettings: GET /settings (null when it cannot be read).
export async function loadSettings() {
  const sets = await readSettings();
  if (sets !== undefined) knownSettings = sets;
  return sets ?? null;
}

// knownSettings: the last answer (null: none, or refused), for a page
// drawn before the next one.
/** @type {any} */
export let knownSettings = null;

// readSettings: undefined when the service does not answer.
async function readSettings() {
  try {
    const r = await apiFetch("/settings");
    if (r.status === 401 && S.token) { gate(tr("the token was rejected — sign in again")); return null; }
    return r.ok ? await r.json() : null;
  } catch { return undefined; /* the panel says it cannot load */ }
}

// activityNav switches between the change log and the raw messages.
export function activityNav(cur) {
  const a = (route, label) => `<a href="#/${route}" ${route === cur ? 'aria-current="page"' : ""}>${esc(label)}</a>`;
  return `<nav class="subnav" aria-label="${esc(tr("Activity"))}">${a("activity", tr("Changes"))}${a("notices", tr("Notices"))}${a("messages", tr("Raw messages"))}</nav>`;
}

// ---------- notices (D-030) ----------

const NOTICE_KIND = { info: "ok", warning: "warn", critical: "err" };

// renderNotices: every notice that was news — foxess-local's own and
// automations' — newest first (the last 100).
export async function renderNotices() {
  let list = null;
  try {
    const r = await apiFetch("/notices?limit=100");
    if (r.ok) list = (await r.json()).notices;
  } catch { /* shown as unavailable */ }
  let lastDay = "";
  const items = (list ?? []).map((n) => {
    const day = dayLabel(n.ts);
    const head = day !== lastDay ? `<li class="day">${esc(day)}</li>` : "";
    lastDay = day;
    return `${head}<li class="item">
      <span class="item-mark ${NOTICE_KIND[n.severity] ?? "warn"}" aria-hidden="true"></span>
      <div class="item-main">
        <div class="item-title">${esc(n.title)}</div>
        ${n.message ? `<div class="small">${linkText(n.message)}</div>` : ""}
        <div class="item-meta muted small"><time datetime="${esc(n.ts)}" title="${esc(fmtTime(n.ts))}">${fmtAgo(n.ts)}</time> · ${esc(n.origin)}</div>
      </div>
    </li>`;
  }).join("");
  return `
  ${pageHead(tr("Notices"), esc(tr("Every notice from foxess-local and from automations, newest first, whether or not a notification target is set.")))}
  ${activityNav("notices")}
  <ul class="list">${list === null ? `<li class="empty muted">${esc(tr("The notices could not be loaded."))}</li>` : items || `<li class="empty muted">${esc(tr("No notices."))}</li>`}</ul>`;
}

// msgStatus is a message's status chip: what happened to the frame, the
// full policy / routing reason in the tooltip. A plain forwarded frame
// gets none.
export function msgStatus(m) {
  const r = m.reason ?? "";
  let txt = "", cls = "";
  if (m.decision === "dropped") [txt, cls] = [tr("blocked"), "err"];
  else if (m.decision === "injected") txt = tr("sent by the app") + (m.origin ? ` (${m.origin})` : "");
  else if (m.decision === "residue") [txt, cls] = [tr("partial frame"), "warn"];
  else if (r.includes("kept from the cloud")) txt = tr("kept from the cloud");
  else if (r.startsWith("mode:telemetry_only read:")) [txt, cls] = [tr("relayed (read-only)"), "ok"];
  if (!txt) return "";
  return `<span class="chip ${cls}"${r ? ` title="${esc(r)}"` : ""}>${esc(txt)}</span>`;
}

// FW_COMPONENT: the firmware components an upgrade task names
export const FW_COMPONENT = { master: tr("master"), slave: tr("slave"), manager: tr("manager"), datalogger: tr("datalogger") };

// msgFirmware: a readable line for a firmware upgrade task or in-band
// firmware announcement (profile §6), "" for any other frame. The task's
// address is the file the dongle would download (a link, https only).
export function msgFirmware(m) {
  let d;
  try { d = JSON.parse(m.summary ?? "null"); } catch { return ""; }
  const t = d?.firmware_task, p = d?.firmware_push;
  if (t) {
    const url = typeof t.url === "string" && t.url.startsWith("https://") ? t.url : "";
    return `<p class="small fw-task"><strong>${esc(tr("Firmware update task"))}</strong>: ${esc(tr("{component} firmware {file}, {size} bytes, CRC {crc}", {
      component: FW_COMPONENT[t.component] ?? t.component, file: t.filename, size: t.size, crc: t.crc,
    }))}${url ? `<br>${esc(tr("Download address"))}: <a href="${esc(url)}" target="_blank" rel="noopener noreferrer" class="mono">${esc(url)}</a>` : ""}</p>`;
  }
  if (p) {
    return `<p class="small fw-task"><strong>${esc(tr("Firmware push"))}</strong>: ${esc(tr("{file}, {size} bytes, CRC {crc}", { file: p.name, size: p.size, crc: p.crc }))}</p>`;
  }
  return "";
}

// ---------- device scan (F8, read-only) ----------

