import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { randomBytes } from "node:crypto";
import { afterEach, describe, expect, it } from "vitest";

// web/scripts/budget.mjs counts what index.html loads and nothing else.
// vitest runs from web/.
const script = join(process.cwd(), "scripts", "budget.mjs");
const dirs: string[] = [];

function bundle(files: Record<string, Buffer | string>, html: string): string {
  const dir = mkdtempSync(join(tmpdir(), "budget-"));
  dirs.push(dir);
  mkdirSync(join(dir, "assets"));
  writeFileSync(join(dir, "index.html"), html);
  for (const [name, body] of Object.entries(files)) writeFileSync(join(dir, "assets", name), body);
  return dir;
}

const shell = `<!doctype html><html><head>
<script type="module" crossorigin src="/ui/assets/index-a.js"></script>
<link rel="modulepreload" crossorigin href="/ui/assets/vendor-b.js">
<link rel="stylesheet" crossorigin href="/ui/assets/index-c.css">
</head><body></body></html>`;

function run(dir: string) {
  return spawnSync(process.execPath, [script, dir], { encoding: "utf8" });
}

afterEach(() => {
  for (const d of dirs.splice(0)) rmSync(d, { recursive: true, force: true });
});

describe("budget.mjs", () => {
  it("passes when the entry is small even if a lazy chunk is over the budget", () => {
    const dir = bundle(
      {
        "index-a.js": "a".repeat(1000),
        "vendor-b.js": "b".repeat(1000),
        "index-c.css": "c{}",
        "scene-z.js": randomBytes(800 * 1024), // incompressible: 800 KiB gzipped, lazy
      },
      shell,
    );
    const r = run(dir);
    expect(r.status, r.stdout + r.stderr).toBe(0);
    expect(r.stdout).toContain("scene-z.js");
    expect(r.stdout).toContain("(lazy, not counted)");
  });

  it("fails when the entry chunk is over the budget", () => {
    const dir = bundle(
      { "index-a.js": randomBytes(800 * 1024), "vendor-b.js": "b", "index-c.css": "c{}", "scene-z.js": "z" },
      shell,
    );
    const r = run(dir);
    expect(r.status).toBe(1);
    expect(r.stderr).toContain("over its compressed");
  });

  it("fails when index.html names no asset", () => {
    const r = run(bundle({ "index-a.js": "a" }, "<html></html>"));
    expect(r.status).toBe(1);
  });
});
