// @ts-check
import { smallMultiples } from "./charts.js";
import { $, API, S, apiFetch, authed, byId, esc, feed, fmtV, gate } from "./core.js";
import { hooks } from "./hooks.js";
import { locale, tr } from "./i18n.js";
import { SCHED_TEXT } from "./schedule.js";
import { socView } from "./socview.js";
import { median } from "./shared.js";

// ---------- the wide dashboard ----------
// Two columns (the live view beside the history) need a screen at least
// WIDE_MIN_PX wide and tall enough for the whole live view: on a shorter
// one its base would sit below the fold, so the dashboard stays one
// column. fitWide measures the live view in the wide layout and keeps
// it only if it fits; the class goes on and off within one task, so the
// browser never paints the trial. It runs on each render, on a resize,
// and when the live view or a banner above it changes size.
const WIDE_MIN_PX = 1400;
const wideRO = new ResizeObserver(() => fitWide());

function fitWide() {
  const app = byId("app");
  const now = document.querySelector("#view .now");
  if (app.dataset.route !== "dashboard" || !now || window.innerWidth < WIDE_MIN_PX) {
    app.classList.remove("wide-dash");
    return;
  }
  app.classList.add("wide-dash");
  const bottom = now.getBoundingClientRect().bottom + window.scrollY + parseFloat(getComputedStyle(now).marginBottom);
  app.classList.toggle("wide-dash", bottom <= window.innerHeight);
}

export function watchWide() {
  wideRO.disconnect();
  for (const el of [byId("banner-inverter"), byId("banner-feed"), byId("banner-device"), document.querySelector("#view .now")]) {
    if (el) wideRO.observe(el);
  }
  fitWide();
}

window.addEventListener("resize", fitWide);

// ---------- dashboard (2026-11-16 redesign: dataviz skill) ----------
//
// Hierarchy: "Now" (power flow + battery — the one-glance answer), then
// "Energy" (one range control scoping the KPI tiles, the small-multiple
// history and its table view). Entity colors are fixed per entity
// (validated palette: solar orange, home blue, battery aqua, grid
// neutral — css --c-*); text always wears ink tokens, never the series
// color. Signs are translated into words for the reader.

const ACTIVE_W = 30;          // below this a flow reads as idle

// fmtPower: absolute value, kW from 1 kW up.
function fmtPower(w) {
  if (w == null) return "—";
  const a = Math.abs(w);
  return a >= 1000 ? (a / 1000).toFixed(a >= 10000 ? 1 : 2) + " kW" : Math.round(a) + " W";
}

// fmtAxisW: compact signed axis/tooltip value.
function fmtAxisW(v, tick) {
  const a = Math.abs(v);
  if (a >= 1000) {
    const k = v / 1000;
    return (tick ? String(Math.round(k * 10) / 10) : k.toFixed(2)) + " kW";
  }
  return Math.round(v) + " W";
}

function fmtAmps(a) {
  return a == null ? tr("not read yet") : a.toFixed(1) + " A";
}

function fmtKWh(wh) {
  if (wh == null) return "—";
  const k = wh / 1000;
  return (k >= 100 ? k.toFixed(0) : k >= 10 ? k.toFixed(1) : k.toFixed(2)) + " kWh";
}

function fmtDuration(h) {
  if (h < 1) return Math.max(1, Math.round(h * 60)) + " min";
  if (h < 48) return (h < 10 ? h.toFixed(1) : Math.round(h)) + " h";
  return tr("more than 2 days");
}

// flowOf: per-entity direction + phrase for the current power reading.
// The power-flow diagram: coordinates on a 400 × 300 grid, drawn as
// percentages of the box (fx, fy), so the box can change shape — 4:3
// when wide, taller when narrow (CSS .flow-box) — and lines, arrows,
// markers and the nodes' left/top percentages still meet. Every line is
// vertical or horizontal, so an arrow's angle holds at any shape. The inverter is drawn as its two
// sides with the conversion between them, its box anchored by its left
// edge (CSS .a-hub) so its DC side sits on x 60: solar above and the
// battery below meet it on vertical lines, as the grid and the home meet
// the switchboard. Its AC side (about x 185) feeds the switchboard and
// the EPS (backup) port below it. The switchboard feeds the home
// and meets the grid (grid, switchboard and home on one vertical line,
// its label a tag on the line to the home: clear at phone width). The
// top row is outside the house (solar, grid), the bottom row inside
// (battery, backup, home). The second CT's source (meter 2: AC-coupled
// solar, a generator — issue #2) sits on the top row above the AC side;
// it is wired to the switchboard, not the inverter, so its line runs
// over the inverter and joins the AC line at a junction (x M2_JOIN):
// the inverter's own port output up to it, port + meter 2 after it. A
// source the site lacks (no second CT, no PV strings) is not drawn.
// [key, from x,y, to x,y, arrow position along the line]; "fwd" flows
// from → to.
const M2_JOIN = 298;
const M2_ELBOW = 100; // the height its line crosses over the inverter at
/** @type {Array<[string, number, number, number, number, number]>} */
const FLOW_LINES = [
  ["solar", 60, 50, 60, 150, 0.45],
  ["batt", 60, 150, 60, 250, 0.58], // fwd = charging (inverter → battery)
  ["ac", 185, 150, M2_JOIN, 150, 0.75], // fwd = inverter AC output
  ["acb", M2_JOIN, 150, 340, 150, 0.5], // fwd = AC output + meter 2 into the switchboard
  ["home", 340, 150, 340, 250, 0.55],
  ["grid", 340, 50, 340, 150, 0.7], // fwd = import (grid → switchboard)
  ["eps", 185, 150, 185, 250, 0.6], // fwd = backup port output
  ["m2a", 185, 50, 185, M2_ELBOW, 0.5], // meter 2's line, no arrow until its last leg
  ["m2b", 185, M2_ELBOW, M2_JOIN, M2_ELBOW, 0.5],
  ["m2", M2_JOIN, M2_ELBOW, M2_JOIN, 150, 0.5], // fwd = generating (into the junction)
];

// fx, fy: a grid coordinate as a percentage of the box's width / height.
const fx = (x) => +(x / 4).toFixed(3) + "%";
const fy = (y) => +(y / 3).toFixed(3) + "%";

// paintFlowLine sets one connector's state (d: the line's colour) and its
// arrow's direction (dir: the sign, shown even while the line reads idle).
function paintFlowLine(k, d, dir) {
  const ln = byId("fl-" + k);
  if (ln) ln.setAttribute("class", "fl s-" + k + " " + d);
  const ar = byId("ar-" + k);
  const g = FLOW_LINES.find(([key]) => key === k);
  if (!ar || !g) return;
  const [, x1, y1, x2, y2, t0] = g;
  const t = visibleMid(ar.closest(".flow-box"), x1, y1, x2, y2) ?? t0;
  const deg = Math.atan2(y2 - y1, x2 - x1) * 180 / Math.PI + (dir === "rev" ? 180 : 0);
  // the arrow is a nested svg at a percentage position, its path rotated
  ar.setAttribute("x", fx(x1 + (x2 - x1) * t));
  ar.setAttribute("y", fy(y1 + (y2 - y1) * t));
  ar.firstElementChild?.setAttribute("transform", `rotate(${deg})`);
  ar.setAttribute("class", "ar s-" + k + " " + dir);
}

