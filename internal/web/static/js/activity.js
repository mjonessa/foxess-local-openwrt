// @ts-check
import { $, S, esc, fmtRole, fmtTime } from "./core.js";
import { dayLabel, fetchAuditPage, pageHead } from "./dashboard.js";
import { tr } from "./i18n.js";
import { SCHED_TEXT } from "./schedule.js";
import { activityNav } from "./system.js";
import { FORWARD_NAME } from "./shared.js";
import { fmtAgo } from "./shared.js";

// ---------- activity (audit) ----------

const ACTION_CHIPS = [["", tr("All")], ["allow", tr("Allowed")], ["drop", tr("Blocked")], ["hold", tr("Held")]];
const ACTION_NAME = { allow: tr("allowed"), drop: tr("blocked"), hold: tr("held") };

function actionKind(a) {
  return a === "drop" ? "err" : a === "allow" ? "ok" : "warn";
}

// What a cloud message attempted, per operation target: [read, write,
// write with a decoded {value}] (the server's AuditOperation codes).
const OP_TEXT = {
  clock: [tr("Read the inverter's clock"), tr("Set the inverter's clock"), tr("Set the inverter's clock to {value}")],
  work_mode: [tr("Read the work mode"), tr("Change the work mode"), tr("Change the work mode to {value}")],
  battery_currents: [tr("Read the battery charge and discharge currents"), tr("Change the battery charge and discharge currents")],
  eps_mode: [tr("Read the EPS mode"), tr("Change the EPS mode")],
  power_limit: [tr("Read the inverter power limit"), tr("Change the inverter power limit")],
  import_limit: [tr("Read the grid import limit"), tr("Change the grid import limit"), tr("Change the grid import limit to {value}")],
  export_limit: [tr("Read the grid export limit"), tr("Change the grid export limit"), tr("Change the grid export limit to {value}")],
  meter_compensation: [tr("Read the meter compensation"), tr("Change the meter compensation"), tr("Change the meter compensation to {value}")],
  port_limits: [tr("Read the grid-port load and generation limits"), tr("Change the grid-port load and generation limits")],
  settings: [tr("Read a block of inverter settings"), tr("Change a block of inverter settings")],
  schedule_enable: [tr("Read whether the mode schedule is on"), tr("Switch the mode schedule on or off")],
  schedule: [tr("Read the mode schedule"), tr("Change the mode schedule")],
  schedule_groups: [tr("Read the schedule groups' power limits"), tr("Change the schedule groups' power limits")],
  model: [tr("Read the inverter model"), tr("Write to the inverter model registers")],
  live_values: [tr("Read the live power values"), tr("Write to the live-value registers")],
  device_status: [tr("Read the inverter's status block"), tr("Write to the inverter's status block")],
  registers: [tr("Read registers {value}"), tr("Write registers {value}")],
};
const OP_OTHER = {
  handshake: tr("Reply to the inverter's connection handshake"),
  status_query: tr("Periodic status query"),
  firmware_task: tr("Firmware update task: {value}"),
  firmware_push: tr("Firmware push: {value}"),
};

// opValue words a decoded value the server sends as a code.
function opValue(target, v) {
  if (target === "work_mode") return SCHED_TEXT[v] ?? v;
  return v;
}

// describeOp is the sentence for a cloud entry's operation; null when
// the entry has none (operator commands keep their summary).
function describeOp(op) {
  if (!op) return null;
  if (op.kind === "other") {
    const t = OP_OTHER[op.target];
    return t ? t.replace("{value}", op.value ?? "?") : tr("Unrecognised message");
  }
  if (op.target === "schedule_enable" && op.kind === "write" && op.value) {
    return op.value === "on" ? tr("Switch the mode schedule on") : tr("Switch the mode schedule off");
  }
  const t = OP_TEXT[op.target];
  if (!t) return null;
  const write = op.kind === "write";
  const s = write ? (op.value != null && t[2] ? t[2] : t[1]) : t[0];
  return s.replace("{value}", opValue(op.target, op.value ?? "?"));
}

