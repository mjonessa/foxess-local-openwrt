// @ts-check
import { FORWARD_TEXT } from "./shared.js";
import { $, API, CODE_TEXT, S, apiFetch, byId, confirmDlg, esc, gate, problemOf, refreshMeta, toast } from "./core.js";
import { loadState, pageHead } from "./dashboard.js";
import { hooks } from "./hooks.js";
import { tr } from "./i18n.js";
import { SOURCE_TEXT, accessPanel, capacityPanel, forwardPanel, loadSiteCtx, setupSave, zonePanel } from "./shared.js";

let scanTimer = 0;

// paintScan shows a scan's progress; done points at the report.
function paintScan(st) {
  const el = byId("scan-status");
  if (!el || !st) return;
  if (st.state === "running") {
    el.textContent = tr("Scanning… {done} of {total} reads", { done: st.blocks_done, total: st.blocks_total });
  } else if (st.state === "done") {
    el.innerHTML = esc(tr("Done: {ok} of {total} reads answered", { ok: st.blocks_ok, total: st.blocks_total })) +
      (st.blocks_failed ? esc(tr(", {n} refused by the inverter (expected for registers it does not have)", { n: st.blocks_failed })) : "") +
      `. <a href="#/report">${esc(tr("Report it"))}</a> ${esc(tr("to share the result."))}`;
  } else {
    el.textContent = "";
  }
}

export async function scanPoll() {
  clearTimeout(scanTimer);
  const r = await apiFetch("/device-scan");
  if (!r.ok) return;
  const st = await r.json();
  paintScan(st);
  if (st.state === "running") scanTimer = setTimeout(scanPoll, 1000);
}

export async function scanStart() {
  const r = await apiFetch("/device-scan", { method: "POST" });
  if (!r.ok && r.status !== 409) {
    const p = await problemOf(r);
    toast(`${p.code ?? "error"}: ${CODE_TEXT[p.code] ? CODE_TEXT[p.code](p) : (p.detail ?? p.title)}`, "error");
    return;
  }
  scanPoll();
}

// ---------- setup wizard (F12) ----------

const CHECK_CHIP = { ok: [tr("ok"), "ok"], warn: [tr("check"), "warn"], fail: [tr("needs attention"), "err"], pending: [tr("waiting"), "muted"] };

// CHECK_TITLE: the setup checks' titles by id (their details come from
// the server, in English)
const CHECK_TITLE = {
  inverter_connected: tr("Inverter connected"), identified: tr("Inverter identified"),
  verified: tr("Settings support"), clock: tr("Clocks agree"), clock_keeping: tr("Clock keeping"), battery_capacity: tr("Battery capacity"),
};

export async function renderSetup() {
  const sr = await apiFetch("/setup");
  if (sr.status === 401) { gate(tr("the token was rejected — sign in again")); return null; }
  if (!sr.ok) {
    const p = await problemOf(sr);
    return `${pageHead(tr("Setup"))}<article class="panel"><p class="muted">${esc(p.code === "insufficient_role"
      ? tr("Setup needs an installer token (yours: {role}).", { role: p.token_role }) : tr("Setup is not available on this server."))}</p></article>`;
  }
  if (!(await loadState())) return null;
  const s = await sr.json();
  const ctx = await loadSiteCtx(s);
  const checks = s.checks.map((c) => {
    const [txt, cls] = CHECK_CHIP[c.status] ?? [c.status, "muted"];
    return `<li class="item">
      <div class="item-main">
        <div class="item-title">${esc(CHECK_TITLE[c.id] ?? c.title)} <span class="chip ${cls}">${esc(txt)}</span></div>
        <div class="item-meta muted small">${esc(c.detail)}</div>
        ${c.fix && c.status !== "ok" ? `<p class="small">${esc(c.fix)}</p>` : ""}
        ${c.action === "set_clock" ? `<button type="button" class="ghost" data-action="setup-set-clock">${esc(tr("Set the inverter's clock"))}</button>` : ""}
      </div></li>`;
  }).join("");
  // waiting checks need only time; a failed one needs the owner
  const allOk = s.checks.every((c) => c.status !== "fail");

  return `<div class="setup">
  ${pageHead(tr("Setup"), esc(s.completed ? tr("Setup was completed; you can change anything here at any time.") : tr("A few checks and choices to get foxesslocal running. Everything can be changed later.")))}
  <article class="panel">
    <h3>1 · ${esc(tr("Checks"))}</h3>
    <ul class="list compact">${checks}</ul>
    <button type="button" class="ghost" data-action="setup-refresh">${esc(tr("Check again"))}</button>
  </article>
  ${zonePanel(ctx, null, 2)}
  ${capacityPanel(ctx, 3)}
  ${forwardPanel(4)}
  ${accessPanel(ctx, 5)}
  <article class="panel">
    <h3>6 · ${esc(tr("Done"))}</h3>
    <p class="muted small">${esc(tr("Each step saves on its own and is also on its own page under System (Site, FoxESS cloud, Access). Marking setup as done only stops this page opening by itself when an installer signs in."))}
      ${esc(allOk ? tr("Everything needed is in place.") : tr("Some checks still need attention: you can mark it done now and come back."))}</p>
    ${s.completed ? `<p class="small">${esc(tr("Setup is marked as done."))}</p>`
      : `<button type="button" class="cmd" data-action="setup-finish">${esc(tr("Mark setup as done"))}</button>`}
  </article></div>`;
}