// repaintArrows re-places the arrows (in their current directions)
// when the layout moves under them: a resize, the web font arriving.
function repaintArrows() {
  for (const [k] of FLOW_LINES) {
    const ln = byId("fl-" + k)?.classList;
    const ar = byId("ar-" + k)?.classList;
    if (ln && ar)
      paintFlowLine(
        k,
        ln.contains("fwd") ? "fwd" : ln.contains("rev") ? "rev" : "idle",
        ar.contains("fwd") ? "fwd" : ar.contains("rev") ? "rev" : "idle");
  }
}
window.addEventListener("resize", repaintArrows);
document.fonts?.ready.then(repaintArrows);

// visibleMid is where along a line (0–1, from → to) its visible part
// is centred: the nodes, the switchboard's dot and its label cover the
// line's ends, by amounts that depend on the box's shape and the text,
// so a fixed fraction lands off-centre (owner, 2026-11-25). Every line
// is vertical or horizontal: each covering box hides one interval of
// it. The longest uncovered stretch wins; null before layout (the
// fallback fraction is used).
function visibleMid(box, x1, y1, x2, y2) {
  const b = box?.getBoundingClientRect();
  if (!b?.width || !b.height) return null;
  const vertical = x1 === x2;
  // the line's start and end on its own axis, and its place on the other, px
  const a1 = vertical ? b.top + b.height * y1 / 300 : b.left + b.width * x1 / 400;
  const a2 = vertical ? b.top + b.height * y2 / 300 : b.left + b.width * x2 / 400;
  const across = vertical ? b.left + b.width * x1 / 400 : b.top + b.height * y1 / 300;
  if (a1 === a2) return null;
  const covers = [];
  for (const el of box.querySelectorAll(".node, .board-dot, .board-label")) {
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height) continue; // hidden (no backup port)
    const [lo, hi, c0, c1] = vertical ? [r.top, r.bottom, r.left, r.right] : [r.left, r.right, r.top, r.bottom];
    if (across < c0 || across > c1) continue;
    const u = (lo - a1) / (a2 - a1), v = (hi - a1) / (a2 - a1);
    const c = [Math.max(0, Math.min(u, v)), Math.min(1, Math.max(u, v))];
    if (c[0] < c[1]) covers.push(c); // beyond the line's ends: covers none of it
  }
  covers.sort((p, q) => p[0] - q[0]);
  let best = null, from = 0;
  for (const [lo, hi] of [...covers, [1, 1]]) {
    if (lo > from && (!best || lo - from > best[1] - best[0])) best = [from, lo];
    from = Math.max(from, hi);
  }
  return best ? (best[0] + best[1]) / 2 : null;
}

// The KH's AC output (ac_port_w) and household load (load_w) both
// INCLUDE the EPS (backup) port — verified 2026-11-17: a 1.6 kW load
// switched onto the backup port raised eps_w, ac_port_w and load_w alike,
// grid and the conversion loss unchanged (profile §5). So the diagram
// splits them: the switchboard gets AC output − backup, the main-board
// circuits are load − backup.

// inverterDC: the inverter's DC side, net — solar less battery charging
// (+ = into the conversion, − = AC in, charging from the grid); null when
// a term is missing.
function inverterDC(p) {
  if (p?.pv_w == null || p?.battery_w == null) return null;
  return p.pv_w - p.battery_w;
}

// inverterLoss: DC in minus AC out (solar − battery charging − AC
// output, which includes the backup port); null when a term is missing.
function inverterLoss(p) {
  const dc = inverterDC(p);
  if (dc == null || p?.ac_port_w == null) return null;
  return dc - p.ac_port_w;
}

// splitEPS: the grid-port output (to the switchboard) and the main-board
// load, net of the backup port (both registers include it). The load is
// AC output + grid, so the grid meter's offset and the backup-port
// reading's noise can put "load − backup" below 0 when the main board
// draws little: it never shows below 0 (measurement error, not a load).
function splitEPS(p) {
  const eps = p?.eps_w ?? 0;
  return {
    toBoard: p?.ac_port_w == null ? null : p.ac_port_w - eps,
    mainLoad: p?.load_w == null ? null : Math.max(0, p.load_w - eps),
  };
}

// toSwitchboard: what the AC line carries after the junction — the
// inverter's grid-port output plus what meter 2 brings in (− = in).
function toSwitchboard(p) {
  const port = splitEPS(p).toBoard;
  return port == null ? null : port - (p?.meter2_w ?? 0);
}

// METER2_TEXT: the second CT's label presets (site.meter2_label),
// translated; any other value is the installer's own words, shown as
// written.
export const METER2_TEXT = { ac_solar: tr("AC-coupled solar"), generator: tr("Generator") };

function meter2Label(st = S.state) {
  const l = st?.meter2_label ?? "ac_solar";
  return METER2_TEXT[l] ?? l;
}

// meter2Cls: the second CT's colour — solar's for AC-coupled solar, the
// neutral one for anything else.
function meter2Cls(st = S.state) {
  return (st?.meter2_label ?? "ac_solar") === "ac_solar" ? "s-solar" : "s-grid";
}

// hasPV / hasMeter2: whether the site has DC solar / a second CT, so a
// source it lacks is not drawn (state.present, issue #2; or seen live
// on this page — once shown it stays, so the diagram does not jump).
function hasPV(st = S.state) {
  return S.pvSeen || !!st?.present?.pv;
}
function hasMeter2(st = S.state) {
  return S.m2Seen || !!st?.present?.meter2;
}

function flowOf(p) {
  // d: the threshold state — the line's colour and the phrase (below
  // ACTIVE_W the flow reads as idle). dir: the arrow's direction — the
  // sign of the reading, kept even below the threshold (zero or missing:
  // no arrow).
  const of = (w, pos, neg, idle) => {
    const d = w == null || Math.abs(w) < ACTIVE_W ? "idle" : w > 0 ? "fwd" : "rev";
    return {
      d,
      dir: w == null || w === 0 ? "idle" : w > 0 ? "fwd" : "rev",
      txt: w == null ? "—" : d === "fwd" ? pos : d === "rev" ? neg : idle,
    };
  };
  return {
    solar: of(p?.pv_w, tr("generating"), tr("generating"), tr("not generating")),
    home: of(p?.load_w, tr("using"), tr("using"), tr("idle")),
    grid: of(p?.grid_w, tr("importing"), tr("exporting"), tr("balanced")),
    batt: of(p?.battery_w, tr("charging"), tr("discharging"), tr("idle")),
    ac: of(splitEPS(p).toBoard, tr("out"), tr("in"), tr("idle")),
    acb: of(toSwitchboard(p), tr("out"), tr("in"), tr("idle")),
    m2: of(p?.meter2_w == null ? null : -p.meter2_w, tr("generating"), tr("drawing"), tr("idle")),
    // the conversion: DC → AC (fwd) or AC → DC (rev, charging from the
    // grid), by the whole AC side (backup port included)
    conv: of(p?.ac_port_w, tr("DC → AC"), tr("AC → DC"), tr("idle")),
    eps: of(p?.eps_w, tr("EPS port"), tr("EPS port"), tr("EPS idle")),
  };
}

