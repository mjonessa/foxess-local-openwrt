// @ts-check
import { feedView } from "./feedview.js";
import { hooks } from "./hooks.js";
import { locale, tr } from "./i18n.js";
import { draftGroups } from "./profileform.js";
import { FORWARD_NAME, EPS_MEDIAN_N, SETTING_LABEL, SETTING_PATHS, loadQuirks } from "./shared.js";

// app.js — foxesslocal operator UI (plan 2, task 11).
//
// htmx 4.0.1 + the htmx-4 hx-sse extension (vendored; pinned in
// internal/web/vendor.txt). Consumes /api/v1 only (C-005); the HTML
// itself carries no data — every datum is an authenticated API call.
//
// No inline handlers or styles (the CSP has no 'unsafe-inline'): all
// interactions are delegated listeners + data-action / data-cmd
// attributes. Commands are typed JSON under the strict CSP (no
// 'unsafe-eval'): htmx 4 evaluates js: attribute content via
// new Function, which the CSP blocks — so no js: anywhere. Instead:
//   - static bodies: plain JSON in hx-vals (htmx JSON.parses it, no
//     eval) — e.g. the work-mode buttons;
//   - dynamic bodies: named form fields (htmx collects them) + the
//     hx-encoding="json" marker; the htmx:before:request hook turns
//     the collected values into the typed JSON body (htmx 4 has no
//     built-in JSON encoding — its default body is URLSearchParams).


// feed: what the page shows of the live stream — a brief reconnect (a
// tab coming back to the foreground) never flashes a warning.
export const feed = feedView();
let feedTimer = null;

// API is the API's path, relative to the page: the UI also works behind
// a reverse proxy under a path prefix (/foxess/ → /foxess/api/v1). A
// path, not a URL: the htmx hooks compare it with request paths.
export const API = new URL("api/v1", document.baseURI).pathname;
const TOKEN_KEY = "fl.token";

export const IMMEDIATE_MODES = ["self-use", "feed-in"];
export const SCHED_MODES = ["self-use", "feed-in", "backup", "peak-shaving", "power-station", "force-charge", "force-discharge"];
export const FRAME_TYPES = ["telemetry-150", "keepalive-135", "snap01", "snap02", "snap04", "snap60", "snap61", "snap65", "rssi", "modbus-read", "modbus-write", "modbus-read-response", "write-ack", "registration", "firmware-metadata", "firmware-chunk", "unknown"];
export const ROLES = ["read-only", "standard", "expert", "installer", "full-read-only"];

// storedToken: the remembered token (this device), else this tab's.
function storedToken() {
  for (const st of [localStorage, sessionStorage]) {
    try {
      const v = st.getItem(TOKEN_KEY);
      if (v) return v;
    } catch { /* blocked */ }
  }
  return "";
}

// tokenRemembered: whether the current token is kept on this device.
function tokenRemembered() {
  try { return !!localStorage.getItem(TOKEN_KEY); } catch { return false; }
}

export const S = {
  token: storedToken(),
  state: null,           // full state (GET /state or a config event payload)
  forwardMode: null,     // {mode}
  feed: "—",             // live-stream state (connected | connecting… | reconnecting… | …)
  nowWindow: loadPref("fl.nowWindow", ["now", "5m", "30m"], "now"), // Now panel: instant or a trailing average
  avg: null,             // GET /power/average payload (averaged Now)
  histRange: loadPref("fl.histRange", ["1h", "6h", "24h", "72h", "7d", "30d"], "24h"), // dashboard history range
  public: false,          // unauthenticated public session (spec §5.5)
  epsSeen: false,        // the EPS port has supplied power (backup branch shown)
  pvSeen: false,         // DC solar generated in a live reading (state.present.pv covers the rest)
  m2Seen: false,         // the second CT read power live (state.present.meter2 covers the rest)
  epsRing: [],           // the last EPS_MEDIAN_N live backup-port readings (quirk eps_dropouts)
  quirks: {},            // id → on (GET /quirks)
  cfg: null,             // GET /config
  pageVersion: null,     // the version this page's code came from (first GET /config)
  reloadPending: false,  // another version is answering: the page reloads into it
  shownRoute: null,      // the route #view shows (a new one scrolls to the top)
  offlineSince: null,    // display ts of the last connection:offline
  cmdBusy: 0,            // in-flight command count (PUT/POST/DELETE only)
  busyWatchdog: null,    // timer that force-clears a stuck busy state
  roleLocked: new Map(), // cmd -> required role (sticky until sign-out)
  audit: { items: [], before: null, exhausted: false, stale: false },
  auditFilters: { source: "", action: "" },
  messages: { items: [], before: null, exhausted: false },
  msgFilters: { dir: "", frame: "" },
  /** @type {{id: string, name: string, description: string, groups: any[]} | null} */
  profileEdit: null,     // the schedule profile the Schedule form edits
};

// ---------- helpers ----------

// loadPref/savePref: per-browser conveniences only — storage can be
// unavailable (private mode, blocked site data); the page works without it.
function loadPref(key, allowed, dflt) {
  try {
    const v = localStorage.getItem(key);
    return allowed.includes(v) ? v : dflt;
  } catch {
    return dflt;
  }
}
export function savePref(key, v) {
  try { localStorage.setItem(key, v); } catch { /* not persisted */ }
}

/** @type {(sel: string, root?: ParentNode) => any} */
export const $ = (sel, root = document) => root.querySelector(sel);
/** @type {(id: string) => any} */
export const byId = (id) => document.getElementById(id);

export function esc(s) {
  return String(s).replace(/[&<>"']/g, (c) => (
    { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]
  ));
}

