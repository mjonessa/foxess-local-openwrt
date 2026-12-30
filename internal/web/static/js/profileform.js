// @ts-check
// Pure helpers of the schedule profiles (D-041), shared with the node
// tests: no DOM, no state.

// draftGroups: a profile's groups as the Schedule form shows them. A group
// that is off carries no limits of its own: a window added on it starts
// from those the inverter holds there.
export function draftGroups(groups, held) {
  return groups.map((g) => {
    const h = held?.find((x) => x.index === g.index);
    const base = g.enabled ? {} : { import_limit_w: h?.import_limit_w, export_limit_w: h?.export_limit_w, pv: h?.pv };
    return { ...base, ...g, default: g.enabled && g.start === "00:00" && g.end === "23:59" };
  });
}

// windowKey names a window, to see whether the form still has it.
export const windowKey = (g) => `${g.start}|${g.end}|${g.work_mode}`;

// withoutWindow: the groups with one off, unless it was edited since.
export function withoutWindow(groups, index, key) {
  return groups.map((g) => (g.index === index && windowKey(g) === key ? { ...g, enabled: false } : g));
}

const FIELDS = ["work_mode", "max_soc_pct", "min_soc_on_grid_pct", "fd_soc_pct", "fd_pwr_w", "import_limit_w", "export_limit_w", "after_cutoff", "pv"];

// changes: what writing the groups over the held ones changes, by group:
// {index, from, to} for one switched on or off (the window that is on),
// or {index, window, fields: [[name, from, to]]}. A setting the profile
// leaves out stays as it is.
export function changes(held, groups) {
  const out = [];
  for (const g of groups) {
    const h = held?.find((x) => x.index === g.index) ?? { enabled: false };
    if (!g.enabled && !h.enabled) continue;
    if (g.enabled !== h.enabled) {
      out.push({ index: g.index, from: h.enabled ? h : null, to: g.enabled ? g : null });
      continue;
    }
    const moved = g.start !== h.start || g.end !== h.end;
    const fields = FIELDS.filter((k) => g[k] != null && g[k] !== h[k]).map((k) => [k, h[k], g[k]]);
    if (moved || fields.length) out.push({ index: g.index, window: moved ? [h, g] : null, fields });
  }
  return out;
}