// nowPower: the power shown in the Now panel — the live reading, or the
// trailing-window average when one is selected (null until it loads).
function nowPower(st) {
  // the averaged window is the dashboard's control; elsewhere it is live
  const live = S.nowWindow === "now" || hooks.routeName() !== "dashboard";
  if (!live) return S.avg?.power ?? null;
  const p = st?.power;
  // quirk eps_dropouts: the backup port as the median of its last readings
  // (single low readings the AC output does not share are ignored)
  if (p && S.quirks.eps_dropouts && S.epsRing.length > 0) return { ...p, eps_w: median(S.epsRing) };
  return p;
}

// activeWhy: why the running mode applies — a schedule window (its end,
// and a forced mode's target SoC), an override, the
// schedule's default (all-day) group, or the base work mode. The default
// group's 00:00–23:59 window says nothing useful, so it is named instead
// (owner, 2026-11-20).
export function activeWhy(st) {
  const am = st?.active_mode ?? {};
  if (am.source !== "schedule") return tr("the base work mode (no schedule group applies)");
  const ov = st.schedule_override;
  if (ov?.active && ov.group === am.group) return tr("override by {holder} until {time}", { holder: ov.holder, time: ov.end });
  const g = st.schedule?.groups?.[am.group - 1];
  if (g?.default) return tr("default mode");
  // the group's number says nothing: when it ends does, and for a force
  // charge / discharge the SoC it stops at (owner, 2026-11-21)
  if (g && (am.mode === "force-discharge" || am.mode === "vpp-discharge")) return tr("until {to}, down to {soc} %", { to: am.end, soc: g.fd_soc_pct });
  if (g && am.mode === "force-charge") return tr("until {to}, up to {soc} %", { to: am.end, soc: g.fd_soc_pct });
  return tr("until {to}", { to: am.end });
}

// nowModeHTML: what the inverter is running and why (Home), linking
// the schedule.
function nowModeHTML(st) {
  const am = st?.active_mode;
  if (!am?.mode) return "";
  const why = activeWhy(st);
  return `${esc(tr("Running now"))}: <strong>${esc(SCHED_TEXT[am.mode] ?? am.mode)}</strong> <span class="muted">· <a href="#/schedule">${esc(why)}</a></span>`;
}

export function paintNow(st) {
  const nm = byId("now-mode");
  if (nm) {
    const h = nowModeHTML(st);
    if (nm.dataset.h !== h) { nm.innerHTML = h; nm.dataset.h = h; }
  }
  const p = nowPower(st);
  const f = flowOf(p);
  // the backup branch appears once the EPS port supplies power (and
  // stays: a cycling load must not make the diagram jump)
  if (!S.epsSeen && (p?.eps_w ?? 0) >= ACTIVE_W) S.epsSeen = true;
  // live DC solar counts unless the inverter's lifetime PV total is 0
  // (owner, 2026-11-27: a site whose PV strings are gone)
  if (!S.pvSeen && (p?.pv_w ?? 0) >= ACTIVE_W && st?.energy?.pv_kwh !== 0) S.pvSeen = true;
  if (!S.m2Seen && Math.abs(p?.meter2_w ?? 0) >= ACTIVE_W) S.m2Seen = true;
  const split = splitEPS(p);
  const vals = { solar: p?.pv_w, home: split.mainLoad, grid: p?.grid_w, batt: p?.battery_w, eps: p?.eps_w, m2: p?.meter2_w };
  for (const k of ["solar", "home", "grid", "batt", "eps", "m2"]) {
    const v = byId("fv-" + k);
    if (v) v.textContent = fmtPower(vals[k]);
    const ph = byId("fp-" + k);
    if (ph) ph.textContent = f[k].txt;
  }
  // with the backup branch shown, Home is the main-board circuits; its
  // caption carries the whole household
  const hp0 = byId("fp-home");
  if (hp0 && S.epsSeen && p?.load_w != null) {
    hp0.textContent = tr("of {total}", { total: fmtPower(p.load_w) });
    hp0.title = tr("main-board circuits, of {total} for the whole household (backup circuits included)", { total: fmtPower(p.load_w) });
  }
  // meter 2's elbow legs share its last leg's state
  for (const [k] of FLOW_LINES) {
    const fs = f[k.startsWith("m2") ? "m2" : k];
    paintFlowLine(k, fs.d, fs.dir);
  }
  // the inverter: its DC side, its AC output (in when charging from the
  // grid) and its conversion loss
  const loss = inverterLoss(p);
  const dcv = byId("fv-dc");
  if (dcv) dcv.textContent = fmtPower(inverterDC(p));
  const hub = byId("fv-hub");
  if (hub) hub.textContent = fmtPower(p?.ac_port_w);
  // which way it converts: the arrows on the dividers either side of
  // the symbol (the caption is the loss alone: the direction in words
  // crowded it — owner, 2026-11-24; the aria-label still says it)
  const inv = byId("inv");
  if (inv) inv.dataset.conv = f.conv.dir;
  const hp = byId("fp-hub");
  if (hp) {
    hp.textContent = f.conv.d === "idle" ? tr("idle")
      : loss == null ? "—" : tr("loss {w}", { w: fmtPower(Math.max(0, loss)) });
  }
  const flow = byId("flow");
  if (flow) {
    flow.classList.toggle("has-eps", S.epsSeen);
    flow.classList.toggle("has-pv", hasPV(st));
    flow.classList.toggle("has-m2", hasMeter2(st));
    flow.setAttribute("aria-label",
      (hasPV(st) ? tr("Solar {w} {state}", { w: fmtPower(p?.pv_w), state: f.solar.txt }) + "; " : "") +
      (hasMeter2(st) ? tr("{source} {w} {state}", { source: meter2Label(st), w: fmtPower(p?.meter2_w), state: f.m2.txt }) + "; " : "") +
      tr("battery {w} {state}", { w: fmtPower(p?.battery_w), state: f.batt.txt }) + "; " +
      tr("inverter DC side {w}", { w: fmtPower(inverterDC(p)) }) + ", " +
      tr("inverter AC {state} {w}", { state: f.ac.txt, w: fmtPower(p?.ac_port_w) }) + ", " + f.conv.txt +
      (loss == null ? "" : ", " + tr("loss {w}", { w: fmtPower(Math.max(0, loss)) })) + "; " +
      (S.epsSeen
        ? tr("main-board circuits {w}; backup port {eps}; household {total}", { w: fmtPower(split.mainLoad), eps: fmtPower(p?.eps_w), total: fmtPower(p?.load_w) })
        : tr("home {w}", { w: fmtPower(p?.load_w) })) + "; " +
      tr("grid {w} {state}", { w: fmtPower(p?.grid_w), state: f.grid.txt }));
  }
  paintBattery(st);
  paintFreshness();
}

