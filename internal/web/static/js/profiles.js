// @ts-check
// The Schedule page's profiles (D-041): named schedules, defined here and
// applied from here or by an automation. Saving one never writes to the
// inverter.
import { CODE_TEXT, S, apiFetch, byId, confirmDlg, editing, esc, fmtTime, problemOf, setBusy, toast, unsaved } from "./core.js";
import { writable } from "./dashboard.js";
import { hooks } from "./hooks.js";
import { tr } from "./i18n.js";
import { changes, draftGroups, withoutWindow } from "./profileform.js";
import { SCHED_TEXT, fmtLimitW } from "./schedule.js";

// the list as last known (null: not known). The page is drawn from it at
// once; refreshProfiles then brings it up to date.
/** @type {any[] | null} */
let profiles = null;
let listSeq = 0; // an answer older than the last change is dropped

const profileOf = (id) => profiles?.find((x) => x.id === id);

// keepProfile puts a stored profile in the list, so that the page is
// right before the list is read again.
function keepProfile(p) {
  listSeq++;
  if (profiles) profiles = profileOf(p.id) ? profiles.map((x) => (x.id === p.id ? p : x)) : [...profiles, p];
}

// refreshProfiles reads the list for the page already shown and redraws
// only the rows, so a name being typed stays.
export async function refreshProfiles() {
  if (S.profileEdit) return; // the editor shows no list
  const seq = ++listSeq;
  const before = JSON.stringify(profiles);
  try {
    const resp = await apiFetch("/schedule/profiles");
    const next = resp.ok ? (await resp.json()).items ?? [] : null;
    if (seq !== listSeq) return;
    profiles = next;
  } catch { /* not answering: what is known stays */ }
  const box = byId("profile-list");
  if (!box || seq !== listSeq) return;
  if (!profiles) {
    byId("profiles").remove();
    return;
  }
  if (JSON.stringify(profiles) === before) return;
  box.innerHTML = profileRows();
  if (unsaved()) lockApply();
}

// profileEditBar: the editor's own fields and save bar. A profile is only
// these: name, description and the windows below. The inverter's scheduler
// switch and work mode are not here: they are not the profile's.
export function profileEditBar(ed, ok) {
  return `<article class="panel" id="profile-edit">
      <div class="fields">
        <label>${esc(tr("Profile name"))}<input id="profile-edit-name" type="text" maxlength="40" value="${esc(ed.name)}"></label>
        <label>${esc(tr("Description"))}<textarea id="profile-edit-description" rows="3" maxlength="500">${esc(ed.description ?? "")}</textarea><span class="muted small">${esc(tr("Notes on this profile. Shown in the list, and never written to the inverter."))}</span></label>
      </div>
    </article>
    <div class="savebar">
      <span id="sched-dirty" class="muted small warn">${esc(tr("Unsaved changes"))}</span>
      <button type="button" class="ghost" data-action="sched-reset">${esc(tr("Cancel"))}</button>
      <button type="button" class="ghost" data-action="profile-update">${esc(tr("Save profile"))}</button>
      <button type="button" class="cmd" data-action="profile-save-apply" ${ok ? "" : "disabled"}>${esc(tr("Save and apply"))}</button>
    </div>`;
}

function profileRows() {
  if (!profiles) return `<p class="muted small">${esc(tr("Loading…"))}</p>`;
  if (!profiles.length) return `<p class="muted small">${esc(tr("No profiles yet."))}</p>`;
  const now = S.state.schedule_profile?.id;
  const dis = writable("schedule") ? "" : " disabled";
  return `<ul class="list">${profiles.map((p) => `<li class="item">
      <div class="item-main">
        <div class="item-title">${esc(p.name)}${p.id === now ? ` <span class="chip ok">${esc(tr("running"))}</span>` : ""}</div>
        ${p.description ? `<div class="muted small profile-desc">${esc(p.description)}</div>` : ""}
        <div class="muted small">${esc(tr("id for automations: {id}", { id: p.id }))}</div>
      </div>
      <button type="button" class="ghost small-btn" data-action="profile-apply" data-id="${esc(p.id)}"${dis}>${esc(tr("Apply"))}</button>
      <button type="button" class="ghost small-btn" data-action="profile-edit" data-id="${esc(p.id)}">${esc(tr("Edit"))}</button>
      <button type="button" class="ghost small-btn danger" data-action="profile-delete" data-id="${esc(p.id)}">${esc(tr("Delete"))}</button>
    </li>`).join("")}</ul>`;
}

