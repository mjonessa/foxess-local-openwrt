// @ts-check
import { $, API, FRAME_TYPES, S, apiFetch, byId, confirmDlg, esc, fmtBytes, fmtTime, gate, problemOf, toast } from "./core.js";
import { dayLabel, download, fetchMessagesPage, loadState, pageHead } from "./dashboard.js";
import { hooks } from "./hooks.js";
import { tr } from "./i18n.js";
import { saveBlob } from "./settings.js";
import { FW_COMPONENT, activityNav, msgFirmware, msgStatus } from "./system.js";
import { FORWARD_NAME, forwardPanel } from "./shared.js";
import { FORWARD_TEXT } from "./shared.js";

export 
async function fetchMaintenance() {
  const resp = await apiFetch("/maintenance");
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return null; }
  if (!resp.ok) {
    const p = await problemOf(resp);
    return { error: p };
  }
  return await resp.json();
}

async function fetchSynAck() {
  const resp = await apiFetch("/synthetic-ack");
  if (resp.status === 401) { gate(tr("the token was rejected — sign in again")); return null; }
  if (!resp.ok) {
    const p = await problemOf(resp);
    return { error: p };
  }
  return await resp.json();
}

export async function renderCloud() {
  if (!(await loadState())) return null;
  const m = await fetchMaintenance();
  if (m === null) return null;
  const sa = await fetchSynAck();
  if (sa === null) return null;
  let maint;
  if (m.error) {
    maint = `<p class="error">${esc(m.error.code)}: ${esc(m.error.detail ?? m.error.title)}</p>`;
  } else if (m.active) {
    maint = `<div class="countdown"><span id="maint-remaining" class="hero num" data-expires="${esc(m.expires_at)}">${Math.floor(m.remaining_s / 60)}:${String(m.remaining_s % 60).padStart(2, "0")}</span><span class="muted">${esc(tr("remaining · until {time}", { time: fmtTime(m.expires_at) }))}</span></div>
      <p class="note warn">${esc(tr("The cloud has unrestricted access until then (including firmware). \"{mode}\" is restored at the deadline.", { mode: FORWARD_NAME()[m.overridden_from] ?? m.overridden_from ?? "" }))}</p>
      ${m.capturing ? `<p class="note">${esc(tr("Recording this window's traffic (see Captures below)."))}</p>` : ""}
      <button type="button" class="cmd danger" data-cmd="maint-close" data-confirm="maintClose" hx-delete="${API}/maintenance" hx-swap="none">${esc(tr("Close window now"))}</button>`;
  } else {
    maint = `<p class="small">${esc(tr("Temporarily give the cloud full access — for example to let the FoxESS app change a setting or install firmware. Installer role; it ends on its own and does not survive a restart."))}</p>
    <form data-cmd="maint-open" hx-post="${API}/maintenance" hx-encoding="json" hx-swap="none">
      <div class="chips" role="radiogroup" aria-label="${esc(tr("Duration"))}">
        ${["15m", "30m", "1h", "2h", "4h"].map((d) => `<label class="chipradio"><input type="radio" name="duration" value="${d}" ${d === "30m" ? "checked" : ""}><span>${d}</span></label>`).join("")}
      </div>
      <label class="row"><input type="checkbox" name="capture"> <span>${esc(tr("Record the traffic"))} <span class="muted small">${esc(tr("— a byte-exact copy of everything in the window, e.g. a firmware update, kept until you delete it"))}</span></span></label>
      <button data-cmd="maint-open" type="submit" class="cmd" data-confirm="maintOpen">${esc(tr("Open window"))}</button>
    </form>`;
  }
  let syn;
  if (sa.error) {
    syn = `<p class="error">${esc(sa.error.code)}: ${esc(sa.error.detail ?? sa.error.title)}</p>`;
  } else if (sa.active) {
    syn = `<div class="countdown"><span id="syn-remaining" class="hero num" data-expires="${esc(sa.expires_at)}">${Math.floor(sa.remaining_s / 60)}:${String(sa.remaining_s % 60).padStart(2, "0")}</span><span class="muted">${esc(tr("remaining · until {time}", { time: fmtTime(sa.expires_at) }))}</span></div>
      <p class="note warn">${esc(tr("The cloud believes its writes applied; the inverter is untouched. Synthetic successes end at the deadline."))}</p>
      ${sa.capturing ? `<p class="note">${esc(tr("Recording this window's traffic (see Captures below)."))}</p>` : ""}
      <button type="button" class="cmd danger" data-cmd="syn-close" data-confirm="synClose" hx-delete="${API}/synthetic-ack" hx-swap="none">${esc(tr("Close window now"))}</button>`;
  } else {
    syn = `<p class="small">${esc(tr("Recon: the cloud is told a write applied although the inverter is untouched, so the requests that follow a real write are emitted and captured. Capped at 15 minutes; every open and close is audited. Installer role."))}</p>
    <form data-cmd="syn-open" hx-post="${API}/synthetic-ack" hx-encoding="json" hx-swap="none">
      <div class="chips" role="radiogroup" aria-label="${esc(tr("Duration"))}">
        ${["5m", "10m", "15m"].map((d) => `<label class="chipradio"><input type="radio" name="duration" value="${d}" ${d === "10m" ? "checked" : ""}><span>${d}</span></label>`).join("")}
      </div>
      <label class="row"><input type="checkbox" name="capture"> <span>${esc(tr("Record the traffic"))} <span class="muted small">${esc(tr("— a byte-exact copy of everything in the window, kept until you delete it"))}</span></span></label>
      <button data-cmd="syn-open" type="submit" class="cmd" data-confirm="synOpen">${esc(tr("Open window"))}</button>
    </form>`;
  }
  const [caps, fws] = await Promise.all([fetchCaptures(), fetchFirmware()]);
  return `
  ${pageHead(tr("FoxESS cloud"), esc(tr("How much of the FoxESS cloud this inverter may talk to.")))}
  <section class="stack-flow">
    ${forwardPanel()}
    <article class="panel">
      <div class="card-head"><h3>${esc(tr("Maintenance window"))}</h3><span class="chip ${m.active ? "warn" : "muted"}">${esc(m.active ? tr("open") : tr("closed"))}</span></div>
      ${maint}
    </article>
    <article class="panel">
      <div class="card-head"><h3>${esc(tr("Synthetic-ack window"))}</h3><span class="chip ${sa.active ? "warn" : "muted"}">${esc(sa.active ? tr("open") : tr("closed"))}</span></div>
      ${syn}
    </article>
    ${fws === null ? "" : firmwarePanel(fws)}
    ${caps === null ? "" : capturesPanel(caps)}
  </section>`;
}