// socv carries the SoC estimate between readings (socview.js); the
// dashboard asks it for the value every SOC_TICK_MS. The screen-reader
// value stays on the readings.
const socv = socView();
const SOC_TICK_MS = 250;

// paintSoc paints the SoC figure and bar (soc: the value to show).
function paintSoc(soc, est) {
  const socTxt = soc == null ? null : est != null ? soc.toFixed(2) : String(Math.round(soc));
  const socEl = byId("soc");
  if (socEl && socEl.dataset.t !== (socTxt ?? "")) {
    socEl.dataset.t = socTxt ?? "";
    if (socTxt == null) socEl.textContent = "—";
    else {
      // the decimals smaller than the whole percent
      const [whole, frac] = socTxt.split(".");
      const small = document.createElement("span");
      small.className = "hero-frac";
      small.textContent = frac ? "." + frac : "";
      socEl.replaceChildren(whole, small, " %");
    }
  }
  const bar = byId("soc-bar");
  if (bar) {
    bar.style.width = (soc == null ? 0 : Math.max(0, Math.min(100, soc))) + "%";
    bar.classList.toggle("low", soc != null && soc < 20 && soc >= 10);
    bar.classList.toggle("crit", soc != null && soc < 10);
  }
}

let socTimer = 0;
function startSocTimer() {
  if (!socTimer) socTimer = setInterval(() => {
    const est = S.state?.battery?.soc_estimate_pct;
    const v = est == null ? null : socv.value(Date.now());
    if (v != null) paintSoc(v, est);
  }, SOC_TICK_MS);
}
export function stopSocTimer() {
  clearInterval(socTimer);
  socTimer = 0;
}

function paintBattery(st) {
  const b = st?.battery;
  const w = nowPower(st)?.battery_w;
  // the estimate between the inverter's whole-percent readings (two
  // decimals, D-028) when there is one, else the reported SoC
  const est = b?.soc_estimate_pct;
  const soc = est ?? b?.soc_pct;
  // every reading reaches the carry (a snapshot, or a full state): keyed
  // by its time, so a repaint of the same one does not restart it
  socv.reading(est, w, b?.capacity_wh, st?.as_of, Date.now());
  paintSoc(est != null ? socv.value(Date.now()) ?? est : soc, est);
  const meter = byId("soc-meter");
  if (meter) {
    const txt = soc == null ? null : est != null ? est.toFixed(2) : String(Math.round(soc));
    meter.setAttribute("aria-valuenow", soc == null ? 0 : soc);
    meter.setAttribute("aria-valuetext", soc == null ? tr("unknown") : tr("{n} percent", { n: txt }));
  }
  const f = flowOf(nowPower(st)).batt;
  const phrase = byId("batt-phrase");
  if (phrase) {
    phrase.textContent = w == null ? "—"
      : f.d === "idle" ? tr("Idle")
      : f.d === "fwd" ? tr("Charging {w}", { w: fmtPower(w) }) : tr("Discharging {w}", { w: fmtPower(w) });
  }
  // usable energy = SoC × the configured capacity (the API's capacity_wh;
  // recomputed here because live snapshots carry only the SoC and its
  // estimate)
  const cap = b?.capacity_wh;
  const stored = soc != null && cap ? Math.round(soc * cap / 100) : b?.stored_energy_wh;
  const eta = byId("batt-eta");
  if (eta) {
    let txt = "";
    if (stored != null && w != null && Math.abs(w) >= 100) {
      if (w < 0) txt = tr("≈ {d} of charge left at this rate", { d: fmtDuration(stored / -w) });
      else if (soc != null && soc < 100 && cap) txt = tr("≈ {d} to full at this rate", { d: fmtDuration(Math.max(0, cap - stored) / w) });
    }
    eta.textContent = txt;
    eta.hidden = txt === "";
  }
  const sw = byId("stored-wh");
  if (sw) sw.textContent = stored == null ? "—"
    : cap ? tr("{stored} of {cap} kWh", { stored: (stored / 1000).toFixed(1), cap: (cap / 1000).toFixed(2) }) : (stored / 1000).toFixed(1) + " kWh";
  const pv = byId("pack-v");
  if (pv) pv.textContent = fmtV(b?.pack_voltage_v);
}

// freshness: "updated 3 s ago" from the newest reflected frame.
let freshTimer = 0;
function paintFreshness() {
  const el = byId("now-age");
  if (!el) return;
  if (S.nowWindow !== "now") {
    const a = S.avg;
    const label = S.nowWindow === "5m" ? "5 min" : "30 min";
    el.classList.toggle("stale", !!a && a.samples < a.expected_samples * 0.8);
    el.textContent = !a ? tr("loading the {window} average…", { window: label })
      : a.samples === 0 ? tr("no data in the last {window}", { window: label })
      : tr("average of the last {window} · {n} samples", { window: label, n: a.samples }) +
        (a.samples < a.expected_samples * 0.8 ? " " + tr("(partial)") : "");
    return;
  }
  const ts = S.state?.as_of ? Date.parse(S.state.as_of) : NaN;
  if (Number.isNaN(ts)) { el.textContent = tr("waiting for data"); return; }
  const age = Math.max(0, Math.round((Date.now() - ts) / 1000));
  el.textContent = age < 60 ? tr("updated {n} s ago", { n: age })
    : tr("no new data for {d}", { d: fmtDuration(age / 3600) });
  el.classList.toggle("stale", age >= 30);
}
function startFreshTimer() {
  if (!freshTimer) freshTimer = setInterval(paintFreshness, 1000);
}
export function stopFreshTimer() {
  clearInterval(freshTimer);
  freshTimer = 0;
}

// averaged Now: refetch the trailing-window average every 15 s.
let avgTimer = 0;
async function fetchAverage() {
  const win = S.nowWindow;
  if (win === "now") return;
  try {
    const resp = await apiFetch("/power/average?window=" + win);
    if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return; }
    if (!resp.ok || win !== S.nowWindow) return;
    S.avg = await resp.json();
  } catch {
    return; // keep the last average; the next tick retries
  }
  if (hooks.routeName() === "dashboard") paintNow(S.state);
}
export function startAvgTimer() {
  stopAvgTimer();
  if (S.nowWindow === "now") return;
  fetchAverage();
  avgTimer = setInterval(fetchAverage, 15000);
}
export function stopAvgTimer() {
  clearInterval(avgTimer);
  avgTimer = 0;
}

// ---------- export (CSV for spreadsheets, self-describing JSON for agents) ----------

export function download(name, type, text) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

function exportName(ext) {
  const d = new Date();
  const p = (n) => String(n).padStart(2, "0");
  return `foxesslocal-history-${S.histRange}-${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}-${p(d.getHours())}${p(d.getMinutes())}.${ext}`;
}