// linkText escapes, then turns plain http(s) URLs into external links
// (a notice's message carries the firmware download address, which the
// operator should be able to open).
export function linkText(s) {
  return esc(s).replace(/https?:\/\/[^\s<>"']+/g,
    (u) => `<a href="${u}" target="_blank" rel="noopener noreferrer" class="mono">${u}</a>`);
}

const fmtW = (v) => (v == null ? "—" : (v > 0 ? "+" : "") + v + " W");
export const fmtV = (v) => (v == null ? "—" : v.toFixed(2) + " V");
const fmtWh = (v) => (v == null ? "—" : (v / 1000).toFixed(2) + " kWh");
export const fmtBytes = (n) => (n == null ? "—" : n + " B");
export const fmtTime = (s) => (s ? new Date(s).toLocaleString(locale()) : "—");
export const fmtRole = (r) => (r == null ? tr("cloud") : r);

export async function apiFetch(path, init = {}) {
  const headers = { ...(init.headers || {}) };
  if (S.token) headers.Authorization = "Bearer " + S.token;
  return fetch(API + path, { ...init, headers });
}

export async function problemOf(resp) {
  try { return await resp.json(); }
  catch { return { code: "unknown", title: resp.statusText, status: resp.status }; }
}

// ---------- toasts (fixed reserved region — no reflow) ----------

export function toast(msg, kind = "info", detail) {
  const box = byId("toasts");
  const t = document.createElement("div");
  t.className = "toast " + kind;
  t.textContent = msg;
  if (detail) {
    const d = document.createElement("div");
    d.className = "toast-detail";
    d.innerHTML = linkText(detail);
    t.appendChild(d);
  }
  box.appendChild(t);
  while (box.children.length > 5) box.firstChild.remove();
  setTimeout(() => {
    t.classList.add("out");
    setTimeout(() => t.remove(), 320);
  }, 6000);
}

// ---------- gate / login ----------

export function authed() { return S.token !== "" || S.public; }

// dashOnly: a tokenless session sees the dashboard alone, without the
// page tabs, unless the server allows every page ([access]
// public_all_pages). The server enforces it too (401 on the rest).
export function dashOnly() { return S.public && !S.cfg?.public_all_pages; }

// paintNav shows or hides the page tabs for the session.
function paintNav() {
  const only = dashOnly();
  byId("tabs").hidden = only;
  byId("tabbar").hidden = only;
  byId("app").classList.toggle("dash-only", only);
}

// The token lives in this tab's session, or — "Keep me signed in on this
// device" — in localStorage until signing out. Storage can be blocked
// (private windows): then it lasts as long as the page.
export function setToken(t, remember = tokenRemembered()) {
  S.token = t;
  for (const st of [localStorage, sessionStorage]) {
    try { st.removeItem(TOKEN_KEY); } catch { /* blocked */ }
  }
  if (!t) return;
  try { (remember ? localStorage : sessionStorage).setItem(TOKEN_KEY, t); } catch { /* not persisted */ }
}

export function gate(msg) {
  teardownSSE();
  hooks.stopHistTimer();
  hooks.stopFreshTimer();
  hooks.stopSocTimer();
  hooks.stopAvgTimer();
  S.state = null;
  S.public = false;
  S.forwardMode = null;
  S.cfg = null;
  S.offlineSince = null;
  S.cmdBusy = 0;
  clearTimeout(S.busyWatchdog);
  hooks.renderPending = false;
  setBusy(false);
  S.feed = "—";
  feed.reset();
  paintFeed();
  byId("forward-badge").textContent = tr("cloud: {mode}", { mode: "—" });
  byId("forward-badge").className = "badge";
  byId("public-badge").hidden = true;
  byId("banner-inverter").hidden = true;
  byId("banner-feed").hidden = true;
  byId("app").hidden = true;
  byId("app").setAttribute("inert", "");
  byId("gate-msg").textContent = msg || "";
  byId("gate").hidden = false;
  openLogin();
}

export function openLogin() {
  byId("login-error").textContent = "";
  byId("login-token").value = "";
  byId("dlg-login").showModal();
  byId("login-token").focus();
}

export async function signOut() {
  setToken("");
  S.roleLocked.clear();
  if (await probePublic()) return;
  gate(tr("signed out — sign in to continue"));
}

// probePublic: check unauthenticated read-only access (spec §5.5 — the
// config flag `[access] public_read_only`, default on). Returns true when the dashboard is
// viewable without a token.
export async function probePublic() {
  S.public = false;
  try {
    const resp = await fetch(API + "/state");
    if (resp.ok) {
      S.public = true;
      S.state = await resp.json();
      S.forwardMode = { mode: S.state.forward_mode };
      // the page set depends on public_all_pages: know it before the
      // first paint (unknown keeps the dashboard alone)
      try {
        const c = await fetch(API + "/config");
        S.cfg = c.ok ? await c.json() : null;
      } catch { S.cfg = null; }
      enterApp();
      return true;
    }
  } catch {
    // unreachable — fall through to the gate
  }
  return false;
}

export function enterApp() {
  byId("dlg-login").close();
  byId("gate").hidden = true;
  const app = byId("app");
  app.hidden = false;
  app.removeAttribute("inert");
  setOnline(S.state?.online);
  renderForwardBadge();
  byId("public-badge").hidden = !S.public;
  const sb = byId("signout");
  sb.textContent = S.public ? tr("sign in") : tr("sign out");
  sb.dataset.action = S.public ? "sign-in" : "sign-out";
  paintNav();
  if (!location.hash || dashOnly()) history.replaceState(null, "", "#/dashboard");
  hooks.render();
  connectSSE();
  refreshMeta();
  refreshUpdateBadge();
  loadQuirks();
  setInterval(() => refreshUpdateBadge(), 30 * 60 * 1000);
  maybeStartSetup();
}

// maybeStartSetup opens the setup wizard once per browser session for an
// installer whose setup is not finished (F12). The UI cannot see a
// token's role, so it asks: GET /setup answers installers (and, not
// writable, full-read-only tokens).
async function maybeStartSetup() {
  if (S.public || hooks.routeName() === "setup") return;
  try {
    if (sessionStorage.getItem("fl.setupOffered")) return;
  } catch { /* storage blocked: offer every time */ }
  const r = await apiFetch("/setup");
  if (!r.ok) return;
  const s = await r.json();
  if (s.completed || s.writable === false) return; // a full-read-only token cannot finish it
  try { sessionStorage.setItem("fl.setupOffered", "1"); } catch { /* best effort */ }
  location.hash = "#/setup";
}

async function tryLogin(t) {
  const resp = await fetch(API + "/state", { headers: { Authorization: "Bearer " + t } });
  if (resp.status === 401 || !resp.ok) return false;
  setToken(t, byId("login-remember")?.checked ?? true);
  S.public = false; // signed in from a tokenless session: full UI
  S.state = await resp.json();
  S.forwardMode = { mode: S.state.forward_mode };
  enterApp();
  return true;
}

export async function loginSubmit() {
  const t = byId("login-token").value.trim();
  const errEl = byId("login-error");
  if (!t) { errEl.textContent = tr("enter a token"); return; }
  errEl.textContent = "";
  let ok = false;
  try { ok = await tryLogin(t); }
  catch { ok = false; }
  if (!ok) {
    setToken("");
    errEl.textContent = tr("that token was rejected — create one under System → Access (installer role)");
    byId("login-token").select();
  }
}

// ---------- htmx request plumbing ----------

// Every htmx request carries the token (header — the UI never uses
// ?token=; the header works on every endpoint, SSE connect included).
// body spec per command: field name -> "int" (coerced) | "num" |
// "string" | "bool" (a checkbox: present = true).
// "schedule" is nested (groups[]) and handled by scheduleBody.
export const BODY_SPECS = {
  limits: { import_w: "int", export_w: "int" },
  "current-limits": { import_current_a: "num", export_current_a: "num" },
  "port-limits": { load_limit_w: "int", generation_limit_w: "int" },
  "battery-currents": { max_charge_current_a: "num", max_discharge_current_a: "num" },
  "power-limit": { power_limit_pct: "int" },
  "eps-mode": { eps_mode: "string" },
  "meter-comp": { w: "int" },
  forward: { mode: "string" },
  "maint-open": { duration: "string", capture: "bool" },
  "syn-open": { duration: "string", capture: "bool" },
  tokens: { name: "string", role: "string" },
};

function cmdOf(elt) {
  return elt?.dataset?.cmd ?? elt?.closest("form")?.dataset?.cmd ?? null;
}

// jsonBody builds the typed command body for a json-marked request
// (no eval — static hx-vals JSON is parsed by htmx itself; form
// fields arrive as strings and are coerced per the body spec).
// the schedule body most recently sent: the PUT read-back omits the
// writable-but-unechoed export/import limits, so the success handler takes them
// from here (see the /schedule branch of the response listener).
let lastSchedReq = null;

function jsonBody(ctx) {
  const el = ctx.sourceElement;
  if (el?.hasAttribute("hx-vals")) return ctx.vals ?? null; // static JSON
  const f = el?.matches("form") ? el : el?.closest("form");
  if (!f) return null;
  const cmd = cmdOf(el);
  if (cmd === "schedule") return (lastSchedReq = hooks.scheduleBody(f));
  const spec = BODY_SPECS[cmd];
  if (!spec) return null;
  const vals = ctx.request.body;
  const out = {};
  for (const [k, t] of Object.entries(spec)) {
    const v = vals?.get?.(k);
    if (t === "bool") { out[k] = v != null; continue; }
    if (v == null) return null;
    out[k] = t === "int" ? Math.trunc(Number(v)) : t === "num" ? Number(v) : v;
    if ((t === "int" || t === "num") && Number.isNaN(out[k])) return null;
  }
  return out;
}

document.body.addEventListener("htmx:config:request", (e) => {
  const ctx = e.detail.ctx;
  if (S.token) ctx.request.headers.Authorization = "Bearer " + S.token;
});

// Typed JSON commands: htmx 4 has no built-in JSON encoding (its
// default body is URLSearchParams, which it (re)builds after
// config:request), so the body must be finalized at
// htmx:before:request — htmx passes the request object straight to
// fetch() right after that event.
document.body.addEventListener("htmx:before:request", (e) => {
  const ctx = e.detail.ctx;
  const el = ctx.sourceElement;
  if (!cmdOf(el) || el?.getAttribute("hx-encoding") !== "json") return;
  const body = jsonBody(ctx);
  if (body !== null) {
    ctx.request.body = JSON.stringify(body);
    ctx.request.headers["Content-Type"] = "application/json";
  }
});

// In-flight tracking: commands only (PUT/POST/DELETE under /api/v1).
// SSE connects are long-lived GETs — never counted (htmx:finally fires
// on their teardown, long after the command window).
function isCmd(ctx) {
  const m = ctx.request.method;
  return (m === "PUT" || m === "POST" || m === "DELETE") &&
    ctx.request.action.startsWith(API + "/");
}

document.body.addEventListener("htmx:before:request", (e) => {
  const ctx = e.detail.ctx;
  if (!isCmd(ctx) || ctx._cmdCounted) return; // count each request once
  ctx._cmdCounted = true;
  S.cmdBusy++;
  setBusy(true);
  // Safety net: htmx:finally:request is dispatched on the source
  // element; if that element is detached before the request settles
  // the event never reaches this listener and the count would stick.
  // (hooks.render() is gated on cmdBusy precisely to keep the element
  // attached — this watchdog covers everything else.)
  clearTimeout(S.busyWatchdog);
  S.busyWatchdog = setTimeout(() => {
    S.cmdBusy = 0;
    setBusy(false);
    hooks.renderNow();
  }, 15000);
});

document.body.addEventListener("htmx:finally:request", (e) => {
  const ctx = e.detail.ctx;
  if (!isCmd(ctx) || !ctx._cmdCounted) return;
  ctx._cmdCounted = false;
  S.cmdBusy = Math.max(0, S.cmdBusy - 1);
  if (S.cmdBusy === 0) {
    clearTimeout(S.busyWatchdog);
    hooks.renderNow(); // apply the render deferred while the command ran
  }
  setBusy(S.cmdBusy > 0);
});

export function setBusy(on) {
  document.body.classList.toggle("busy", on);
  const view = byId("view");
  if (on) view.setAttribute("aria-busy", "true");
  else view.removeAttribute("aria-busy");
  for (const b of view.querySelectorAll("[data-cmd]")) b.disabled = on;
  applyRoleLocks(view);
}

export function applyRoleLocks(root) {
  for (const b of root.querySelectorAll("[data-cmd]")) {
    const need = S.roleLocked.get(b.dataset.cmd);
    if (need) {
      b.disabled = true;
      b.title = tr("requires role: {role}", { role: need });
    }
  }
}

// ---------- errors (RFC 7807) ----------

export const CODE_TEXT = {
  unauthorized: () => tr("the token was rejected"),
  write_budget: (p) => tr("this setting has used its write budget — protecting the inverter's memory; try again later") + (p.detail?.includes("next allowed at") ? ` (${tr("after {time}", { time: p.detail.replace(/.*next allowed at /, "").replace(/\)$/, "") })})` : ""),
  insufficient_space: (p) => tr("not enough free disk space for the update") + (p.detail ? ` (${p.detail.replace(/^update: [^:]*: /, "")})` : ""),
  insufficient_role: (p) => tr("requires role {need} (your token: {have})", { need: p.required_role, have: p.token_role }),
  not_found: () => tr("not found"),
  invalid_value: (p) => (p.errors?.length ? p.errors.map((er) => er.field + ": " + er.message).join(" · ") : tr("invalid value")),
  schedule_overlap: () => tr("partially overlapping enabled windows (containment and adjacency are legal)"),
  schedule_changed: () => tr("the schedule was changed somewhere else in the meantime — nothing was saved; Reset shows it as it is now"),
  command_in_flight: () => tr("a command is already in flight — wait for it to complete"),
  conflict: () => tr("conflict — the state no longer matches; the list was refreshed"),
  inverter_offline: () => tr("the inverter is offline — the command was not sent"),
  command_failed: (p) => p.inverter_exception != null
    ? refusedText(p)
    : tr("no read-back from the inverter (applied: {applied})", { applied: p.applied == null ? tr("unknown") : p.applied }),
  internal: () => tr("internal server error"),
  update_not_possible: (p) => tr("this installation cannot update itself:") + " " + (p.detail ?? ""),
  update_not_available: () => tr("already on the latest release"),
  update_verification_failed: (p) => tr("the download failed verification and was not installed:") + " " + (p.detail ?? ""),
  update_failed: (p) => tr("update failed:") + " " + (p.detail ?? ""),
  write_unsupported: (p) => p.reason === "not_supported"
    ? tr("this inverter does not support that setting")
    : tr("this setting is not mapped for this inverter model yet — sharing a device summary helps us add it"),
  write_unverified: () => tr("untested on this inverter model / firmware — an installer can enable untested writes on the control tab"),
  device_not_identified: () => tr("the inverter has not been identified yet — try again in a minute"),
  override_held: () => tr("another token holds the schedule override"),
  checks_failing: () => tr("a plausibility check is failing for this setting — the register map looks wrong, so writes are blocked"),
};

// Modbus exception names (the codes an inverter answers a write with).
const MODBUS_EXCEPTION = {
  1: tr("illegal function"),
  2: tr("illegal data address"),
  3: tr("illegal data value"),
  4: tr("device failure"),
  6: tr("device busy"),
};

// refusedText: the inverter answered a write with a Modbus exception —
// say so, which one, and whether earlier writes of the command (a
// schedule save is several) had already landed.
function refusedText(p) {
  const code = p.inverter_exception;
  const name = MODBUS_EXCEPTION[code];
  let s = name
    ? tr("the inverter refused the change (Modbus exception {code}: {name})", { code, name })
    : tr("the inverter refused the change (Modbus exception {code})", { code });
  if (p.applied === "partial") s += " — " + tr("part of it was already written; reload to see what the inverter holds");
  else s += " — " + tr("nothing was changed");
  return s;
}

document.body.addEventListener("htmx:response:error", (e) => {
  const ctx = e.detail.ctx;
  if (isCmd(ctx)) S.audit.stale = true; // the failure audited a row too
  let p = { code: "unknown", title: tr("request failed"), status: ctx.response.status };
  try { p = JSON.parse(ctx.text); }
  catch { /* non-JSON error body */ }
  if (ctx.response.status === 401) {
    gate(tr("unauthorized — the token was rejected; sign in again"));
    return;
  }
  const cmd = ctx.sourceElement?.dataset?.cmd;
  if (p.code === "insufficient_role" && cmd) {
    S.roleLocked.set(cmd, p.required_role);
    applyRoleLocks(byId("view"));
  }
  if (p.code === "schedule_changed") refreshState(); // what Reset then shows
  const warn = p.code === "command_in_flight" || p.code === "inverter_offline" || p.code === "schedule_changed";
  toast(`${p.code}: ${CODE_TEXT[p.code] ? CODE_TEXT[p.code](p) : p.title}`, warn ? "warn" : "error");
});

// ---------- success (read-back / model update) ----------

document.body.addEventListener("htmx:after:request", (e) => {
  const ctx = e.detail.ctx;
  if (ctx.response.status >= 400) return;
  // a command wrote an audit row: the Activity page must not keep
  // showing the list it fetched before the command ran
  if (isCmd(ctx)) S.audit.stale = true;
  const path = ctx.request.action.replace(location.origin, "");
  let body = null;
  try { body = ctx.text ? JSON.parse(ctx.text) : null; }
  catch { /* 204 */ }

  if (path === API + "/work-mode" && body) {
    S.state.work_mode = body.work_mode;
    toast(tr("work mode confirmed: {mode}", { mode: body.work_mode }));
  } else if (path === API + "/limits" && body) {
    S.state.limits = { ...S.state.limits, ...body }; // keep the read-only current limits
    toast(tr("limits confirmed: import {imp} W · export {exp} W", { imp: body.import_w, exp: body.export_w }));
  } else if (SETTING_PATHS.includes(path.slice(API.length)) && body) {
    if (body.eps_mode) S.state.eps_mode = body.eps_mode;
    S.state.limits = { ...S.state.limits, ...body };
    toast(tr("confirmed:") + " " + Object.entries(body).map(([k, v]) => `${SETTING_LABEL[k] ?? k} ${v}`).join(" · "));
  } else if (path === API + "/meter-compensation" && body) {
    S.state.meter_compensation_w = body.w;
    toast(tr("meter compensation confirmed: {w} W", { w: body.w }));
  } else if (path === API + "/schedule" && body) {
    // The read-back omits the GET-only group fields (default, import/export
    // limits, pv): replacing state with it degrades the re-render — a lost
    // default flag demotes the all-day group to a window card and drops the
    // "otherwise" legend. Merge per group instead; export_limit_w and
    // import_limit_w are writable but unechoed, so take them from what
    // the request carried.
    const prev = new Map((S.state.schedule?.groups ?? []).map((g) => [g.index, g]));
    S.state.schedule = {
      ...body,
      groups: body.groups.map((g) => {
        const sent = lastSchedReq?.groups?.find((x) => x.index === g.index);
        const merged = { ...prev.get(g.index), ...g };
        if (sent && sent.export_limit_w != null) merged.export_limit_w = sent.export_limit_w;
        if (sent && sent.import_limit_w != null) merged.import_limit_w = sent.import_limit_w;
        return merged;
      }),
    };
    // an edit is over when the schedule is saved to the inverter: the
    // Schedule page is live again, not a profile being edited
    if (S.profileEdit) S.profileEdit = null;
    toast(tr("schedule confirmed (read-back)"));
  } else if (path === API + "/forward-mode" && body) {
    S.forwardMode = body;
    if (S.state) S.state.forward_mode = body.mode;
    renderForwardBadge();
    toast(tr("cloud forwarding: {mode} — the inverter reconnects under it within seconds", { mode: body.mode }));
  } else if (path === API + "/maintenance" && body) {
    toast(body.active
      ? tr("maintenance window open (until {time})", { time: fmtTime(body.expires_at) })
      : tr("maintenance window closed"));
  } else if (path === API + "/synthetic-ack" && body) {
    toast(body.active
      ? tr("synthetic-ack window open (until {time})", { time: fmtTime(body.expires_at) })
      : tr("synthetic-ack window closed"));
  } else if (path === API + "/update/apply") {
    toast(tr("updating to {to} — the app restarts; this page reloads by itself when it is back", { to: body?.to ?? tr("the new release") }));
  } else if (path === API + "/update/check") {
    toast(body?.available ? tr("update available: {v}", { v: body.latest }) : tr("no newer release"));
    if (body) refreshUpdateBadge(body);
  } else if (path === API + "/write-budget/reset" && body) {
    S.state.write_budget = body.write_budget;
    toast(tr("write budget refilled"));
  } else if (path === API + "/write-override") {
    toast(body?.granted ? tr("untested writes enabled for this exact inverter") : tr("untested writes disabled"));
  } else if (path === API + "/config/tokens" && body) {
    if (body.token) openTokenReveal(body.token);
  }
  hooks.render();
});

// ---------- confirmations (data-confirm → custom dialog) ----------
// The htmx:confirm js: expression would need new Function (blocked by
// the CSP), so confirms ride the capture phase instead: stop the
// htmx-triggered request, show the dialog, then re-dispatch the
// action (with a skip flag) to let htmx issue it.

export function confirmDlg(title, body, okLabel = tr("confirm")) {
  return new Promise((resolve) => {
    byId("confirm-title").textContent = title;
    byId("confirm-body").textContent = body;
    byId("confirm-ok").textContent = okLabel;
    byId("dlg-confirm").returnValue = "";
    byId("dlg-confirm").showModal();
    byId("dlg-confirm")._resolve = resolve;
  });
}

byId("dlg-confirm").addEventListener("close", (e) => {
  const r = e.target._resolve;
  e.target._resolve = null;
  r?.(e.target.returnValue === "ok");
});

const CONFIRMS = {
  forward: (elt) => {
    const mode = document.querySelector('#forward-form input[name="mode"]:checked')?.value;
    if (mode !== "off") return Promise.resolve(true);
    return confirmDlg(
      tr("switch cloud forwarding to off?"),
      tr("The egress gate blocks the inverter's cloud channel entirely (the cloud goes dark; local telemetry and control continue)."),
      tr("switch to off"));
  },
  maintOpen: () => confirmDlg(
    tr("open the maintenance window?"),
    tr("Unfettered bidirectional comms until the deadline: the cloud may do anything, including firmware pushes. The configured mode is restored at the deadline."),
    tr("open")),
  maintClose: () => confirmDlg(
    tr("close the maintenance window?"),
    tr("The configured cloud-forwarding mode is restored immediately."),
    tr("close")),
  synOpen: () => confirmDlg(
    tr("open the synthetic-ack window?"),
    tr("The cloud is told its write applied although nothing changed on the inverter, so the requests that follow a real write are emitted and captured. Capped at 15 minutes; every open and close is audited."),
    tr("open")),
  synClose: () => confirmDlg(
    tr("close the synthetic-ack window?"),
    tr("Synthetic successes stop; the cloud's writes are dropped again."),
    tr("close")),
  writeOverride: () => confirmDlg(
    tr("enable UNTESTED writes on this inverter?"),
    tr("The settings this app writes have not been verified on this inverter model and firmware. A write could go to a register that means something different here and misconfigure the inverter: limits, battery or grid behaviour. Only continue if you can watch the inverter and undo a change from its own app or display. The permission applies to this exact model and firmware only; any firmware change withdraws it. Every change is audited."),
    tr("I accept the risk — enable")),
  updateApply: (elt) => confirmDlg(
    tr("update to {to}?", { to: elt.dataset.to ?? tr("the latest release") }),
    tr("The new version is downloaded, its signature checked, and the app restarts into it (about a minute without live data). If it fails to start, the previous version is restored automatically."),
    tr("update")),
  budgetReset: () => confirmDlg(
    tr("reset the write budget?"),
    tr("Every setting may change up to its limit in a row again. The budget protects the inverter's memory: reset it only when the spent changes did not reach the inverter, or you know the extra writes are worth it."),
    tr("reset")),
  writeOverrideRevoke: () => confirmDlg(
    tr("disable untested writes?"),
    tr("Writes return to verified-only for this inverter."),
    tr("disable")),
  epsMode: () => {
    const m = document.querySelector('#eps-form input[name="eps_mode"]:checked')?.value;
    return confirmDlg(
      tr("switch the backup port to {mode} mode?", { mode: m === "ups" ? "UPS" : "EPS" }),
      tr("The circuits on the backup (EPS) port may lose power briefly while the inverter changes over.") + " " +
      (m === "ups"
        ? tr("UPS mode switches them to the battery within milliseconds when the grid fails.")
        : tr("EPS mode switches them over more slowly (about a second or more) when the grid fails — sensitive equipment may restart.")),
      tr("switch"));
  },
  tokenRevoke: (elt) => confirmDlg(
    tr("revoke this token?"),
    tr("Token \"{name}\" ({role}) is rejected from its next request.", { name: elt.dataset.name ?? "?", role: elt.dataset.role ?? "?" }),
    tr("revoke")),
};

async function confirmGate(kind, elt, redo) {
  let ok = true;
  try { ok = CONFIRMS[kind] ? await CONFIRMS[kind](elt) : true; }
  catch { ok = false; }
  if (ok) redo();
}

// capture phase: runs before htmx's bubble-phase request wiring, so
// the request is held until the dialog resolves.
document.addEventListener("click", (e) => {
  const elt = e.target.closest("[data-confirm]");
  // a confirming form is the submit handler's: a click inside it (a
  // radio, its submit button) must reach the form as usual
  if (!elt || elt instanceof HTMLFormElement || elt.dataset.confirming) return;
  e.preventDefault();
  e.stopPropagation();
  confirmGate(elt.dataset.confirm, elt, () => {
    elt.dataset.confirming = "1";
    /** @type {any} */ (elt).click(); // re-dispatch: htmx issues the request this time
    delete elt.dataset.confirming;
  });
}, true);

document.addEventListener("submit", (e) => {
  const f = /** @type {any} */ (e.target);
  const elt = e.submitter ?? f.querySelector("[data-confirm]");
  if (!f.matches("[data-confirm]") && !elt?.dataset?.confirm) return;
  if (elt?.dataset?.confirming) return;
  e.preventDefault();
  e.stopPropagation();
  const kind = (f.matches("[data-confirm]") ? f : elt).dataset.confirm;
  confirmGate(kind, elt ?? f, () => {
    const skip = elt ?? f;
    skip.dataset.confirming = "1";
    f.requestSubmit(e.submitter ?? undefined);
    delete skip.dataset.confirming;
  });
}, true);

// ---------- one-time token reveal ----------

export let lastToken = "";

function openTokenReveal(t) {
  lastToken = t;
  byId("token-plaintext").textContent = t;
  byId("dlg-token").showModal();
}

// ---------- SSE (live feed) ----------

let sseEl = null;

function connectSSE() {
  teardownSSE();
  const el = document.createElement("div");
  el.setAttribute("hx-sse:connect", API + "/events");
  el.setAttribute("hx-swap", "none");
  el.setAttribute("hidden", "");
  el.setAttribute("aria-hidden", "true");
  document.body.appendChild(el);
  sseEl = el;
  // htmx 4 has no MutationObserver: wire the JS-created element
  // explicitly. The extension's default trigger "load" fires
  // immediately on process.
  htmx.process(el);
}

// Teardown: strip the connect attr (so the forced process does not
// re-establish the stream), then force-cleanup (the extension aborts
// the fetch and fires htmx:sse:close), then remove the element.
function teardownSSE() {
  if (!sseEl) return;
  sseEl.removeAttribute("hx-sse:connect");
  htmx.process(sseEl, true);
  sseEl.remove();
  sseEl = null;
}

// paintConn: the one connection indicator — the live stream and the
// inverter's data freshness folded into a single status (status colors
// are reserved for state and always ship with a word).
function paintConn() {
  const el = byId("conn");
  const txt = byId("conn-text");
  const online = S.state?.online;
  let cls = "";
  let label = "—";
  let title = "";
  const f = feed.shown(Date.now()); // a degraded feed shows after its grace (feedview.js)
  if (f && f !== "connected" && f !== "—") {
    cls = "warn";
    label = f.startsWith("connecting") ? tr("connecting…") : tr("reconnecting…");
    title = tr("live feed: {state}", { state: S.feedLabel ?? f });
  } else if (online === false) {
    cls = "err";
    label = tr("inverter offline");
    title = S.offlineSince ? tr("no inverter data since {time}", { time: fmtTime(S.offlineSince) }) : tr("no recent inverter data");
  } else if (online === true && f === "connected") {
    cls = "ok";
    label = tr("live");
    title = tr("receiving inverter data");
  }
  el.className = "conn " + cls;
  txt.textContent = label;
  el.title = title;
}

// setFeed: text is the state the code compares ("connected", …); label
// is what the page shows (translated).
function setFeed(text, label = text) {
  S.feed = text;
  S.feedLabel = label;
  feed.set(text, Date.now());
  paintFeed();
}

// paintFeed paints the indicator and the banner from the shown feed
// state, and repaints when a degraded state's grace runs out.
export function paintFeed() {
  clearTimeout(feedTimer);
  feedTimer = null;
  const now = Date.now();
  paintConn();
  const f = feed.shown(now);
  const banner = byId("banner-feed");
  const degraded = f !== "connected" && f !== "—" && authed();
  banner.hidden = !degraded;
  if (degraded) {
    banner.textContent = tr("live feed: {state} — values shown are last known until the stream recovers.", { state: S.feedLabel ?? f });
  }
  const wake = feed.wakeAt();
  if (wake !== null && wake > now) feedTimer = setTimeout(paintFeed, wake - now);
}

document.body.addEventListener("htmx:sse:before:connection", (e) => {
  const c = e.detail.connection;
  if (c.attempt === 0) setFeed("connecting…", tr("connecting…"));
  else setFeed("reconnecting…", tr("reconnecting (attempt {n})…", { n: c.attempt }));
});

document.body.addEventListener("htmx:sse:after:connection", () => {
  // a reconnect may be to a restarted, updated service: its version
  // decides whether the page reloads (checkVersion)
  const reconnect = S.feed !== "connected" && S.pageVersion;
  setFeed("connected");
  if (reconnect) {
    refreshMeta();
    hooks.checkUITag();
  }
});

document.body.addEventListener("htmx:sse:error", (e) => {
  if (!e.detail?.connection) return; // orphaned in-flight fetch from a torn-down stream
  if (e.detail.status === 401) {
    gate(tr("unauthorized — the event stream rejected the token; sign in again"));
    return;
  }
  setFeed("disconnected", tr("disconnected (retrying)"));
});

document.body.addEventListener("htmx:sse:close", (e) => {
  if (!e.detail?.connection) return; // orphaned stream already torn down
  if (authed()) setFeed("disconnected", tr("disconnected ({reason})", { reason: e.detail.reason || tr("closed") }));
});

// Named SSE events arrive as DOM events of the same name (the hx-sse
// extension dispatches on the connect element; detail = {data, id}).

function onSSE(name, fn) {
  document.body.addEventListener(name, (e) => {
    if (!authed()) return;
    let data;
    try { data = JSON.parse(e.detail.data); }
    catch { return; }
    fn(data);
  });
}

// snapshot: coalesce bursts with requestAnimationFrame (one paint per
// frame, not per frame event).
let snapPending = null;
let snapQueued = false;

function queueSnapshot(d) {
  // every reading joins the ring, also those the frame coalescing skips
  const e = d?.power?.eps_w;
  if (e != null) S.epsRing = [...S.epsRing, e].slice(-EPS_MEDIAN_N);
  snapPending = d;
  if (snapQueued) return;
  snapQueued = true;
  requestAnimationFrame(() => {
    snapQueued = false;
    const s = snapPending;
    snapPending = null;
    if (!s || !S.state) return;
    S.state.power = s.power;
    S.state.battery = { ...(S.state.battery || {}), soc_pct: s.soc_pct, soc_estimate_pct: s.soc_estimate_pct, state: s.battery_state };
    S.state.as_of = s.ts;
    if (hooks.routeName() === "dashboard") hooks.paintNow(S.state);
    if (hooks.routeName() === "inverter") { hooks.paintNow(S.state); hooks.paintLimits(S.state); }
  });
}

onSSE("snapshot", queueSnapshot);

// config: the payload carries the FULL new state — render from it,
// never re-fetch (brief rule). `changed` names the sections (the spec's
// vocabulary): a write through this app or the cloud, or a setting the
// poll found changed on the inverter itself.
const ROUTE_SECTIONS = {
  "dashboard": ["work-mode", "limits", "meter-compensation", "identity"],
  "inverter": ["work-mode", "limits", "meter-compensation", "identity", "active-mode", "schedule"],
  "schedule": ["schedule", "schedule-profiles", "identity"],
  "device": ["identity"],
};

// unsaved: the schedule form has edits that were not saved
export function unsaved() {
  return !!byId("sched-dirty")?.classList.contains("warn");
}

// editing: an unsaved edit on the page (never re-rendered away)
export function editing() {
  if (unsaved()) return true;
  const a = document.activeElement;
  return !!a && byId("view").contains(a) && a.matches("input, select, textarea");
}

onSSE("config", (d) => {
  S.state = d.state;
  const ch = d.changed ?? [];
  if (ch.includes("forward-mode")) {
    S.forwardMode = { mode: d.state.forward_mode };
    renderForwardBadge();
  }
  setOnline(d.state.online);
  hooks.paintDeviceBanner();
  const r = hooks.routeName();
  if (r === "dashboard") hooks.paintNow(S.state);
  if ((ROUTE_SECTIONS[r] ?? []).some((k) => ch.includes(k)) && !editing()) hooks.render();
});

onSSE("connection", (d) => setOnline(d.state === "online"));

// SYSTEM_TITLE: the system events' titles (the detail is the server's
// own text, which stays English).
const SYSTEM_TITLE = {
  "forward-mode-changed": tr("Cloud forwarding changed"),
  "maintenance-opened": tr("Maintenance window opened"),
  "maintenance-extended": tr("Maintenance window extended"),
  "maintenance-expired": tr("Maintenance window expired"),
  "maintenance-closed": tr("Maintenance window closed"),
  "alert": tr("Alert"),
  "gate-rule-loss": tr("Gate rules missing"),
  "gate-not-applied": tr("Gate not applied: inverter blocked"),
  "gate-files-outdated": tr("Gate files out of date"),
  "upgrade-rolled-back": tr("Upgrade rolled back"),
  "grid-lost": tr("Grid down"),
  "grid-restored": tr("Grid back"),
  "unclean-restart": tr("Restarted after an unexpected stop"),
  "battery-low": tr("Battery low"),
  "battery-forecast-low": tr("Battery running low"),
  "firmware-task": tr("The cloud requested a firmware update"),
  "firmware-saved": tr("Firmware file saved"),
  "firmware-download-failed": tr("Firmware file not saved"),
  "schedule-override-started": tr("Schedule override started"),
  "schedule-override-ended": tr("Schedule override ended"),
};

onSSE("system", (d) => {
  if (d.type === "notice") {
    // a notice kept in the list: an automation's is shown here (foxess-local's
    // own came with its own event)
    if (d.detail) toast(tr("Notice"), "info", d.detail);
    if (hooks.routeName() === "notices") hooks.render();
    return;
  }
  if (d.type.startsWith("schedule-override-")) refreshState();
  const bad = d.type.includes("failed") || d.type.includes("error");
  const warn = d.type.startsWith("battery-") || d.type === "grid-lost" || d.type === "unclean-restart" || d.type === "firmware-task";
  toast(SYSTEM_TITLE[d.type] ?? d.type, bad ? "error" : warn ? "warn" : "info", d.detail || undefined);
  if (hooks.routeName() === "maintenance" &&
      ["maintenance-opened", "maintenance-extended", "maintenance-expired", "maintenance-closed", "firmware-saved", "firmware-download-failed"].includes(d.type)) {
    hooks.render();
  }
  if (d.type === "forward-mode-changed") {
    apiFetch("/forward-mode").then((r) => (r.ok ? r.json() : null)).then((j) => {
      if (!j) return;
      S.forwardMode = j;
      if (S.state) S.state.forward_mode = j.mode;
      renderForwardBadge();
    }).catch(() => {});
  }
});

// gap/resync: the stream skipped — re-sync from the full snapshot.
onSSE("gap", (d) => {
  toast(tr("missed {n} event(s) — re-syncing", { n: d.missed }), "warn");
  refreshState();
});

onSSE("resync", () => refreshState());

async function refreshState() {
  const resp = await apiFetch("/state");
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return; }
  if (!resp.ok) return;
  S.state = await resp.json();
  hooks.paintDeviceBanner();
  if (!unsaved()) hooks.render();
}