// fetchCaptures lists the window captures (installer; null otherwise).
async function fetchCaptures() {
  const resp = await apiFetch("/captures");
  if (!resp.ok) return null;
  return (await resp.json()).items ?? [];
}

const fmtSize = (n) => n < 1024 ? n + " B" : n < 1048576 ? (n / 1024).toFixed(1) + " KiB" : (n / 1048576).toFixed(1) + " MiB";

function capturesPanel(caps) {
  const rows = caps.map((c) => `<li class="item">
      <div class="item-main">
        <div class="item-title">${esc(fmtTime(c.started))}${c.stopped ? " – " + esc(fmtTime(c.stopped)) : ""}
          ${c.active ? `<span class="chip warn">${esc(tr("recording"))}</span>` : ""}${c.capped ? `<span class="chip warn">${esc(tr("size cap reached"))}</span>` : ""}</div>
        <div class="muted small num">${fmtSize(c.bytes)} · ${esc(c.connections === 1 ? tr("1 connection") : tr("{n} connections", { n: c.connections }))} · ${esc(c.version)}</div>
      </div>
      <button type="button" class="ghost small-btn" data-action="capture-download" data-id="${esc(c.id)}">${esc(tr("Download"))}</button>
      ${c.active ? "" : `<button type="button" class="ghost small-btn danger" data-action="capture-delete" data-id="${esc(c.id)}">${esc(tr("Delete"))}</button>`}
    </li>`).join("");
  return `<article class="panel">
      <h3>${esc(tr("Captures"))}</h3>
      <p class="small">${esc(tr("Maintenance windows opened with \"Record the traffic\". Each download is the raw traffic, both directions, in prox's capture layout. It is not de-identified: it contains your inverter's serial numbers, so keep it private."))}</p>
      ${caps.length ? `<ul class="list">${rows}</ul>` : `<p class="muted small">${esc(tr("None yet."))}</p>`}
    </article>`;
}

