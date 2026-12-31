// @ts-check
import "./actions.js"; // side effect: registers the delegated dispatchers and hooks
import { renderAudit } from "./activity.js";
import { afterCloud, renderCloud, renderMessages } from "./cloud.js";
import { renderControl } from "./control.js";
import { $, API, S, applyRoleLocks, authed, byId, dashOnly, editing, enterApp, esc, feed, gate, paintFeed, probePublic, setBusy, setToken, toast } from "./core.js";
import { afterDashboard, renderDashboard, watchWide } from "./dashboard.js";
import { renderDevice } from "./device.js";
import { hooks } from "./hooks.js";
import { tr } from "./i18n.js";
import { refreshProfiles } from "./profiles.js";
import { renderSchedule } from "./schedule.js";
import { refreshBudget, renderAccess, renderNotifications, renderQuirks, renderReport, renderSite, renderStorage, renderUpdates } from "./settings.js";
import { renderSetup, scanPoll } from "./setup.js";
import { renderNotices, renderSystem } from "./system.js";

// ---------- router ----------

// The pages, by what a visitor comes to do (owner, 2026-11-20): Home
// (now), Schedule (when), Inverter (its settings and what it is),
// Activity (what happened) and System (foxess-local itself: a hub).
const ROUTES = {
  "dashboard": renderDashboard,
  "schedule": renderSchedule,
  "inverter": renderControl,
  "device": renderDevice,
  "quirks": renderQuirks,
  "activity": renderAudit,
  "notices": renderNotices,
  "messages": renderMessages,
  "system": renderSystem,
  "cloud": renderCloud,
  "notifications": renderNotifications,
  "access": renderAccess,
  "updates": renderUpdates,
  "site": renderSite,
  "storage": renderStorage,
  "help": renderReport,
  "setup": renderSetup,
};

// old links keep working
const ROUTE_ALIASES = {
  "audit": "activity", "maintenance": "cloud", "control": "inverter",
  "more": "system", "settings": "system", "report": "help",
};

const ROUTE_TITLES = {
  "dashboard": tr("Home"), "schedule": tr("Schedule"), "inverter": tr("Inverter"),
  "device": tr("About this inverter"), "quirks": tr("Inverter quirks"),
  "activity": tr("Activity"), "notices": tr("Notices"), "messages": tr("Frame messages"), "system": tr("System"),
  "cloud": tr("FoxESS cloud"), "notifications": tr("Notifications"), "access": tr("Access"),
  "updates": tr("Updates"), "site": tr("Site"), "storage": tr("Storage"), "help": tr("Help"),
  "setup": tr("Setup"),
};

// FORWARD_NAME: the cloud-forwarding modes' display names.

// the primary nav item each route lives under
const NAV_OF = {
  "device": "inverter", "quirks": "inverter", "messages": "activity", "notices": "activity",
  "cloud": "system", "notifications": "system", "access": "system", "updates": "system",
  "site": "system", "storage": "system", "help": "system", "setup": "system",
};