// exportRows: steps with data only (an all-empty step is a gap — the
// timestamps show it; a spreadsheet full of blank rows helps no one).
function exportRows(h) {
  const out = [];
  h.ts.forEach((t, i) => {
    const r = { solar_w: h.sol[i], home_w: h.haus[i], grid_w: h.grid[i], battery_w: h.batt[i], soc_pct: h.soc[i] };
    if (Object.values(r).every((v) => v == null)) return;
    r.eps_w = h.eps?.[i] ?? null;
    r.meter2_w = h.meter2?.[i] ?? null;
    r.soc_estimate_pct = h.soc_est?.[i] ?? null;
    out.push({ time: new Date(t * 1000).toISOString(), ts: t, ...r });
  });
  return out;
}

export function exportCSV(h) {
  const cols = ["time", "ts", "solar_w", "home_w", "grid_w_import_positive", "battery_w_charge_positive", "soc_pct", "eps_w", "meter2_w_into_site_negative"];
  const lines = [cols.join(",")];
  for (const r of exportRows(h)) {
    const v = (x) => (x == null ? "" : String(x));
    lines.push([r.time, r.ts, v(r.solar_w), v(r.home_w), v(r.grid_w), v(r.battery_w), v(r.soc_pct), v(r.eps_w), v(r.meter2_w)].join(","));
  }
  download(exportName("csv"), "text/csv", lines.join("\n") + "\n");
}

export function exportJSON(h) {
  const doc = {
    source: "foxesslocal",
    description: "Inverter power and battery history: one row per step that has data (steps with no data are omitted — gaps show in the timestamps); each value is the mean over the step; null = that series had no data in the step.",
    generated_at: new Date().toISOString(),
    range: h.range,
    step_seconds: STEP_S[h.step] ?? null,
    api: { endpoint: "GET /api/v1/history?range=" + h.range, note: "the same data, directly from the API (read-only token or public read-only access)" },
    fields: {
      time: { unit: "ISO 8601 UTC", description: "start of the step" },
      ts: { unit: "unix seconds", description: "start of the step" },
      solar_w: { unit: "W", description: "PV generation (≥ 0)" },
      home_w: { unit: "W", description: "household load (≥ 0), the backup (EPS) port included" },
      eps_w: { unit: "W", description: "the backup (EPS) port's output: the part of home_w the backup circuits drew (null = not recorded)" },
      meter2_w: { unit: "W", description: "the second CT (meter 2: " + (S.state?.meter2_label ?? "ac_solar") + "): negative = power into the site; home_w counts it (null = not recorded)" },
      grid_w: { unit: "W", description: "grid at the panel: positive = importing, negative = exporting" },
      battery_w: { unit: "W", description: "battery: positive = charging, negative = discharging" },
      soc_pct: { unit: "%", description: "battery state of charge at the end of the step" },
    },
    battery_capacity_wh: S.state?.battery?.capacity_wh ?? null,
    totals_wh: h.totals,
    rows: exportRows(h),
  };
  download(exportName("json"), "application/json", JSON.stringify(doc, null, 2) + "\n");
}

// ---------- energy: KPI tiles + small multiples + table ----------

// [range, button, label, wide]: phones get 1h/6h/24h/72h (60-100 points
// fit a narrow chart); 7d and 30d are for wide screens only.
export const RANGES = [
  ["1h", "1 h", tr("last hour")], ["6h", "6 h", tr("last 6 hours")],
  ["24h", "24 h", tr("last 24 hours")], ["72h", "72 h", tr("last 72 hours")],
  ["7d", "7 d", tr("last 7 days"), true], ["30d", "30 d", tr("last 30 days"), true],
];
const STEP_S = { "1m": 60, "5m": 300, "15m": 900, "1h": 3600 };
const NARROW = window.matchMedia("(max-width: 720px)");

// a wide-only range remembered from a wide screen falls back on a phone
function fitRange() {
  if (NARROW.matches && RANGES.find(([r]) => r === S.histRange)?.[3]) S.histRange = "72h";
}

let histTimer = 0;
let histDispose = null;
export let histData = null;

function kpiTile(cls, label, value, sub) {
  return `<div class="kpi" role="group" aria-label="${esc(label)}"><div class="kpi-label"><span class="sm-key ${cls}" aria-hidden="true"></span>${esc(label)}</div>` +
    `<div class="kpi-value">${esc(value)}</div><div class="kpi-sub muted small">${esc(sub)}</div></div>`;
}

// dirTile: a two-direction total — the larger direction is the headline,
// the other the subline (never "0.00 kWh in" as the headline).
function dirTile(cls, label, a, aWord, b, bWord) {
  const [hv, hw, sv, sw] = (a ?? 0) >= (b ?? 0) ? [a, aWord, b, bWord] : [b, bWord, a, aWord];
  return kpiTile(cls, label, fmtKWh(hv), hw + " · " + fmtKWh(sv) + " " + sw);
}

function renderKpis(h) {
  const t = h?.totals;
  const el = byId("kpis");
  if (!el) return;
  if (!t) { el.innerHTML = ""; return; }
  el.innerHTML =
    (hasPV() ? kpiTile("s-solar", tr("Solar"), fmtKWh(t.sol_wh), tr("generated")) : "") +
    (hasMeter2() ? kpiTile(meter2Cls(), meter2Label(), fmtKWh(t.meter2_gen_wh), tr("generated")) : "") +
    kpiTile("s-home", tr("Home"), fmtKWh(t.haus_wh), tr("used")) +
    dirTile("s-grid", tr("Grid"), t.grid_import_wh, tr("imported"), t.grid_export_wh, tr("exported")) +
    dirTile("s-batt", tr("Battery"), t.batt_charged_wh, tr("charged"), t.batt_discharged_wh, tr("discharged"));
}

function histRows(h) {
  const w = (v, tick) => fmtAxisW(v, tick);
  return [
    ...(hasPV() ? [{ key: "sol", title: tr("Solar"), cls: "s-solar", values: h.sol, fmt: w }] : []),
    // meter 2 drawn generation-positive, like solar (the API's − = in)
    ...(hasMeter2() ? [{ key: "m2", title: meter2Label(), cls: meter2Cls(), values: (h.meter2 ?? []).map((v) => (v == null ? null : -v)), fmt: w,
      legend: tr("above 0 = generating · below 0 = drawing") }] : []),
    homeRow(h, w),
    { key: "grid", title: tr("Grid"), cls: "s-grid", values: h.grid, fmt: w, legend: tr("above 0 = importing · below 0 = exporting") },
    { key: "batt", title: tr("Battery"), cls: "s-batt", values: h.batt, fmt: w, legend: tr("above 0 = charging · below 0 = discharging") },
    socRow(h),
    { key: "bms", title: tr("BMS charge limit"), cls: "s-batt", values: h.bms_chg_a ?? [], area: false, fmt: fmtAxisA,
      legend: tr("from battery temperature and charge") },
    { key: "temp", title: tr("Temperature"), cls: "s-tbatt", values: h.t_cell_min ?? [], zero: false, area: false, fmt: fmtAxisC,
      series: [
        // the BMS's coldest cell: what the charge limit follows
        { title: tr("coldest cell"), cls: "s-tbatt", values: h.t_cell_min ?? [] },
        { title: tr("battery"), cls: "s-tbatt", values: h.t_batt ?? [], dash: true },
        { title: tr("inverter"), cls: "s-tinv", values: h.t_inv ?? [] },
        { title: tr("ambient"), cls: "s-tamb", values: h.t_amb ?? [], dash: true },
      ] },
  ];
}

