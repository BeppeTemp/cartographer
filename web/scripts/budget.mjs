// Checks the compressed size of what the first load fetches against the Atlas
// budget (docs/testing.md §Atlas UI budgets): the entry chunk and its CSS,
// <= 700 KiB gzipped.
//
// "Initial" is what index.html names: its module script, its stylesheets and
// its modulepreload links (the chunks the entry imports statically). A lazy
// chunk (the 3D scene, the age decryption, the video encoder) is listed for
// information and never counted: it is fetched when the view that needs it
// opens. Gzip level 9 approximates what a browser receives: the binary serves
// the precompressed siblings of internal/webui (#2620), so this is the size
// that crosses the wire, and a ceiling on the work.
//
// Usage: node budget.mjs [<bundle dir>] (default internal/webui/dist).
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { gzipSync } from "node:zlib";

const BUDGET = 700 * 1024;
const root = process.argv[2] ?? new URL("../../internal/webui/dist/", import.meta.url).pathname;
const html = readFileSync(join(root, "index.html"), "utf8");

// Every asset the shell references, whatever its attribute order.
const initial = new Set();
for (const tag of html.match(/<(?:script|link)\b[^>]*>/g) ?? []) {
  const isLink = tag.startsWith("<link");
  if (isLink && !/\brel=["'](?:stylesheet|modulepreload)["']/.test(tag)) continue;
  const ref = new RegExp(`\\b${isLink ? "href" : "src"}=["']([^"']+)["']`).exec(tag)?.[1];
  const name = ref && /(?:^|\/)assets\/([^/?#]+\.(?:js|css))(?:[?#].*)?$/.exec(ref)?.[1];
  if (name) initial.add(name);
}
if (initial.size === 0) {
  console.error("budget: index.html names no JS or CSS asset: nothing to measure");
  process.exit(1);
}

let total = 0;
for (const name of readdirSync(join(root, "assets")).sort()) {
  if (!/\.(js|css)$/.test(name)) continue;
  const size = gzipSync(readFileSync(join(root, "assets", name)), { level: 9 }).length;
  const counted = initial.has(name);
  if (counted) total += size;
  console.log(`budget: ${name} ${(size / 1024).toFixed(1)} KiB gzipped${counted ? "" : " (lazy, not counted)"}`);
}
console.log(`budget: initial ${(total / 1024).toFixed(1)} KiB of ${BUDGET / 1024} KiB`);
if (total > BUDGET) {
  console.error("budget: the Atlas first load is over its compressed JS+CSS budget");
  process.exit(1);
}