// whyText says which rule allowed, blocked or held a cloud message.
function whyText(policy, action) {
  const mode = FORWARD_NAME();
  switch (policy) {
    case "telemetry_only":
      return action === "drop"
        ? tr("Blocked: cloud forwarding is “{mode}”, which lets the cloud read the inverter but never change it.", { mode: mode.telemetry_only })
        : tr("Allowed: cloud forwarding is “{mode}”, and a read cannot change the inverter.", { mode: mode.telemetry_only });
    case "full": return tr("Allowed: cloud forwarding is “{mode}”.", { mode: mode.full });
    case "full_hold": return tr("Held: this kind of message needs a maintenance window, even with cloud forwarding “{mode}”.", { mode: mode.full });
    case "window": return tr("Allowed: a maintenance window is open.");
    case "off": return tr("Blocked: cloud forwarding is “{mode}”.", { mode: mode.off });
    case "unknown": return tr("Blocked: the cloud-forwarding mode is not recognised.");
  }
  return null;
}

export async function renderAudit() {
  // A command since the last visit wrote audit rows; the page has no
  // other way to learn of them, so fetch instead of showing the stale
  // list. A failed fetch keeps the flag: the next render tries again.
  const first = S.audit.items.length === 0 || S.audit.stale;
  if (first && !(await fetchAuditPage(null, true))) return null;
  S.audit.stale = false;
  const f = S.auditFilters;
  let lastDay = "";
  const items = S.audit.items.map((a) => {
    const day = dayLabel(a.ts);
    const head = day !== lastDay ? `<li class="day">${esc(day)}</li>` : "";
    lastDay = day;
    const conf = a.confirmed && a.confirmed !== "not-applicable"
      ? `<span class="chip ${a.confirmed === "yes" ? "ok" : a.confirmed === "no" ? "err" : "warn"}">${esc(a.confirmed === "yes" ? tr("confirmed") : a.confirmed === "no" ? tr("not applied") : a.confirmed === "partial" ? tr("partly applied") : tr("unconfirmed"))}</span>` : "";
    // a cloud entry reads as a sentence and the rule that decided it; the
    // technical summary stays below for whoever needs the registers
    const said = describeOp(a.operation);
    const why = said ? whyText(a.policy, a.action) : null;
    return `${head}<li class="item">
      <span class="item-mark ${actionKind(a.action)}" aria-hidden="true"></span>
      <div class="item-main">
        <div class="item-title">${esc(said ?? a.summary)}</div>
        ${why ? `<div class="item-why small">${esc(why)}</div>` : ""}
        ${said ? `<div class="item-tech mono muted small">${esc(a.summary)}</div>` : ""}
        <div class="item-meta muted small"><time datetime="${esc(a.ts)}" title="${esc(fmtTime(a.ts))}">${fmtAgo(a.ts)}</time> · ${esc(a.source === "clock-sync" ? tr("Clock keeping") : a.source)}${a.source_role ? " (" + esc(fmtRole(a.source_role)) + ")" : ""} · <span class="chip ${actionKind(a.action)}">${esc(ACTION_NAME[a.action] ?? a.action)}</span> ${conf}</div>
      </div>
    </li>`;
  }).join("");
  return `
  ${pageHead(tr("Activity"), esc(tr("Every command sent to the inverter and every cloud message allowed or blocked, newest first.")))}
  ${activityNav("activity")}
  <form id="audit-form" class="filterbar" role="search">
    <div class="chips" role="group" aria-label="${esc(tr("Filter by action"))}">
      ${ACTION_CHIPS.map(([v, l]) => `<button type="submit" name="action" value="${v}" class="chipbtn" aria-pressed="${f.action === v}">${esc(l)}</button>`).join("")}
    </div>
    <label class="search"><span class="sr-only">${esc(tr("Source"))}</span><input type="text" name="source" value="${esc(f.source)}" placeholder="${esc(tr("Filter by source (token name or cloud)"))}"></label>
  </form>
  ${S.audit.cloudHidden ? `<p class="note muted small">${esc(tr("The cloud's individual messages, allowed or blocked, are shown to the expert and installer roles only. Sign in with such a token to see them."))}</p>` : ""}
  <ul class="list">${items || `<li class="empty muted">${esc(f.source || f.action ? tr("No activity for this filter.") : tr("No activity."))}</li>`}</ul>
  ${S.audit.exhausted ? "" : `<button type="button" class="ghost wide" data-action="audit-more">${esc(tr("Load older"))}</button>`}`;
}

// ---------- system (hub) ----------