// homeRow: the household load. It includes the backup (EPS) port; when
// the range has backup-port output, its share is drawn on the same chart
// (the dashboard's Home shows the main-board circuits, load − backup).
function homeRow(h, w) {
  const row = { key: "haus", title: tr("Home"), cls: "s-home", values: h.haus, fmt: w };
  if (!(h.eps ?? []).some((v) => v != null && v >= ACTIVE_W)) return row;
  return { ...row, series: [
    { title: tr("whole household"), cls: "s-home", values: h.haus },
    // drawn no higher than the household load that includes it (the
    // difference is within measurement error; the table shows the raw value)
    { title: tr("backup port"), cls: "s-eps", values: h.eps.map((v, i) => (v == null || h.haus[i] == null ? v : Math.min(v, h.haus[i]))), dash: true },
  ] };
}

// socRow: the state of charge. Where the range has the SoC estimate
// (D-028: the BMS's own 0.1 % SoC, between the inverter's whole-percent
// readings), it is drawn with the inverter's reading dashed beside it.
function socRow(h) {
  const row = { key: "soc", title: tr("State of charge"), cls: "s-batt", values: h.soc, fixed: [0, 100], area: false, fmt: fmtAxisSoc };
  if (!(h.soc_est ?? []).some((v) => v != null)) return row;
  return { ...row, values: h.soc_est, series: [
    { title: tr("estimate"), cls: "s-batt", values: h.soc_est },
    { title: tr("inverter reading"), cls: "s-batt", values: h.soc, dash: true },
  ] };
}

// fmtAxisSoc: whole percent on the axis, two decimals for an estimate
const fmtAxisSoc = (v, tick) => (tick || Number.isInteger(v) ? Math.round(v) : v.toFixed(2)) + " %";

// fmtAxisC / fmtAxisA: temperature and current, one decimal in the tooltip
const fmtAxisC = (v, tick) => (tick ? Math.round(v) : v.toFixed(1)) + " °C";
const fmtAxisA = (v, tick) => (tick ? Math.round(v) : v.toFixed(1)) + " A";

export function renderHistTable(h) {
  const el = byId("hist-table");
  if (!el || el.hidden) return;
  const rows = [];
  for (let i = h.ts.length - 1; i >= 0; i--) {
    if ([h.sol, h.haus, h.grid, h.batt, h.soc].every((s) => s[i] == null)) continue;
    const c = (v) => `<td class="num">${v == null ? "—" : esc(fmtAxisW(v, false))}</td>`;
    const m2 = hasMeter2() ? c(h.meter2?.[i] == null ? null : -h.meter2[i]) : "";
    const u = (s, f) => `<td class="num">${s?.[i] == null ? "—" : esc(f(s[i], false))}</td>`;
    rows.push(`<tr><td>${esc(new Date(h.ts[i] * 1000).toLocaleString(locale()))}</td>${hasPV() ? c(h.sol[i]) : ""}${m2}${c(h.haus[i])}${c(h.grid[i])}${c(h.batt[i])}` +
      `<td class="num">${h.soc[i] == null ? "—" : h.soc[i] + " %"}</td>${u(h.soc_est, fmtAxisSoc)}${c(h.eps?.[i])}` +
      `${u(h.bms_chg_a, fmtAxisA)}${u(h.t_cell_min, fmtAxisC)}${u(h.t_batt, fmtAxisC)}${u(h.t_inv, fmtAxisC)}${u(h.t_amb, fmtAxisC)}</tr>`);
  }
  const th = (s) => `<th scope="col">${esc(s)}</th>`;
  el.innerHTML = rows.length === 0 ? `<p class="muted small">${esc(tr("No data in this range yet."))}</p>` :
    `<table><caption class="sr-only">${esc(tr("History values, {range}, newest first", { range: RANGES.find(([r]) => r === S.histRange)?.[2] ?? "" }))}</caption>` +
    `<thead><tr>${th(tr("time"))}${hasPV() ? th(tr("solar")) : ""}${hasMeter2() ? th(meter2Label()) : ""}${th(tr("home"))}${th(tr("grid (+ import)"))}${th(tr("battery (+ charging)"))}${th(tr("SoC"))}${th(tr("SoC estimate"))}${th(tr("backup port"))}` +
    `${th(tr("BMS charge limit"))}${th(tr("coldest cell"))}${th(tr("battery temp"))}${th(tr("inverter temp"))}${th(tr("ambient temp"))}</tr></thead>` +
    `<tbody>${rows.join("")}</tbody></table>`;
}

export async function renderHistory(range) {
  const root = byId("sm");
  if (!root) { stopHistTimer(); return; } // route changed before the fetch
  root.classList.add("loading"); // refetch keeps the frame (reduced opacity)
  let h;
  try {
    const resp = await apiFetch("/history?range=" + range);
    if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return; }
    if (!resp.ok) throw new Error("status " + resp.status);
    h = await resp.json();
  } catch {
    root.classList.remove("loading");
    if (!histData) root.textContent = tr("History unavailable.");
    return;
  }
  if (!byId("sm") || range !== S.histRange) return; // route or range changed mid-fetch
  histDispose?.();
  histData = h;
  histDispose = smallMultiples(root, {
    ts: h.ts, step: STEP_S[h.step] ?? 60, rows: histRows(h),
    rangeLabel: RANGES.find(([r]) => r === range)?.[2] ?? "",
  });
  root.classList.remove("loading");
  renderKpis(h);
  renderHistTable(h);
}

function startHistTimer() {
  if (histTimer) return;
  histTimer = setInterval(() => { if (authed() && byId("sm")) renderHistory(S.histRange); }, 60000);
}

export function stopHistTimer() {
  if (histTimer) clearInterval(histTimer);
  histTimer = 0;
  histDispose?.();
  histDispose = null;
  histData = null;
}

// afterDashboard: post-render hook (AFTER) — paint the live values,
// draw the history and arm the refresh + freshness timers.
export function afterDashboard() {
  histDispose?.();
  histDispose = null;
  histData = null;
  paintNow(S.state);
  renderHistory(S.histRange);
  startHistTimer();
  startFreshTimer();
  startSocTimer();
  startAvgTimer();
}

// ---------- surfaces ----------

export async function loadState() {
  if (S.state) return true;
  const resp = await apiFetch("/state");
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return false; }
  if (!resp.ok) return false;
  S.state = await resp.json();
  S.forwardMode = { mode: S.state.forward_mode };
  return true;
}

function flowNode(k, label, area) {
  return `<div class="node ${area}">
      <div class="node-label">${label}</div>
      <div id="fv-${k}" class="node-value">—</div>
      <div id="fp-${k}" class="node-phrase muted">—</div>
    </div>`;
}

