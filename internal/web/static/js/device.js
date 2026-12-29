// @ts-check
import { $, API, S, apiFetch, esc } from "./core.js";
import { loadState, pageHead } from "./dashboard.js";
import { tr } from "./i18n.js";

const LEVEL_TEXT = {
  exact: [tr("verified"), "ok"], compatible: [tr("compatible"), "warn"], tentative: [tr("tentative"), "warn"],
  pending: [tr("not read yet"), "muted"], unknown: [tr("not trusted"), "err"],
};

export async function renderDevice() {
  if (!(await loadState())) return null;
  const id = S.state.identity ?? {};
  let ov = null;
  try {
    const r = await apiFetch("/write-override");
    if (r.ok) ov = await r.json();
  } catch { /* shown without the grant state */ }
  const fw = id.firmware ?? {};
  const v = (s) => esc(s || tr("not seen yet"));
  const status = id.verified_profile
    ? `<p class="note ok">${esc(tr("Verified model and firmware ({profile}): every setting here has been confirmed on this exact inverter.", { profile: id.verified_profile }))}</p>`
    : `<p class="note warn">${esc(tr("This model or firmware is not verified yet. Monitoring works; settings show whether they are available, untested or not mapped."))}</p>`;
  const rows = Object.keys(COMPAT_LABEL).filter((k) => id.compatibility?.[k]).map((k) => {
    const [txt, cls] = LEVEL_TEXT[id.compatibility[k]] ?? [id.compatibility[k], "muted"];
    return `<div><dt>${esc(COMPAT_LABEL[k])}</dt><dd><span class="chip ${cls}">${esc(txt)}</span></dd></div>`;
  }).join("");
  return `
  ${pageHead(tr("About this inverter"))}
  <section class="stack-flow">
    <article class="panel">
      <h3>${esc(tr("Inverter"))}</h3>
      <dl class="kv">
        <div><dt>${esc(tr("Model"))}</dt><dd>${v(id.model)}</dd></div>
        <div><dt>${esc(tr("Serial"))}</dt><dd class="num">${v(id.sn)}</dd></div>
        <div><dt>${esc(tr("Firmware"))}</dt><dd class="num">${v(fw.master)} / ${v(fw.slave)} / ${v(fw.manager)}</dd></div>
      </dl>
      ${status}
    </article>
    <article class="panel">
      <h3>${esc(tr("Confidence per feature"))}</h3>
      <dl class="kv">${rows || `<div><dt>—</dt><dd class="muted">${esc(tr("not evaluated yet"))}</dd></div>`}</dl>
      <p class="muted small">${esc(tr("Re-checked on every reading."))} <a href="${API}/compatibility" target="_blank" rel="noopener">${esc(tr("Compatibility report"))}</a></p>
    </article>
    ${id.verified_profile ? "" : `<article class="panel">${writeOverrideSection(ov)}</article>`}
    <article class="panel">
      <h3>${esc(tr("Register scan"))}</h3>
      <p class="muted small">${esc(id.verified_profile
        ? tr("Reads every register that the known maps list for this model, so a developer can check them against the inverter.")
        : tr("This model is not verified yet. A scan reads every register that the community maps list for it — read-only, nothing is changed — so a developer can check which map fits and work towards full support."))}
        ${esc(tr("It takes about ten seconds; live values keep updating. The result joins your next problem report (System → Help). Installer role."))}</p>
      <button type="button" class="cmd" data-action="scan-start">${esc(tr("Scan registers"))}</button>
      <p id="scan-status" class="small" aria-live="polite"></p>
    </article>
  </section>`;
}

// writeOverrideSection: the installer's grant of untested writes for this
// exact model and firmware (C-008). Shown only for an unverified device.
function writeOverrideSection(ov) {
  if (!ov) return `<h3>${esc(tr("Write access"))}</h3><p class="muted small">${esc(tr("Not available."))}</p>`;
  const head = `<h3>${esc(tr("Write access"))}</h3>`;
  if (ov.granted) {
    return `${head}<p class="note warn">${esc(tr("Untested writes are enabled for {model} fw {fw} (by {by}).", { model: ov.device.model, fw: ov.device.firmware.master, by: ov.grant?.by ?? "?" }))}</p>
      <button type="button" class="ghost" data-cmd="write-override" data-confirm="writeOverrideRevoke" hx-delete="${API}/write-override" hx-swap="none">${esc(tr("Disable untested writes"))}</button>`;
  }
  return `${head}<p class="small">${esc(tr("Writes are limited to settings verified on this model and firmware."))}</p>
    <p class="note warn">${esc(tr("An installer can enable untested writes for this exact inverter. They may misconfigure it."))}</p>
    <button type="button" class="cmd danger" data-cmd="write-override" data-confirm="writeOverride" hx-put="${API}/write-override" hx-encoding="json" hx-vals='{"acknowledge_risk":true}' hx-swap="none">${esc(tr("Enable untested writes…"))}</button>`;
}

// feature labels (device page)
const COMPAT_LABEL = {
  live_values: tr("Live values"), settings_read: tr("Settings read"), work_mode: tr("Work mode"),
  power_limits: tr("Grid power limits"), current_limits: tr("Grid current limits"),
  meter_compensation: tr("Meter compensation"), schedule: tr("Schedule"),
};

// ---------- cloud & maintenance ----------