export function profilesPanel() {
  return `<article class="panel" id="profiles">
      <h3>${esc(tr("Profiles"))}</h3>
      <p class="muted small">${esc(tr("Save the schedule under a name, and switch to it later from here or from an automation."))}</p>
      <div id="profile-list">${profileRows()}</div>
      <div class="fields">
        <label>${esc(tr("Profile name"))}<input id="profile-name" type="text" maxlength="40"></label>
        <label>${esc(tr("Description"))}<textarea id="profile-description" rows="3" maxlength="500"></textarea></label>
      </div>
      <button type="button" class="ghost" data-action="profile-save">${esc(tr("Save as profile"))}</button>
    </article>`;
}

// profileAction: the panel's buttons.
export function profileAction(action, id) {
  switch (action) {
    case "profile-save": return store("POST", "/schedule/profiles", byId("profile-name")?.value ?? "", byId("profile-description")?.value ?? "");
    case "profile-update": return store("PUT", "/schedule/profiles/" + encodeURIComponent(S.profileEdit.id), byId("profile-edit-name").value, byId("profile-edit-description").value);
    case "profile-save-apply": return storeAndApply();
    case "profile-edit": return edit(id);
    case "profile-apply": return apply(id);
    case "profile-delete": return remove(id);
  }
}

async function failed(resp) {
  const p = await problemOf(resp);
  toast(`${p.code ?? "error"}: ${CODE_TEXT[p.code] ? CODE_TEXT[p.code](p) : p.detail ?? p.title}`, resp.status === 409 || resp.status === 503 ? "warn" : "error");
}

// store saves the form's windows as a profile. Defining one never writes
// to the inverter. The live Schedule form marks the override's group; that
// window is not the owner's, so it is left out (a no-op when the form was
// filled from the profile being edited: no group is marked there).
async function store(method, path, name, description) {
  const f = byId("schedule-form");
  let { groups } = hooks.scheduleBody(f, true);
  for (const el of f.querySelectorAll("[data-override]")) groups = withoutWindow(groups, Number(el.dataset.group), el.dataset.override);
  const resp = await apiFetch(path, { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify({ name, description, groups }) });
  if (!resp.ok) return failed(resp);
  const p = await resp.json();
  keepProfile(p);
  toast(tr("profile saved: {name}", { name: p.name }));
  S.audit.stale = true;
  // a new profile is left in the form it came from, for another one;
  // an edit is over, back to the Schedule page
  if (method === "PUT") S.profileEdit = null;
  hooks.render();
}

async function edit(id) {
  if (editing() && !(await confirmDlg(tr("discard your changes?"), tr("The schedule form has changes that were not saved."), tr("discard")))) return;
  const p = profileOf(id);
  if (!p) return;
  S.profileEdit = { id, name: p.name, description: p.description ?? "", groups: draftGroups(p.groups, S.state.schedule?.groups) };
  hooks.render();
  window.scrollTo(0, 0);
}

async function remove(id) {
  const name = profileOf(id)?.name ?? id;
  if (!(await confirmDlg(tr("delete this profile?"), tr("\"{name}\" is removed. The inverter keeps its schedule. An automation that applies this profile will fail.", { name }), tr("delete")))) return;
  const resp = await apiFetch("/schedule/profiles/" + encodeURIComponent(id), { method: "DELETE" });
  if (!resp.ok) return failed(resp);
  listSeq++;
  if (profiles) profiles = profiles.filter((x) => x.id !== id);
  if (S.profileEdit?.id === id) S.profileEdit = null;
  S.audit.stale = true;
  toast(tr("profile deleted"));
  hooks.render();
}

// lockApply: no profile is applied over edits that were not saved.
export function lockApply() {
  for (const b of document.querySelectorAll('[data-action="profile-apply"]')) {
    /** @type {any} */ (b).disabled = true;
    /** @type {any} */ (b).title = tr("Save or reset your changes first.");
  }
}