// FLOW_LIMITS: where each inverter limit acts on the diagram (a numbered
// marker at x,y in the viewBox) — the Inverter page's legend explains each.
const FLOW_LIMITS = [
  // each sits on the stretch of its line no node covers at phone width
  { n: 1, x: 362, y: 118, key: "grid" },   // the grid connection (CT)
  { n: 2, x: 280, y: 170, key: "port" },   // the inverter's grid port: below its line, before meter 2's junction
  { n: 3, x: 80, y: 200, key: "batt" },    // the battery (beside its line: the nodes cover most of it on a phone)
  { n: 4, x: 150, y: 98, key: "inv" },     // the inverter's output rating (above it, clear of meter 2's line)
  { n: 5, x: 203, y: 206, key: "eps" },    // the backup (EPS) port
];

const fmtKW = (w) => (w == null ? "—" : (w / 1000).toFixed(w % 1000 === 0 ? 0 : 1) + " kW");
const fmtA = (a) => (a == null ? "—" : (Number.isInteger(a) ? a : a.toFixed(1)) + " A");
const EPS_TEXT = { ups: tr("UPS mode"), eps: tr("EPS mode"), disabled: tr("disabled") };

// usage: a "now" line — the live value against its limit
function usage(now, limit, verb) {
  if (now == null) return "";
  const pct = limit ? Math.round(100 * now / limit) : null;
  return tr("now {verb} {w}", { verb, w: fmtPower(now) }) + (pct == null ? "" : ` (${pct} %)`);
}

// limitRows: the legend's rows from the state (limits) and the power now.
function limitRows(st, p) {
  const l = st?.limits ?? {};
  const split = splitEPS(p);
  const port = split.toBoard; // + = output to the switchboard
  const g = p?.grid_w;
  return {
    grid: {
      title: tr("Grid connection"),
      limits: tr("import ≤ {iw} / {ia}, export ≤ {ew} / {ea}", { iw: fmtKW(l.import_w), ia: fmtA(l.import_current_a), ew: fmtKW(l.export_w), ea: fmtA(l.export_current_a) }),
      where: tr("Applied to the whole house at the CT clamp (as FoxESS describes it — not verified here)."),
      now: g == null ? "" : g >= 0 ? usage(g, l.import_w, tr("importing")) : usage(-g, l.export_w, tr("exporting")),
    },
    port: {
      title: tr("Inverter grid port"),
      limits: tr("draw ≤ {load} (load limit), output ≤ {gen} (generation limit)", { load: fmtKW(l.load_limit_w), gen: fmtKW(l.generation_limit_w) }),
      where: tr("Between the inverter and the switchboard. The load limit covers battery charging plus backup pass-through (verified 17 Nov); the generation limit is presumed to cap output (untested)."),
      now: port == null ? "" : port < 0 ? usage(-port, l.load_limit_w, tr("drawing")) : usage(port, l.generation_limit_w, tr("supplying")),
    },
    batt: {
      title: tr("Battery"),
      limits: tr("charge ≤ {c}, discharge ≤ {d}", { c: fmtA(l.max_charge_current_a), d: fmtA(l.max_discharge_current_a) }),
      where: tr("Battery-side (DC) current. At the pack's voltage this is far above the inverter's rating, so it does not bind."),
      now: p?.battery_w == null ? "" : tr("now {verb} {w}", { verb: p.battery_w >= 0 ? tr("charging") : tr("discharging"), w: fmtPower(p.battery_w) }),
    },
    inv: {
      title: tr("Inverter output"),
      limits: l.power_limit_pct == null ? "—" : tr("power limit {pct} % of rating", { pct: l.power_limit_pct }),
      where: tr("The inverter's total AC output (switchboard plus backup)."),
      now: p?.ac_port_w == null ? "" : tr("now {verb} {w}", { verb: p.ac_port_w >= 0 ? tr("output") : tr("input"), w: fmtPower(p.ac_port_w) }),
    },
    eps: {
      title: tr("Backup (EPS) port"),
      limits: EPS_TEXT[st?.eps_mode] ?? "—",
      where: tr("No separate limit. While the grid is up, its load counts toward the inverter grid port (2) when the battery and solar can't cover it."),
      now: p?.eps_w == null ? "" : tr("now {w}", { w: fmtPower(p.eps_w) }),
    },
  };
}

export function limitsLegend(st) {
  const rows = limitRows(st, nowPower(st));
  return `<ol class="lim-legend">${FLOW_LIMITS.map(({ n, key }) => {
    const r = rows[key];
    return `<li><span class="lim-num" aria-hidden="true">${n}</span><div>
        <div class="lim-title">${esc(r.title)}: <span class="num">${esc(r.limits)}</span></div>
        <div class="muted small">${esc(r.where)}</div>
        <div id="lim-now-${key}" class="small lim-now">${esc(r.now)}</div></div></li>`;
  }).join("")}</ol>`;
}

// paintLimits refreshes the legend's "now" lines (live updates).
export function paintLimits(st) {
  const rows = limitRows(st, nowPower(st));
  for (const { key } of FLOW_LIMITS) {
    const el = byId("lim-now-" + key);
    if (el) el.textContent = rows[key].now;
  }
}

// flowMarkup is the power-flow diagram (the dashboard's, and the
// Inverter page's with the limit markers — FLOW_LIMITS).
export function flowMarkup(withLimits) {
  const marks = withLimits
    ? FLOW_LIMITS.map((l) => `<svg class="lim-mark" x="${fx(l.x)}" y="${fy(l.y)}" overflow="visible"><circle r="10"/><text>${l.n}</text></svg>`).join("")
    : "";
  // .flow is the container (its width picks the box's shape); .flow-box
  // holds the drawing
  return `
      <div id="flow" class="flow${S.epsSeen ? " has-eps" : ""}${hasPV() ? " has-pv" : ""}${hasMeter2() ? " has-m2" : ""}" role="img"><div class="flow-box">
        <svg class="flow-lines" aria-hidden="true">
          ${FLOW_LINES.map(([k, x1, y1, x2, y2]) =>
            `<line id="fl-${k}" class="fl s-${k} idle" x1="${fx(x1)}" y1="${fy(y1)}" x2="${fx(x2)}" y2="${fy(y2)}"/>`).join("")}
          ${FLOW_LINES.map(([k]) => `<svg id="ar-${k}" class="ar s-${k} idle" overflow="visible"><path d="M-6,-5 L6,0 L-6,5 Z"/></svg>`).join("")}
          <circle class="board-dot" cx="${fx(340)}" cy="${fy(150)}" r="5"/>
        </svg>
        ${marks ? `<svg class="flow-marks" aria-hidden="true">${marks}</svg>` : ""}
        <span class="board-label muted">${esc(tr("switchboard"))}</span>
        ${flowNode("solar", esc(tr("Solar")), "a-solar")}
        ${flowNode("m2", esc(meter2Label()), "a-m2 " + meter2Cls())}
        ${flowNode("batt", esc(tr("Battery")), "a-batt")}
        <div id="inv" class="node inv a-hub" data-conv="idle" title="${esc(tr("Inverter"))}">
          <div class="inv-dc">
            <div class="node-label">${esc(tr("DC"))}</div>
            <div id="fv-dc" class="node-value">—</div>
          </div>
          <div class="inv-conv">
            <div class="node-label inv-name">${esc(tr("Inverter"))}</div>
            <svg class="inv-sym" viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="2" width="20" height="20" rx="2"/><path d="M2 22 22 2M5.5 7h6M5.5 10h6M12.5 16.5q1.75-2.5 3.5 0t3.5 0"/></svg>
          </div>
          <div class="inv-ac">
            <div class="node-label">${esc(tr("AC"))}</div>
            <div id="fv-hub" class="node-value">—</div>
          </div>
          <div id="fp-hub" class="node-phrase muted">—</div>
        </div>
        ${flowNode("home", esc(tr("Home")), "a-home")}
        ${flowNode("grid", esc(tr("Grid")), "a-grid")}
        ${flowNode("eps", esc(tr("Backup")), "a-eps")}
      </div></div>`;
}

