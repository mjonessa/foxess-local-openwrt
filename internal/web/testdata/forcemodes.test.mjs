// FORCE_MODES (static/js/constants.js) must be the modes whose
// schedule rows render the after-cutoff / from-PV controls. The Go test
// TestPointerFieldModesMatchUI imports this via node and checks the
// set against PUT /schedule's validation.
import { test } from "node:test";
import assert from "node:assert/strict";
import { FORCE_MODES } from "../static/js/constants.js";

test("FORCE_MODES is the force-charge family", () => {
  assert.deepEqual([...FORCE_MODES].sort(), ["force-charge", "force-discharge", "vpp-discharge"]);
});