// saveZone stores the site time zone; when the inverter's clock
// disagrees with it (409 zone_mismatch), the owner confirms and the
// inverter's clock is set to it.
async function saveZone(z) {
  const body = JSON.stringify({ "site.time_zone": z });
  const put = (q) => apiFetch("/settings" + q, { method: "PUT", headers: { "Content-Type": "application/json" }, body });
  let r = await put("");
  if (r.status === 409) {
    const p = await problemOf(r);
    if (p.code !== "zone_mismatch") { toast(tr("not saved"), "err", p.detail ?? p.title); return false; }
    if (!(await confirmDlg(tr("The inverter's clock disagrees"), `${p.detail ?? ""}\n\n${tr("Save this time zone anyway and set the inverter's clock to it?")}`,
      tr("Save and set the clock")))) return false;
    r = await put("?confirm=zone");
    if (!r.ok) { const q = await problemOf(r); toast(tr("not saved"), "err", q.detail ?? q.title); return false; }
    toast(tr("time zone saved"));
    await setInverterClock();
    return true;
  }
  if (!r.ok) { const p = await problemOf(r); toast(tr("not saved"), "err", (CODE_TEXT[p.code] ?? (() => p.detail ?? p.title))(p)); return false; }
  toast(tr("time zone saved"));
  return true;
}

// setInverterClock sets the inverter's clock to the site's time now.
async function setInverterClock() {
  const r = await apiFetch("/clock/set", { method: "POST" });
  if (!r.ok) {
    const p = await problemOf(r);
    toast(tr("the inverter's clock was not set"), "err", (CODE_TEXT[p.code] ?? (() => p.detail ?? p.title))(p));
    return false;
  }
  const b = await r.json();
  toast(tr("inverter clock set to {time}", { time: b.set_to.replace("T", " ") }));
  return true;
}

export async function setupAction(action) {
  switch (action) {
    case "setup-refresh":
      hooks.render();
      break;
    case "setup-capacity": {
      const kwh = parseFloat(byId("setup-capacity").value);
      if (!(kwh > 0)) { toast(tr("enter the usable capacity in kWh"), "warn"); return; }
      if (await setupSave("/settings", "PUT", { "battery.capacity_wh": Math.round(kwh * 1000) }, tr("battery capacity saved"))) hooks.render();
      break;
    }
    case "setup-m2": {
      const pick = byId("setup-m2").value;
      const label = pick === "own" ? byId("setup-m2-own").value.trim() : pick;
      if (!label) { toast(tr("name what the second CT measures"), "warn"); return; }
      if (await setupSave("/settings", "PUT", { "site.meter2_label": label }, tr("saved"))) hooks.render();
      break;
    }
    case "setup-soc-estimate":
    case "setup-soc-estimate-reset": {
      const pick = action.endsWith("-reset") ? null : document.querySelector('input[name="soc-estimate"]:checked')?.value;
      if (pick === undefined) return;
      if (await setupSave("/settings", "PUT", { "battery.soc_estimate": pick }, tr("saved"))) hooks.render();
      break;
    }
    case "setup-clock-tol":
    case "setup-clock-tol-reset": {
      const n = action.endsWith("-reset") ? null : Number(byId("setup-clock-tol").value);
      if (n !== null && !(Number.isInteger(n) && n >= 2 && n <= 60)) { toast(tr("enter a whole number of seconds from 2 to 60"), "warn"); return; }
      if (await setupSave("/settings", "PUT", { "site.clock_tolerance_s": n }, tr("saved"))) hooks.render();
      break;
    }
    case "setup-zone": {
      const z = byId("setup-zone").value.trim();
      if (!z) { toast(tr("choose the inverter's time zone"), "warn"); return; }
      if (await saveZone(z)) hooks.render();
      break;
    }
    case "setup-set-clock": {
      const set = await apiFetch("/settings");
      const z = set.ok ? (await set.json()).settings.find((x) => x.key === "site.time_zone")?.value : null;
      if (!z) { toast(tr("choose the inverter's time zone"), "warn"); return; }
      if (!(await confirmDlg(tr("Set the inverter's clock?"),
        tr("The inverter's clock will be set to {zone} time now. Its schedule runs on this clock.", { zone: z }), tr("Set the clock")))) return;
      if (await setInverterClock()) hooks.render();
      break;
    }
    case "setup-access": {
      const pub = byId("setup-public").checked;
      const all = pub && byId("setup-public-all").checked;
      if (await setupSave("/settings", "PUT", { "access.public_read_only": pub, "access.public_all_pages": all }, tr("access saved"))) {
        S.cfg = null;
        refreshMeta();
        hooks.render();
      }
      break;
    }
    case "setup-finish": {
      const r = await apiFetch("/setup/complete", { method: "POST" });
      if (!r.ok) { toast(tr("could not record setup"), "err"); return; }
      toast(tr("setup complete"));
      location.hash = "#/dashboard";
      break;
    }
  }
}

// ---------- device ----------

