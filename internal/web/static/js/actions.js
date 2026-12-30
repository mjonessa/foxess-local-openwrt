// @ts-check
import { captureDelete, captureDownload, firmwareDelete, firmwareDownload } from "./cloud.js";
import { FORCE_MODES } from "./constants.js";
import { $, BODY_SPECS, S, authed, byId, dashOnly, esc, gate, lastToken, loginSubmit, openLogin, savePref, signOut, toast } from "./core.js";
import { RANGES, download, exportCSV, exportJSON, fetchAuditPage, fetchMessagesPage, histData, renderHistTable, renderHistory, startAvgTimer } from "./dashboard.js";
import { hooks } from "./hooks.js";
import { setLang, tr } from "./i18n.js";
import { lockApply, profileAction } from "./profiles.js";
import { schedKind } from "./schedule.js";
import { bundleDownload, notifySave, notifyTest, quirkSave, reportDownload, tuningSave, updateChoicesSave } from "./settings.js";
import { scanStart, setupAction } from "./setup.js";

// ---------- unverified-model banner ----------

export function paintDeviceBanner() {
  const b = byId("banner-device");
  const id = S.state?.identity;
  if (!id?.model || id.verified_profile) {
    b.hidden = true;
    return;
  }
  b.hidden = false;
  b.innerHTML = esc(tr("Unverified inverter model: {model} fw {fw}. Monitoring works; some settings may be unavailable.", { model: id.model, fw: id.firmware?.master ?? "?" })) +
    (dashOnly() ? "" : ` <a href="#/settings">${esc(tr("Share a device summary to help add support."))}</a>`);
}

// ---------- command body builders ----------
// The flat form→JSON commands are finalized in the htmx:before:request hook
// (BODY_SPECS); only the schedule body is nested enough to need a
// builder.

// scheduleBody reads the schedule form's named fields into the
// nested Schedule PUT body (disabled groups zero-filled).
// schedAdd brings up the next unused group as a new, enabled window.
function schedAdd() {
  const f = byId("schedule-form");
  const g = f?.querySelector(".group[data-unused][hidden]");
  if (!g) return;
  g.hidden = false;
  byId("sched-none")?.remove();
  const sw = g.querySelector('input[name$="-enabled"]');
  sw.checked = true;
  sw.dispatchEvent(new Event("change", { bubbles: true }));
  if (!f.querySelector(".group[data-unused][hidden]")) f.querySelector('[data-action="sched-add"]').disabled = true;
}

// whole: for a profile, every setting as the form shows it — an absent one
// would keep what the last schedule left on the inverter. The settings the
// inverter has not reported (data-unread) stay out unless typed.
export function scheduleBody(f, whole = false) {
  if (!f) return { enabled: false, groups: [] };
  const groups = [];
  for (let i = 1; i <= 8; i++) {
    const q = (n) => f.querySelector(`[name="g${i}-${n}"]`);
    const enabled = q("enabled")?.checked ?? false;
    const iv = (el) => {
      const n = Number(el?.value);
      return Number.isFinite(n) ? Math.trunc(n) : 0;
    };
    // the window's export limit: as typed; cleared → none (only when a
    // limit is held); empty with none held → absent (the inverter keeps it)
    let exportLimit;
    const exp = q("exp");
    if (enabled && exp) {
      const held = exp.dataset.held === "" ? null : Number(exp.dataset.held);
      if (exp.value.trim() !== "") exportLimit = iv(exp);
      else if (held != null && (whole || held < 99999)) exportLimit = 100000;
    }
    // the window's import limit: as typed (0 is a real value); empty
    // keeps what the inverter holds (absent from the request)
    let importLimit;
    const imp = q("imp");
    if (enabled && imp && imp.value.trim() !== "") importLimit = iv(imp);
    const base = whole ? f.querySelector(`.default-mode[data-group="${i}"]`)?.dataset : null;
    if (base?.exp) exportLimit = Number(base.exp);
    if (base?.imp) importLimit = Number(base.imp);
    // a force window's after-cutoff action and from-PV flag: sent when
    // the inverter's held value is known (the cloud pushes the full
    // table), otherwise only once the control moved away from its
    // rendered initial state — never turn an unknown flag off by
    // accident. forceRow re-reads the mode select: it may have changed
    // since render.
    const forceRow = FORCE_MODES.includes(q("mode").value);
    const afterSel = q("after");
    const pvBox = q("pv");
    let afterCutoff, pv;
    if (enabled && forceRow && afterSel) {
      const held = afterSel.dataset.held;
      if (whole || held !== "" || afterSel.value !== afterSel.dataset.init) afterCutoff = afterSel.value;
    }
    if (enabled && forceRow && pvBox) {
      const held = pvBox.dataset.held;
      const known = whole && f.querySelector(`.group[data-group="${i}"]`)?.dataset.unread == null;
      if (known || held !== "" || (pvBox.checked ? "1" : "0") !== pvBox.dataset.init) pv = pvBox.checked;
    }
    groups.push({
      index: i,
      enabled,
      start: enabled ? q("start").value : "00:00",
      end: enabled ? q("end").value : "00:00",
      work_mode: enabled ? q("mode").value : "self-use",
      max_soc_pct: enabled ? iv(q("maxsoc")) : 0,
      min_soc_on_grid_pct: enabled ? iv(q("minsoc")) : 0,
      fd_soc_pct: enabled ? iv(q("fdsoc")) : 0,
      fd_pwr_w: enabled ? iv(q("fdpwr")) : 0,
      ...(exportLimit != null ? { export_limit_w: exportLimit } : {}),
      ...(importLimit != null ? { import_limit_w: importLimit } : {}),
      ...(afterCutoff != null ? { after_cutoff: afterCutoff } : {}),
      ...(pv != null ? { pv } : {}),
    });
  }
  return {
    enabled: f.querySelector('[name="enabled"]')?.checked ?? false,
    groups,
    // the table this form was filled from: the save is refused when the
    // inverter's is another one by now (absent: not fully read yet)
    ...(f.dataset.revision ? { revision: f.dataset.revision } : {}),
  };
}