function routeName() {
  if (dashOnly()) return "dashboard";
  let h = location.hash.replace(/^#\/?/, "");
  h = ROUTE_ALIASES[h] ?? h;
  return ROUTES[h] ? h : "dashboard";
}

function markTab() {
  const r = routeName();
  const nav = NAV_OF[r] ?? r;
  for (const a of document.querySelectorAll("#tabs a, #tabbar a")) {
    const active = a.dataset.route === nav;
    a.classList.toggle("active", active);
    if (active) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
}

let renderSeq = 0;


// AFTER: post-render hooks per route (the charts need the DOM in #view).
const AFTER = { "device": () => scanPoll(), "dashboard": afterDashboard, "cloud": afterCloud, "schedule": afterSchedule, "inverter": afterInverter };

// The Schedule and Inverter pages are drawn from what the page holds;
// what they must ask for is filled in when it arrives.
function afterInverter() {
  hooks.paintNow(S.state);
  refreshBudget();
}

// afterSchedule positions the timeline blocks (CSSOM, CSP-safe).
function afterSchedule() {
  for (const b of byId("view").querySelectorAll(".tl-block")) {
    b.style.setProperty("--a", b.dataset.a);
    b.style.setProperty("--b", b.dataset.b);
  }
  refreshProfiles();
}

// renderNow applies a render that was deferred by a gate below.

async function appRender() {
  if (!authed()) return;
  // A full re-render replaces #view and would detach any in-flight
  // command's source element, so htmx:finally:request (dispatched on
  // that element) would never reach the body listener and the busy
  // state would stick. Defer the render until the command settles —
  // the settlement handlers (after:request / finally) re-render.
  if (S.cmdBusy > 0) {
    hooks.renderPending = true;
    return;
  }
  const seq = ++renderSeq;
  clearInterval(S.maintTimer);
  clearInterval(S.synTimer);
  markTab();
  if (routeName() !== "dashboard") {
    hooks.stopHistTimer();
    hooks.stopFreshTimer();
    hooks.stopSocTimer();
    hooks.stopAvgTimer();
  }
  const html = await ROUTES[routeName()]();
  if (seq !== renderSeq || !html) return; // superseded or gated mid-fetch
  const view = byId("view");
  // every view gets a level-one heading (visually hidden: the tab bar
  // shows where you are) and a matching document title (WCAG 2.4.2)
  const title = ROUTE_TITLES[routeName()] ?? "foxesslocal";
  document.title = title + " · foxesslocal";
  // the shell's layout may depend on the page (the wide dashboard)
  byId("app").dataset.route = routeName();
  view.innerHTML = `<h1 class="sr-only">${esc(title)}</h1>` + html;
  // another page starts at its top: the views share one document, so the
  // window kept the last one's scroll (owner, 2026-11-20); re-rendering
  // the same page (live updates, a save) keeps the reader's place
  if (S.shownRoute !== routeName()) {
    S.shownRoute = routeName();
    window.scrollTo(0, 0);
  }
  hooks.paintDeviceBanner();
  watchWide();
  htmx.process(view);
  applyRoleLocks(view);
  if (AFTER[routeName()]) AFTER[routeName()]();
  setBusy(S.cmdBusy > 0);
}


// ---------- init ----------

// RETRY_S: the waits, in seconds, between attempts to reach a service
// that is not answering (a restart takes from seconds to a minute); the
// last repeats.
const RETRY_S = [1, 2, 3, 5];

async function init() {
  checkUITag();
  if (!S.token) {
    // No stored token: probe public read-only access (config flag,
    // default on — spec §5.5) before falling back to the gate.
    if (!(await probePublic())) gate(tr("sign in to use foxesslocal"));
    return;
  }
  // Only a rejection (401) drops the stored token. Anything else — the
  // service restarting after an update, a reverse proxy's 502 while it
  // does — keeps it and tries again until the service answers, or until
  // a sign-in from the gate replaces the token.
  const token = S.token;
  for (let n = 0; S.token === token; n++) {
    let resp = null;
    try {
      resp = await fetch(API + "/state", { headers: { Authorization: "Bearer " + token } });
    } catch { /* not answering: retried */ }
    if (S.token !== token) return;
    if (resp?.status === 401) {
      setToken("");
      gate(tr("the stored token was rejected — sign in again"));
      return;
    }
    if (resp?.ok) {
      S.state = await resp.json();
      S.forwardMode = { mode: S.state.forward_mode };
      enterApp();
      return;
    }
    const wait = RETRY_S[Math.min(n, RETRY_S.length - 1)];
    waitScreen(tr("foxess-local is not answering yet — it may be restarting. Trying again in {s} s…", { s: wait }));
    await new Promise((r) => setTimeout(r, wait * 1000));
  }
}

// waitScreen: the gate with a status line, the stored token kept (no
// sign-in dialog; the gate's button still offers one).
function waitScreen(msg) {
  byId("app").hidden = true;
  byId("app").setAttribute("inert", "");
  byId("gate-msg").textContent = msg;
  byId("gate").hidden = false;
}

// ---------- a new version: reload into its UI ----------
// The page runs the code and templates of the release that served it.
// When the service answers as another version (an update applied from
// this page or automatically, seen when the live stream reconnects
// after the restart), the page reloads to match — after any unsaved
// edit is saved or discarded.
function checkVersion(v) {
  if (!v) return;
  if (!S.pageVersion) {
    S.pageVersion = v;
    return;
  }
  if (v === S.pageVersion) return;
  reloadIntoNew(v);
}

// reloadIntoNew reloads the page into the release the service runs —
// after any unsaved edit is saved or discarded.
function reloadIntoNew(v) {
  if (S.reloadPending) return;
  S.reloadPending = true;
  if (!editing()) {
    location.reload();
    return;
  }
  toast(tr("foxess-local is now {v}: the page reloads once your changes are saved or discarded", { v }), "warn");
  const t = setInterval(() => {
    if (editing()) return;
    clearInterval(t);
    location.reload();
  }, 2000);
}

// PAGE_TAG is the UI tag this code was loaded under (static/v-<tag>/,
// named by the shell): a hash of the release's UI files. A browser can
// run a cached page without asking the service (back/forward, a
// restored or discarded tab), and the version from GET /config cannot
// tell: it is the service's, not the page's. So the page compares its
// tag with the service's (static/ui-tag) on load, on every reconnect
// and when it is shown again, and reloads when they differ — at most
// once a minute, so a proxy that keeps serving an old shell never
// loops.
const PAGE_TAG = /\/static\/v-([0-9a-f]+)\//.exec(import.meta.url)?.[1] ?? null;
const RELOAD_KEY = "foxess-ui-reload";

async function checkUITag() {
  if (!PAGE_TAG || S.reloadPending) return;
  let tag = "";
  try {
    const r = await fetch(new URL("static/ui-tag", document.baseURI), { cache: "no-store" });
    if (!r.ok) return;
    tag = (await r.text()).trim();
  } catch { return; /* not answering: checked again on reconnect */ }
  if (!tag || tag === PAGE_TAG) return;
  try {
    if (Date.now() - (Number(sessionStorage.getItem(RELOAD_KEY)) || 0) < 60_000) return;
    sessionStorage.setItem(RELOAD_KEY, String(Date.now()));
  } catch { /* no storage: reloadPending still allows one reload */ }
  reloadIntoNew(S.cfg?.version ?? tr("the new release"));
}

window.addEventListener("pageshow", (e) => { if (e.persisted) checkUITag(); });
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible") {
    feed.visible(Date.now()); // time hidden does not count towards the feed's grace
    paintFeed();
    checkUITag();
  }
});

hooks.render = appRender;
hooks.renderNow = () => { if (!hooks.renderPending) return; hooks.renderPending = false; appRender(); };
hooks.routeName = routeName;
hooks.checkVersion = checkVersion;
hooks.checkUITag = checkUITag;
init();
