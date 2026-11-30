// Exports every Atlas API answer the static demo needs (D745) from a running
// `cartographer serve`, one JSON file per request, into <out>/api/.
//
// Usage: node demo/export.mjs <server-url> <kb> <out-dir>
//
// The static build of the Atlas (VITE_ATLAS_STATIC=1) reads these files in
// place of /api/ui/v1. Every request the UI can make is enumerable for one KB
// except search, which takes free text: for it the export writes
// search-index.json and the browser searches that.

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [server, kb, out] = process.argv.slice(2);
if (!server || !kb || !out) {
  console.error("usage: node demo/export.mjs <server-url> <kb> <out-dir>");
  process.exit(2);
}

// Must stay identical to staticKey in web/src/api/static.ts (pinned there by
// static.test.ts).
const staticKey = (path) => encodeURIComponent(path).replace(/~/g, "%7E").replace(/%/g, "~");

const dir = join(out, "api");
mkdirSync(dir, { recursive: true });
let written = 0;

function save(name, body) {
  writeFileSync(join(dir, `${name}.json`), JSON.stringify(body));
  written++;
}

async function getJSON(url) {
  const res = await fetch(url, { headers: { Accept: "application/json" } });
  if (!res.ok) throw new Error(`${url}: status ${res.status}: ${await res.text()}`);
  return res.json();
}

/** Fetches an API path exactly as the UI spells it and saves it under its key. */
async function api(path) {
  const body = await getJSON(`${server}/api/ui/v1${path}`);
  save(staticKey(path), body);
  return body;
}

// Search snippets are plain text: a wiki-link reads as its label, or as the
// last segment of its id in words; a markdown link as its text.
const plain = (body) =>
  body
    .replace(/\[\[([^\]|]+)\|([^\]]+)\]\]/g, "$2")
    .replace(/\[\[([^\]]+)\]\]/g, (_, id) => id.split(/[/#]/).filter(Boolean).pop().replace(/-/g, " "))
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1");

const k = `/kbs/${encodeURIComponent(kb)}`;
const q = encodeURIComponent;

save("health", await getJSON(`${server}/health`));
await api("/kbs");
await api("/kb-map");
await api("/settings");
// Plugin views and apps (D1938): the demo has no plugin, and no app link is exported.
await api("/extensions");
// Report candidates (D1925, web/src/api/client.ts fetchFeedbackCandidates): none in the demo; the draft route is never reached.
await api("/feedback/candidates");
const overview = await api(`${k}/overview`);

// The whole graph, and the graph scoped to each Map the rail offers, as web/src/api/client.ts
// fetchGraph asks for them (GRAPH_ALL_NODES). /branding is not exported: the demo has none, and
// the Atlas reads the 404 as "no branding".
const graph = await api(`${k}/graph?limit=7500`);
for (const c of overview.collections) await api(`${k}/graph?limit=7500&scope=${q(c.name)}`);
// The cross-KB edges of the pages, fetched beside the graph and never inside it (D745): the demo is one KB, so the list is empty.
await api(`${k}/graph/external`);

// Every concept the graph draws, plus the search index built from them.
const index = [];
for (const node of graph.nodes) {
  const concept = await api(`${k}/concept?id=${q(node.id)}`);
  index.push({ id: concept.id, title: concept.title, body: plain(concept.body) });
}
save("search-index", index);

// The Atlas's first lint page (web/src/api/client.ts fetchLint, LINT_PAGE): the demo KB fits in it.
await api(`${k}/lint?limit=5000`);
// Activity's windows (web/src/components/Activity.tsx, SINCE).
for (const since of ["1d", "7d", "30d", "90d", "365d", "36500d"]) {
  await api(`${k}/changes?since=${q(since)}&limit=500`);
}
// The KB map's per-card summary (web/src/api/client.ts fetchKBPulse).
await api(`${k}/lint?limit=1`);
await api(`${k}/changes?since=7d&limit=1`);
// Work (web/src/api/client.ts fetchWork): the static keys include the query string.
await api(`${k}/work?limit=200&fields=contradiction_kind`);
for (const p of ["maintenance/summary", "maintenance/review", "checks", "revision", "births", "status", "components", "surveyor-history", "feeds", "secrets", "placeholders", "maps", "journal", "sources?status=pending&limit=500", "sources?status=*&limit=500", "services", "retired"]) {
  await api(`${k}/${p}`);
}
// Dashboards (D745): the list, then one call per dashboard of the KB.
const dashboards = await api(`${k}/dashboards`);
for (const d of dashboards.dashboards) await api(`${k}/dashboards/${q(d.name)}`);
// The diff route (GET /diff?id=&from=&to=) is live-only: its key is a time span, so no finite set of requests covers it. The static demo answers 404 and the Activity row opens the concept page instead (web/src/components/Activity.tsx, onUnavailable).
// Per-concept history (assets are only for expanded concepts, so they stay live-only).
for (const node of graph.nodes) await api(`${k}/history?id=${q(node.id)}`);

const artifacts = await api(`${k}/artifacts`);
for (const a of artifacts.artifacts) {
  await api(`${k}/artifact?kind=${q(a.kind)}&name=${q(a.name)}`);
}

console.log(`export: ${written} files, ${graph.nodes.length} concepts -> ${dir}`);