// ---------- online / forward state (header) ----------

function setOnline(online) {
  if (S.state) S.state.online = online;
  if (online === true) S.offlineSince = null;
  else if (online === false && !S.offlineSince) S.offlineSince = new Date().toISOString();
  paintConn();
  const b = byId("banner-inverter");
  if (online == null || online) {
    b.hidden = true;
  } else {
    b.hidden = false;
    b.textContent = tr("Inverter offline since {time}. Showing the last known values; changes can't be sent until it reconnects.", { time: fmtTime(S.offlineSince) });
  }
}

function renderForwardBadge() {
  const mode = S.forwardMode?.mode;
  const el = byId("forward-badge");
  if (!mode) {
    el.textContent = tr("cloud: {mode}", { mode: "—" });
    el.className = "badge";
    return;
  }
  el.textContent = tr("cloud: {mode}", { mode: FORWARD_NAME()[mode] ?? mode.replace("_", " ") });
  el.className = "badge";
}

// refreshUpdateBadge shows a header badge, linked to Updates, while a
// newer eligible version is known (the server's last check: no network).
export async function refreshUpdateBadge(u) {
  if (!u) {
    try {
      const r = await apiFetch("/update");
      if (!r.ok) return;
      u = await r.json();
    } catch { return; }
  }
  const el = byId("update-badge");
  el.hidden = !u.available;
  if (!u.available) return;
  const long = u.latest_prerelease
    ? tr("update: {v} (prerelease)", { v: u.latest })
    : tr("update: {v}", { v: u.latest });
  // the short form is for narrow screens; the title keeps the version
  el.innerHTML = `<span class="long">${esc(long)}</span><span class="short">${esc(tr("update ↑"))}</span>`;
  el.title = long + " — " + tr("A newer version is available: see System → Updates.");
}

export async function refreshMeta() {
  try {
    const resp = await apiFetch("/config");
    if (!resp.ok) return;
    S.cfg = await resp.json();
    byId("ver").textContent = S.cfg.version;
    paintNav();
    hooks.checkVersion(S.cfg.version);
  } catch { /* non-fatal */ }
}