// ---------- delegated interactions ----------

document.addEventListener("click", async (e) => {
  if (e.target.closest("#gate-signin")) {
    e.preventDefault();
    openLogin();
    return;
  }
  const t = e.target.closest("[data-action]");
  if (!t) return;
  switch (t.dataset.action) {
    case "confirm-cancel":
      byId("dlg-confirm").close();
      break;
    case "sign-out":
      signOut();
      break;
    case "sign-in":
      openLogin();
      break;
    case "skip":
      e.preventDefault();
      byId("view").focus();
      break;
    case "export-csv":
      if (histData) exportCSV(histData);
      else toast(tr("history not loaded yet"), "warn");
      break;
    case "export-json":
      if (histData) exportJSON(histData);
      else toast(tr("history not loaded yet"), "warn");
      break;
    case "toggle-hist-table": {
      const tbl = byId("hist-table");
      if (!tbl) break;
      tbl.hidden = !tbl.hidden;
      t.setAttribute("aria-expanded", String(!tbl.hidden));
      t.textContent = tbl.hidden ? tr("show data table") : tr("hide data table");
      if (!tbl.hidden && histData) renderHistTable(histData);
      break;
    }
    case "login-cancel":
      byId("dlg-login").close();
      break;
    case "token-copy":
      try {
        await navigator.clipboard.writeText(lastToken);
        toast(tr("token copied to clipboard"));
      } catch {
        toast(tr("clipboard blocked — select the token text and copy manually"), "warn");
      }
      break;
    case "audit-more":
      if (!S.audit.exhausted && S.audit.before) {
        if (await fetchAuditPage(S.audit.before, false)) hooks.render();
      }
      break;
    case "sched-add":
      schedAdd();
      break;
    case "sched-reset":
      S.profileEdit = null;
      hooks.render();
      break;
    case "profile-save":
    case "profile-update":
    case "profile-save-apply":
    case "profile-edit":
    case "profile-apply":
    case "profile-delete":
      profileAction(t.dataset.action, t.dataset.id);
      break;
    case "bundle-download":
      bundleDownload();
      break;
    case "capture-download":
      captureDownload(t.dataset.id);
      break;
    case "capture-delete":
      captureDelete(t.dataset.id);
      break;
    case "firmware-download":
      firmwareDownload(t.dataset.id);
      break;
    case "firmware-delete":
      firmwareDelete(t.dataset.id);
      break;
    case "notify-save":
      notifySave();
      break;
    case "tuning-save":
      tuningSave();
      break;
    case "quirk-save":
      quirkSave(t.dataset.id, false);
      break;
    case "quirk-reset":
      quirkSave(t.dataset.id, true);
      break;
    case "update-choices":
      updateChoicesSave();
      break;
    case "notify-test":
      notifyTest();
      break;
    case "report-download":
      reportDownload();
      break;
    case "scan-start":
      scanStart();
      break;
    case "setup-refresh":
    case "setup-zone":
    case "setup-m2":
    case "setup-soc-estimate":
    case "setup-soc-estimate-reset":
    case "setup-clock-tol":
    case "setup-clock-tol-reset":
    case "setup-set-clock":
    case "setup-capacity":
    case "setup-access":
    case "setup-finish":
      setupAction(t.dataset.action);
      break;
    case "messages-more":
      if (!S.messages.exhausted && S.messages.before) {
        if (await fetchMessagesPage(S.messages.before, false)) hooks.render();
      }
      break;
  }
});