export async function captureDownload(id) {
  const resp = await apiFetch("/captures/" + encodeURIComponent(id));
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${p.detail ?? p.title}`, "error");
    return;
  }
  toast(tr("capture saved: {name}", { name: await saveBlob(resp, "foxess-capture.tar.gz") }));
}

export async function captureDelete(id) {
  if (!(await confirmDlg(tr("delete this capture?"), tr("The recorded traffic is removed from this machine. Download it first if you want to keep it."), tr("delete")))) return;
  const resp = await apiFetch("/captures/" + encodeURIComponent(id), { method: "DELETE" });
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${p.detail ?? p.title}`, "error");
    return;
  }
  toast(tr("capture deleted"));
  hooks.render();
}

// fetchFirmware lists the kept firmware files (expert; null otherwise).
async function fetchFirmware() {
  const resp = await apiFetch("/firmware");
  if (!resp.ok) return null;
  return (await resp.json()).items ?? [];
}

const FW_STATUS = () => ({ saved: tr("saved"), downloading: tr("downloading"), failed: tr("not saved") });

function firmwarePanel(fws) {
  const rows = fws.map((f) => `<li class="item">
      <div class="item-main">
        <div class="item-title">${esc(FW_COMPONENT[f.component] ?? f.component)} · ${esc(f.filename)}
          <span class="chip ${f.status === "saved" ? "ok" : f.status === "failed" ? "warn" : "muted"}">${esc(FW_STATUS()[f.status] ?? f.status)}</span></div>
        <div class="muted small num">${fmtSize(f.size)} · CRC ${esc(f.crc)} · ${esc(tr("requested {time}", { time: fmtTime(f.requested) }))}${f.tasks > 1 ? " · " + esc(tr("{n} requests", { n: f.tasks })) : ""}</div>
        ${f.error && f.status !== "saved" ? `<div class="small error fw-task">${esc(f.error)}</div>` : ""}
        ${f.sha256 ? `<div class="muted small mono fw-task" title="${esc(f.sha256)}">SHA-256 ${esc(f.sha256.slice(0, 16))}…</div>` : ""}
      </div>
      ${f.status === "saved" ? `<button type="button" class="ghost small-btn" data-action="firmware-download" data-id="${esc(f.id)}">${esc(tr("Download"))}</button>` : ""}
      ${f.status === "downloading" ? "" : `<button type="button" class="ghost small-btn danger" data-action="firmware-delete" data-id="${esc(f.id)}">${esc(tr("Delete"))}</button>`}
    </li>`).join("");
  return `<article class="panel">
      <h3>${esc(tr("Firmware files"))}</h3>
      <p class="small">${esc(tr("When the cloud asks the inverter to update its firmware, foxess-local downloads a copy of the file at once (the cloud's link expires after about 30 minutes) and keeps it here once its size and CRC match. Nothing is sent to the inverter."))}</p>
      ${fws.length ? `<ul class="list">${rows}</ul>` : `<p class="muted small">${esc(tr("None yet."))}</p>`}
    </article>`;
}