const LABEL = {
  work_mode: tr("Mode"), max_soc_pct: tr("Max SoC from grid"), min_soc_on_grid_pct: tr("Min SoC on grid"), fd_soc_pct: tr("Target SoC"),
  fd_pwr_w: tr("Power"), import_limit_w: tr("Import limit"), export_limit_w: tr("Export limit"), after_cutoff: tr("After cutoff"), pv: tr("Solar"),
};

function shown(k, v) {
  if (v == null) return "?";
  if (k === "work_mode" || k === "after_cutoff") return v === "standby" ? tr("Standby") : SCHED_TEXT[v] ?? v;
  if (k === "pv") return v ? tr("on") : tr("off");
  if (k === "import_limit_w" || k === "export_limit_w") return fmtLimitW(v);
  return k === "fd_pwr_w" ? v + " W" : v + " %";
}

const windowText = (g) => (g ? `${SCHED_TEXT[g.work_mode] ?? g.work_mode} ${g.start}–${g.end}` : tr("off"));

// changeLines: what applying the profile would change, a line per group.
function changeLines(groups) {
  const sch = S.state.schedule;
  const lines = sch?.enabled ? [] : [`${tr("Scheduler")}: ${tr("off")} → ${tr("on")}`];
  for (const c of changes(sch?.groups, groups)) {
    const what = c.fields
      ? [...(c.window ? [`${c.window[0].start}–${c.window[0].end} → ${c.window[1].start}–${c.window[1].end}`] : []),
        ...c.fields.map(([k, from, to]) => `${LABEL[k]} ${shown(k, from)} → ${shown(k, to)}`)].join(", ")
      : `${windowText(c.from)} → ${windowText(c.to)}`;
    lines.push(`${tr("Group {n}", { n: c.index })}: ${what}`);
  }
  return lines;
}

// storeAndApply: the editor's save-and-apply. The preview comes first, so
// cancelling it stores nothing. The save and the apply then go together;
// if the apply is refused, the profile is stored and the list still
// offers Apply.
async function storeAndApply() {
  const id = S.profileEdit.id;
  const name = byId("profile-edit-name").value;
  const f = byId("schedule-form");
  const groups = hooks.scheduleBody(f, true).groups;
  const lines = changeLines(groups);
  const body = lines.length ? [tr("The whole schedule is replaced:"), ...lines].join("\n") : tr("The inverter already holds this schedule.");
  if (!(await confirmDlg(tr("save and apply \"{name}\"?", { name }), body, tr("Save and apply")))) return;
  const resp = await apiFetch("/schedule/profiles/" + encodeURIComponent(id), {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, description: byId("profile-edit-description").value, groups }),
  });
  if (!resp.ok) return failed(resp);
  const saved = await resp.json();
  S.audit.stale = true;
  S.profileEdit = null;
  keepProfile(saved);
  await applySend(saved.id, saved);
}

async function apply(id) {
  const p = profileOf(id);
  if (!p) return;
  const lines = changeLines(p.groups);
  const body = lines.length ? [tr("The whole schedule is replaced:"), ...lines].join("\n") : tr("The inverter already holds this schedule.");
  if (!(await confirmDlg(tr("apply \"{name}\"?", { name: p.name }), body, tr("Apply")))) return;
  await applySend(id, p);
}

// applySend: the write itself, after the preview has been confirmed.
async function applySend(id, p) {
  // a render would drop the page's busy state: held back until the answer
  S.cmdBusy++;
  setBusy(true);
  try {
    const resp = await apiFetch("/schedule/profiles/" + encodeURIComponent(id) + "/apply", { method: "POST" });
    S.audit.stale = true;
    if (!resp.ok) return await failed(resp);
    const state = await apiFetch("/state");
    if (state.ok) S.state = await state.json();
    toast(tr("profile applied: {name}", { name: p.name }));
  } finally {
    S.cmdBusy = Math.max(0, S.cmdBusy - 1);
    setBusy(S.cmdBusy > 0);
    hooks.render();
  }
}

// overrideActive is the override_active answer's text.
CODE_TEXT.override_active = (p) => tr("a schedule override is running until {time} — try again when it has ended", { time: fmtTime(p.until) });
CODE_TEXT.schedule_unknown = () => tr("the inverter's schedule has not been read yet — try again in a minute");