// Now window switch (instant / trailing average)
document.body.addEventListener("click", (e) => {
  const b = e.target.closest("[data-window]");
  if (!b || !authed()) return;
  S.nowWindow = b.dataset.window;
  savePref("fl.nowWindow", S.nowWindow);
  S.avg = null;
  for (const x of byId("view").querySelectorAll("[data-window]")) {
    x.setAttribute("aria-pressed", String(x === b));
  }
  hooks.paintNow(S.state);
  startAvgTimer();
});

// history range switch (delegated; CSP forbids inline handlers)
document.body.addEventListener("click", (e) => {
  const b = e.target.closest("[data-range]");
  if (!b || !authed()) return;
  S.histRange = b.dataset.range;
  savePref("fl.histRange", S.histRange);
  for (const x of byId("view").querySelectorAll("[data-range]")) {
    x.setAttribute("aria-pressed", String(x === b));
  }
  const lbl = byId("range-label");
  if (lbl) lbl.textContent = RANGES.find(([r]) => r === S.histRange)?.[2] ?? "";
  renderHistory(S.histRange);
});

document.addEventListener("submit", (e) => {
  if (e.target.id === "login-form") {
    e.preventDefault();
    loginSubmit();
  } else if (e.target.id === "audit-form") {
    e.preventDefault();
    const action = e.submitter?.name === "action" ? e.submitter.value : S.auditFilters.action;
    S.auditFilters = { source: e.target.source.value.trim(), action };
    S.audit = { items: [], before: null, exhausted: false, stale: false };
    hooks.render();
  } else if (e.target.id === "messages-form") {
    e.preventDefault();
    S.msgFilters = { dir: /** @type {any} */ (e.target).dir.value, frame: /** @type {any} */ (e.target).frame.value };
    S.messages = { items: [], before: null, exhausted: false };
    hooks.render();
  }
});

// schedule interactions: the master switch and a group's switch
// enable/disable its fields (disabled fields are skipped by native
// validation); the mode decides whether the force-charge fields apply;
// any edit marks the form unsaved.
document.addEventListener("change", (e) => {
  const f = byId("schedule-form");
  if (!f || !f.contains(e.target)) return;
  const dirty = byId("sched-dirty");
  if (dirty) { dirty.textContent = tr("Unsaved changes"); dirty.classList.add("warn"); }
  lockApply();
  if (e.target.id === "sched-enabled") {
    f.querySelector(".groups")?.classList.toggle("master-off", !e.target.checked);
    return;
  }
  const g = e.target.closest(".group");
  if (!g) return;
  if (e.target.name?.endsWith("-enabled")) {
    g.classList.toggle("on", e.target.checked);
    g.querySelectorAll("details input, details select").forEach((el) => { el.disabled = !e.target.checked; });
    if (e.target.checked) /** @type {any} */ (g.querySelector("details")).open = true;
  } else if (e.target.name?.endsWith("-mode")) {
    const force = FORCE_MODES.includes(e.target.value);
    g.querySelectorAll(".force").forEach((el) => { el.hidden = !force; });
    g.className = g.className.replace(/k-\w+/, "k-" + schedKind(e.target.value));
    // keep the force-row labels truthful until the next render: the power
    // label and the solar checkbox label follow the mode now (greptile
    // P2, 2026-12-20).
    const chgNow = e.target.value === "force-charge";
    const powLab = g.querySelector('input[name$="-fdpwr"]')?.closest("label");
    if (powLab?.firstChild) powLab.firstChild.textContent = chgNow ? tr("Charge from grid") : tr("Power");
    const pvLab = g.querySelector('input[name$="-pv"]')?.closest("label");
    if (pvLab?.lastChild) pvLab.lastChild.textContent = " " + (chgNow ? tr("Charge from solar") : tr("Discharge with solar"));
  }
});

// the UI language: kept on this device; the page reloads into it
document.addEventListener("change", (e) => {
  if (e.target.id === "lang-select") setLang(e.target.value);
});

window.addEventListener("hashchange", () => {
  // leaving the page ends the edit: the Schedule page never reopens as
  // an editor, so a stale editor cannot be applied by accident
  S.profileEdit = null;
  if (authed()) hooks.render();
});

hooks.paintDeviceBanner = paintDeviceBanner;
hooks.scheduleBody = scheduleBody;