export async function firmwareDownload(id) {
  const resp = await apiFetch("/firmware/" + encodeURIComponent(id));
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${p.detail ?? p.title}`, "error");
    return;
  }
  toast(tr("firmware saved: {name}", { name: await saveBlob(resp, "firmware.bin") }));
}

export async function firmwareDelete(id) {
  if (!(await confirmDlg(tr("delete this firmware file?"), tr("The file is removed from this machine. Download it first if you want to keep it: the cloud's link has expired."), tr("delete")))) return;
  const resp = await apiFetch("/firmware/" + encodeURIComponent(id), { method: "DELETE" });
  if (!resp.ok) {
    const p = await problemOf(resp);
    toast(`${p.code ?? "error"}: ${p.detail ?? p.title}`, "error");
    return;
  }
  toast(tr("firmware file deleted"));
  hooks.render();
}

// live countdown for an open window (maintenance and synthetic-ack)
export function afterCloud() {
  for (const [id, key] of [["maint-remaining", "maintTimer"], ["syn-remaining", "synTimer"]]) {
    const el = byId(id);
    if (!el) continue;
    const end = new Date(el.dataset.expires).getTime();
    S[key] = setInterval(() => {
      const s = Math.max(0, Math.round((end - Date.now()) / 1000));
      el.textContent = Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
      if (s === 0) { clearInterval(S[key]); hooks.render(); }
    }, 1000);
  }
}

// ---------- frame messages ----------

export async function renderMessages() {
  const first = S.messages.items.length === 0;
  if (first && !(await fetchMessagesPage(null, true))) return null;
  if (S.messages.denied) {
    return `${pageHead(tr("Frame messages"))}
  ${activityNav("messages")}
  <p class="muted">${esc(tr("The raw message log needs the expert or installer role. Sign in with such a token to see it."))}</p>`;
  }
  const f = S.msgFilters;
  let lastDay = "";
  const items = S.messages.items.map((m) => {
    const day = dayLabel(m.ts);
    const head = day !== lastDay ? `<li class="day">${esc(day)}</li>` : "";
    lastDay = day;
    const up = m.dir === "inverter-to-cloud";
    return `${head}<li class="item">
      <span class="dir ${up ? "up" : "down"}" title="${esc(up ? tr("inverter → cloud") : tr("cloud → inverter"))}">${up ? "↑" : "↓"}</span>
      <div class="item-main">
        <div class="item-title"><span class="mono">${esc(m.frame)}</span> <span class="muted small num">${fmtBytes(m.length)}</span> ${msgStatus(m)}</div>
        <div class="item-meta muted small"><time datetime="${esc(m.ts)}">${fmtTime(m.ts)}</time>${msgFirmware(m) ? "" : m.summary ? " · " + esc(m.summary) : ""}</div>
        ${msgFirmware(m)}
        ${m.hex || m.device ? `<details class="hex"><summary>${esc(tr("raw bytes"))}</summary><pre>${m.device ? esc(tr("header: device {device}, fn {fn}", { device: m.device, fn: "0x" + (m.fn ?? 0).toString(16).padStart(2, "0") })) + "\n" : ""}${esc(m.hex || "")}</pre></details>` : ""}
      </div>
    </li>`;
  }).join("");
  return `
  ${pageHead(tr("Frame messages"), esc(tr("The raw message log between the inverter and the cloud channel (diagnostics).")))}
  ${activityNav("messages")}
  <form class="filterbar" id="messages-form">
    <div class="fields two">
      <label>${esc(tr("Direction"))}<select name="dir">
        <option value="">${esc(tr("All"))}</option>
        <option value="inverter-to-cloud" ${f.dir === "inverter-to-cloud" ? "selected" : ""}>${esc(tr("Inverter → cloud"))}</option>
        <option value="cloud-to-inverter" ${f.dir === "cloud-to-inverter" ? "selected" : ""}>${esc(tr("Cloud → inverter"))}</option>
      </select></label>
      <label>${esc(tr("Frame type"))}<select name="frame">
        <option value="">${esc(tr("All"))}</option>
        ${FRAME_TYPES.map((fr) => `<option ${f.frame === fr ? "selected" : ""}>${fr}</option>`).join("")}
      </select></label>
    </div>
    <button type="submit" class="ghost">${esc(tr("Filter"))}</button>
  </form>
  <ul class="list">${items || `<li class="empty muted">${esc(f.dir || f.frame ? tr("No frames for this filter.") : tr("No frames."))}</li>`}</ul>
  ${S.messages.exhausted ? "" : `<button type="button" class="ghost wide" data-action="messages-more">${esc(tr("Load older"))}</button>`}`;
}

