// Tests for static/js/profileform.js, the schedule profiles' pure helpers
// (D-041). Run by TestProfileForm (node --test).
import { test } from "node:test";
import assert from "node:assert/strict";
import { changes, draftGroups, windowKey, withoutWindow } from "../static/js/profileform.js";

const g = (index, over = {}) => ({
  index, enabled: true, start: "11:00", end: "13:59", work_mode: "force-charge", max_soc_pct: 100, min_soc_on_grid_pct: 10,
  fd_soc_pct: 80, fd_pwr_w: 9000, import_limit_w: 100000, export_limit_w: 100000, after_cutoff: "standby", pv: true, ...over,
});
const off = (index, over = {}) => ({
  index, enabled: false, start: "00:00", end: "00:00", work_mode: "self-use", max_soc_pct: 100, min_soc_on_grid_pct: 10, fd_soc_pct: 10, fd_pwr_w: 0, ...over,
});

test("a window added to an off group starts from the inverter's limits there", () => {
  const [a, b] = draftGroups([off(1), g(2, { export_limit_w: 0 })], [g(1, { export_limit_w: 5000, pv: false }), g(2)]);
  assert.equal(a.export_limit_w, 5000);
  assert.equal(a.pv, false);
  assert.equal(b.export_limit_w, 0);
});

test("the all-day window is the default group", () => {
  const [a, b] = draftGroups([g(1, { start: "00:00", end: "23:59" }), g(2)], []);
  assert.deepEqual([a.default, b.default], [true, false]);
});

test("the override's window is left out, unless it was edited", () => {
  const key = windowKey(g(1));
  assert.equal(withoutWindow([g(1), g(2)], 1, key)[0].enabled, false);
  assert.equal(withoutWindow([g(1), g(2)], 1, key)[1].enabled, true);
  assert.equal(withoutWindow([g(1, { end: "14:30" })], 1, key)[0].enabled, true);
});

test("changes names what differs, and nothing for off groups", () => {
  assert.deepEqual(changes([g(1), off(2, { fd_soc_pct: 55 })], [g(1), off(2)]), []);
  assert.deepEqual(changes([g(1)], [g(1, { fd_soc_pct: 90, pv: false })]), [{ index: 1, window: null, fields: [["fd_soc_pct", 80, 90], ["pv", true, false]] }]);
  assert.deepEqual(changes([g(1)], [off(1)]).map((c) => [c.from?.index, c.to]), [[1, null]]);
  assert.deepEqual(changes([off(1)], [g(1)]).map((c) => [c.from, c.to?.index]), [[null, 1]]);
  assert.equal(changes([g(1)], [g(1, { end: "14:30" })])[0].window[1].end, "14:30");
});

test("a setting the profile leaves out is no change", () => {
  assert.deepEqual(changes([g(6)], [g(6, { import_limit_w: undefined, export_limit_w: undefined, pv: undefined })]), []);
});
