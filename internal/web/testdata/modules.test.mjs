// Smoke test: every JS module resolves its imports, and every named
// import exists in its source module. Runs on node built-ins only
// (no DOM: the modules touch the DOM at evaluation time, so this
// checks the graph statically rather than importing them).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const dir = join(dirname(fileURLToPath(import.meta.url)), "..", "static", "js");
const files = readdirSync(dir).filter((f) => f.endsWith(".js")).sort();
assert.ok(files.length > 10, `expected many modules, found ${files.length}`);

function exportedNames(src) {
  const names = new Set();
  for (const m of src.matchAll(/^export\s+(?:const|let|var|function|async\s+function)\s+([A-Za-z_$][\w$]*)/gm)) names.add(m[1]);
  for (const m of src.matchAll(/^export\s*\{([^}]*)\}/gm))
    for (const p of m[1].split(",")) if (p.trim()) names.add(p.trim().split(" as ").pop().trim());
  return names;
}

test("every import resolves and names an export", () => {
  const srcs = new Map(files.map((f) => [f, readFileSync(join(dir, f), "utf8")]));
  const exports = new Map([...srcs].map(([f, s]) => [f, exportedNames(s)]));
  let imports = 0;
  for (const [f, src] of srcs) {
    for (const m of src.matchAll(/^import\s*\{([^}]*)\}\s*from\s*"\.\/([^"]+\.js)";/gm)) {
      imports++;
      assert.ok(srcs.has(m[2]), `${f}: import "./${m[2]}" does not exist`);
      for (const p of m[1].split(",")) {
        const name = p.trim().split(" as ").pop().trim();
        if (name) assert.ok(exports.get(m[2]).has(name), `${f}: ${m[2]} has no export ${name}`);
      }
    }
  }
  assert.ok(imports > 30, `only ${imports} imports: the graph is not what this test expects`);
});

test("app.js is a small entry point", () => {
  const app = srcs_app();
  assert.ok(app.split("\n").length < 350, `app.js has ${app.split("\n").length} lines, want a small entry point`);
  function srcs_app() { return readFileSync(join(dir, "app.js"), "utf8"); }
});