export async function renderDashboard() {
  if (!(await loadState())) return null;
  fitRange();
  const label = RANGES.find(([r]) => r === S.histRange)?.[2] ?? "";
  return `
  <section class="panel now" aria-labelledby="now-h">
    <h2 id="now-h" class="sr-only">${esc(tr("Power now"))}</h2>
    <p id="now-mode" class="now-mode">${nowModeHTML(S.state)}</p>
    <div class="now-body">
      <div class="now-flow">
        ${flowMarkup(false)}
        <div class="sec-head now-foot">
          <span id="now-age" class="muted small grow" aria-live="off"></span>
          <div class="seg" role="group" aria-label="${esc(tr("Show power as"))}">
            ${[["now", tr("instant")], ["5m", tr("5 min avg")], ["30m", tr("30 min avg")]].map(([w, l]) =>
              `<button type="button" data-window="${w}" aria-pressed="${S.nowWindow === w}">${esc(l)}</button>`).join("")}
          </div>
        </div>
      </div>
      <div class="batt">
        <div id="soc" class="hero">—</div>
        <div id="soc-meter" class="meter" role="meter" aria-label="${esc(tr("state of charge"))}" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0">
          <div id="soc-bar" class="meter-fill"></div>
        </div>
        <p id="batt-phrase" class="batt-phrase">—</p>
        <p id="batt-eta" class="muted small" hidden></p>
        <dl class="kv small">
          <div><dt>${esc(tr("stored"))}</dt><dd id="stored-wh">—</dd></div>
          <div><dt>${esc(tr("pack voltage"))}</dt><dd id="pack-v">—</dd></div>
        </dl>
      </div>
    </div>
  </section>

  <section class="energy" aria-labelledby="energy-h">
    <div class="sec-head">
      <h2 id="energy-h">${esc(tr("Energy"))} <span class="muted">· <span id="range-label">${esc(label)}</span></span></h2>
      <div class="seg" role="group" aria-label="${esc(tr("History range"))}">
        ${RANGES.map(([r, short, , wide]) => `<button type="button" data-range="${r}" aria-pressed="${S.histRange === r}"${wide ? ' class="wide-only"' : ""}>${short}</button>`).join("")}
      </div>
    </div>
    <div id="kpis" class="kpis"></div>
    <div class="panel charts">
      <div id="sm" class="sm"></div>
      <div class="charts-foot">
        <button type="button" class="ghost small-btn" data-action="export-csv">${esc(tr("export CSV"))}</button>
        <button type="button" class="ghost small-btn" data-action="export-json">${esc(tr("export JSON"))}</button>
        <button type="button" class="ghost small-btn" data-action="toggle-hist-table" aria-expanded="false" aria-controls="hist-table">${esc(tr("show data table"))}</button>
      </div>
      <div id="hist-table" class="tablewrap" hidden></div>
    </div>
  </section>`;
}

export async function fetchAuditPage(before, replace) {
  const f = S.auditFilters;
  const params = new URLSearchParams({ limit: "100" });
  if (f.source) params.set("source", f.source);
  if (f.action) params.set("action", f.action);
  if (before) params.set("before", before);
  const resp = await apiFetch("/audit?" + params);
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return false; }
  if (!resp.ok) return false;
  const data = await resp.json();
  const items = data.items ?? [];
  S.audit.cloudHidden = !!data.cloud_hidden;
  S.audit.items = replace ? items : S.audit.items.concat(items);
  S.audit.before = items.length ? items[items.length - 1].ts : null;
  S.audit.exhausted = items.length < 100;
  return true;
}

export async function fetchMessagesPage(before, replace) {
  const f = S.msgFilters;
  const params = new URLSearchParams({ limit: "100" });
  if (f.dir) params.set("dir", f.dir);
  if (f.frame) params.set("frame", f.frame);
  if (before) params.set("before", before);
  const resp = await apiFetch("/messages?" + params);
  // the frame log needs the expert role: a lower token (403) or a
  // tokenless public session (401) gets an explanation, not the gate
  S.messages.denied = resp.status === 403 || (resp.status === 401 && S.public);
  if (S.messages.denied) return true;
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return false; }
  if (!resp.ok) return false;
  const data = await resp.json();
  const items = data.items ?? [];
  S.messages.items = replace ? items : S.messages.items.concat(items);
  S.messages.before = items.length ? items[items.length - 1].ts : null;
  S.messages.exhausted = items.length < 100;
  return true;
}

// ---------- shared page pieces (phone first) ----------

// writeNote: the per-feature availability line under a control (C-008):
// impossible on this model, or untested (an installer grant can enable it).
function writeSupport(feature) {
  return S.state?.identity?.writes?.[feature] ?? "verified";
}

export function writeNote(feature) {
  const s = writeSupport(feature);
  if (s === "unmapped") return `<p class="note warn">${esc(tr("Not available on this inverter model yet — the setting is not mapped. Sharing a device summary (System → Help) helps add it."))}</p>`;
  if (s === "not_supported") return `<p class="note warn">${esc(tr("This inverter does not support this setting."))}</p>`;
  if (s === "untested") return `<p class="note warn">${esc(tr("Untested on this inverter model. An installer can enable untested writes under Inverter → About this inverter."))}</p>`;
  return "";
}

export function writable(feature) {
  const s = writeSupport(feature);
  return s === "verified" || s === "untested";
}

export function pageHead(title, sub) {
  return `<header class="page-head"><h2>${esc(title)}</h2>${sub ? `<p class="muted">${sub}</p>` : ""}</header>`;
}

// fmtAgo: a short relative time ("4 min ago"), the absolute time in the title.
export function dayLabel(ts) {
  const d = new Date(ts);
  const today = new Date();
  const y = new Date(); y.setDate(today.getDate() - 1);
  if (d.toDateString() === today.toDateString()) return tr("Today");
  if (d.toDateString() === y.toDateString()) return tr("Yesterday");
  return d.toLocaleDateString(locale(), { weekday: "short", day: "numeric", month: "short" });
}

// ---------- control ----------


hooks.paintNow = paintNow;
hooks.paintLimits = paintLimits;
hooks.stopHistTimer = stopHistTimer;
hooks.stopFreshTimer = stopFreshTimer;
hooks.stopSocTimer = stopSocTimer;
hooks.stopAvgTimer = stopAvgTimer;
