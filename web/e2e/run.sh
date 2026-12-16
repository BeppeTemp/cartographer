#!/usr/bin/env bash
# Browser-level verification of the embedded Atlas UI (D228).
#
# The suite runs against bin/cartographer serving the bundle embedded in it —
# never against Vite's dev server. The dev server serves different bytes under
# different headers (no CSP, no SPA fallback, no auth chain, modules instead of
# the hashed production assets): a test that passes there verifies nothing that
# ships. Node runs the test driver only; the server under test has none.
#
# Three servers, all on ephemeral loopback ports, each over its own copy of the
# fixture (e2e/fixture.mjs):
#   local — auth off, the out-of-the-box single-user experience;
#   auth  — auth on, with an admin token and one narrowed to Entity concepts
#           under infra/ in the atlas KB;
#   ext   — auth on, with a pinned plugin whose atlas side declares a view and
#           an app (D1938); the app lives on a fourth loopback port, served by
#           e2e/app-origin.mjs, which records the headers it receives.
# Another one, over a KB of its own, is the Surveyor spec's: a real Surveyor
# (scripts/demo-surveyor.mjs prepares it and a scripted model) writes into it, so
# no other spec sees a concept it did not expect.
#
# Usage: web/e2e/run.sh [playwright args...]   (make e2e-web)

set -euo pipefail

WEB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_ROOT="$(cd "${WEB_DIR}/.." && pwd)"
BIN="${REPO_ROOT}/bin/cartographer"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/cartographer_e2e_web_XXXXXX")"
PIDS=()
PREPARED=()
cleanup() {
    for pid in ${PREPARED[@]+"${PREPARED[@]}"}; do kill "$pid" 2>/dev/null || true; done
    for pid in "${PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
    for pid in "${PIDS[@]}"; do wait "$pid" 2>/dev/null || true; done
    rm -rf "$TMP"
}
trap cleanup EXIT

free_port() {
    node -e 'const s=require("net").createServer();s.listen(0,"127.0.0.1",()=>{console.log(s.address().port);s.close()})'
}

wait_health() {
    local url="$1" log="$2"
    for _ in $(seq 1 60); do
        # Past bootstrap too (D348): until then /ui/ and /api are 503.
        local body
        body=$(curl -sf "${url}/health" 2>/dev/null) || body=""
        if printf '%s' "$body" | grep -q '"started_at"' && ! printf '%s' "$body" | grep -q '"bootstrapping"'; then return 0; fi
        sleep 0.5
    done
    echo "[e2e-web] server at ${url} never became healthy; its log:" >&2
    cat "$log" >&2
    return 1
}

echo "[e2e-web] build"
make -C "$REPO_ROOT" --no-print-directory build

node "${WEB_DIR}/e2e/fixture.mjs" "${TMP}/local"
node "${WEB_DIR}/e2e/fixture.mjs" "${TMP}/auth"
# serve never creates a KB (D906): the fixture folders become ones.
"${REPO_ROOT}/test/lib/kb-bootstrap.sh" "${TMP}"/local/{atlas,annex,void} "${TMP}"/auth/{atlas,annex,void}

LOCAL_PORT="$(free_port)"
AUTH_PORT="$(free_port)"

# Each server keeps its credentials and its audit log (always on, D905) in its
# own temp directory, not in the runner's home.
CARTOGRAPHER_CREDENTIALS_DIR="${TMP}/local-credentials" CARTOGRAPHER_AUDIT_LOG="${TMP}/local-audit/audit.log" \
CARTOGRAPHER_AUTH=false "$BIN" serve --http "127.0.0.1:${LOCAL_PORT}" \
    --kb "${TMP}/local/atlas,${TMP}/local/annex,${TMP}/local/void" \
    >"${TMP}/local.log" 2>&1 &
PIDS+=("$!")

cat >"${TMP}/auth.yaml" <<EOF
http: "127.0.0.1:${AUTH_PORT}"
auth:
  mode: "on"
  roles:
    - name: infra-entities
      rules:
        - kb: atlas
          access: r
          maps: [infra]
          types: [Entity]
  tokens:
    - token: e2e-admin-token
      id: e2e-admin
    - token: e2e-narrow-token
      id: e2e-narrow
      roles: [infra-entities]
EOF
# The tokens come from the YAML alone: an operator's exported env must not
# widen or replace them.
# The KBs are folders, mounted from the command line: a kbs[] entry names a remote.
env -u CARTOGRAPHER_TOKENS -u CARTOGRAPHER_AUTH \
    CARTOGRAPHER_CREDENTIALS_DIR="${TMP}/auth-credentials" CARTOGRAPHER_AUDIT_LOG="${TMP}/auth-audit/audit.log" \
    "$BIN" serve --config "${TMP}/auth.yaml" \
    --kb "${TMP}/auth/atlas,${TMP}/auth/annex,${TMP}/auth/void" \
    >"${TMP}/auth.log" 2>&1 &
PIDS+=("$!")

# ext: the same code, built as a dev build. A schema 2 plugin declares a floor
# (>=0.29.0) that `git describe` of a checkout whose last tag is older, or a
# shallow one, would make the pin refuse. A "dev" version satisfies every range
# (core.RangeMet), so the floor never depends on the checkout, and it is on no
# release line: the server asks GitHub for neither an update nor the release
# history (serverUpdateEnabled), which a suite that runs offline must not do.
# The bundle it serves is the same one.
EXT_BIN="${TMP}/cartographer-ext"
(cd "$REPO_ROOT" && go build -ldflags "-X main.version=dev" -o "$EXT_BIN" ./cmd/cartographer)

node "${WEB_DIR}/e2e/fixture.mjs" "${TMP}/ext"
"${REPO_ROOT}/test/lib/kb-bootstrap.sh" "${TMP}"/ext/{atlas,annex,void}

EXT_PORT="$(free_port)"
APP_PORT="$(free_port)"

# The plugin is written here because its app URL holds the app's port. The view
# draws the public KB list (a stable GET route); the app opens /board/ on the
# app origin.
PLUGIN_SRC="${TMP}/ext-plugin"
mkdir -p "${PLUGIN_SRC}/views" "${PLUGIN_SRC}/apps"
cat >"${PLUGIN_SRC}/cartographer-plugin.yaml" <<EOF
schema: 2
name: e2e-board
version: 1.0.0
display_name: E2E board
description: A view over the KB list and an app on its own origin.
cartographer: ">=0.29.0"
components:
  atlas:
    sdk: {views: 1, apps: 1}
EOF
cat >"${PLUGIN_SRC}/views/registry.yaml" <<EOF
title: Registry
description: The KBs this server mounts.
icon: sources
scope: global
source:
  route: /api/v1/kbs
  items: kbs
renderer: table
columns:
  - {key: name, label: KB}
  - {key: status, label: Status, format: badge}
EOF
cat >"${PLUGIN_SRC}/apps/board.yaml" <<EOF
title: Board
description: A board hosted on another origin.
url: http://127.0.0.1:${APP_PORT}/board/
EOF

# The pin is the only consent a server takes: vendor the tree into a read-only
# store and pin the digest it prints.
if ! "$EXT_BIN" plugin vendor "$PLUGIN_SRC" --to "${TMP}/plugins" >"${TMP}/vendor.out" 2>&1; then
    echo "[e2e-web] plugin vendor failed:" >&2
    cat "${TMP}/vendor.out" >&2
    exit 1
fi
EXT_DIGEST="$(sed -n 's/^digest \([0-9a-f]\{64\}\)$/\1/p' "${TMP}/vendor.out")"
if [ -z "$EXT_DIGEST" ]; then
    echo "[e2e-web] plugin vendor printed no digest:" >&2
    cat "${TMP}/vendor.out" >&2
    exit 1
fi

# A second plugin carries a page and a server side (pluginpage.spec.ts): a read-only
# atlas=True tool, a writes=True one and a plain one. Its page asks its plugin for
# each over the port, tries its own fetch, reads its origin and the parent's
# document, and tries to navigate its own frame to the app origin. The page is a
# file, not inline: the page CSP allows script-src 'self' only.
PAGE_SRC="${TMP}/ext-page-plugin"
mkdir -p "${PAGE_SRC}/page"
cat >"${PAGE_SRC}/cartographer-plugin.yaml" <<EOF
schema: 2
name: e2e-page
version: 1.0.0
display_name: E2E page
description: A page that calls its own plugin.
cartographer: ">=0.29.0"
components:
  server:
    sdk: {scripts: 1}
    permissions: {kb: read}
  atlas:
    sdk: {page: 1}
EOF
cat >"${PAGE_SRC}/server.star" <<'EOF'
def reply(args):
    return "tool answered"

tool("list", reply, "A read-only tool its page may call.", atlas=True)
tool("wr", reply, "A writing tool.", writes=True)
tool("plain", reply, "A read-only tool its page may not call.")
EOF
cat >"${PAGE_SRC}/page/index.html" <<'EOF'
<!doctype html>
<meta charset="utf-8">
<title>E2E page</title>
<body><button id="go">go</button><pre id="out"></pre><script src="app.js"></script></body>
EOF
cat >"${PAGE_SRC}/page/app.js" <<EOF
var APP = "http://127.0.0.1:${APP_PORT}/board/";
EOF
cat >>"${PAGE_SRC}/page/app.js" <<'EOF'
var out = document.getElementById("out");
function show(key, value) {
  var line = document.createElement("div");
  line.id = key;
  line.textContent = key + "=" + value;
  out.appendChild(line);
}
show("booted", "1");
window.onerror = function (message) { show("error", message); };
function probe() {
  show("origin", self.origin);
  try { show("parent", String(window.parent.document.title)); } catch (e) { show("parent", "blocked"); }
  fetch("/api/ui/v1/kbs").then(function () { show("fetch", "ok"); }, function () { show("fetch", "failed"); });
}
// The navigation attempt waits for a click of the spec: a refused navigation may replace
// the document with an error page, and the spec must have read the rest by then.
document.getElementById("go").addEventListener("click", function () { location.href = APP; });
window.addEventListener("message", function (event) {
  if (!event.data || event.data.type !== "cartographer:init") return;
  var port = event.ports[0];
  show("init", event.data.version + " " + event.data.plugin + " " + event.data.kb + " " + event.data.theme);
  port.onmessage = function (m) {
    var d = m.data;
    if (d.type === "cartographer:theme") { show("theme", d.theme); return; }
    show("answer" + d.id, d.error ? "error:" + d.error.message : "result:" + d.result);
  };
  ["list", "wr", "plain"].forEach(function (tool, i) { port.postMessage({ id: i + 1, tool: tool }); });
  probe();
});
window.parent.postMessage({ type: "cartographer:ready", version: 2 }, "*");
EOF
if ! "$EXT_BIN" plugin vendor "$PAGE_SRC" --to "${TMP}/plugins" >"${TMP}/vendor-page.out" 2>&1; then
    echo "[e2e-web] plugin vendor (page) failed:" >&2
    cat "${TMP}/vendor-page.out" >&2
    exit 1
fi
PAGE_DIGEST="$(sed -n 's/^digest \([0-9a-f]\{64\}\)$/\1/p' "${TMP}/vendor-page.out")"
if [ -z "$PAGE_DIGEST" ]; then
    echo "[e2e-web] plugin vendor (page) printed no digest:" >&2
    cat "${TMP}/vendor-page.out" >&2
    exit 1
fi

# The public API (/api/v1) is off unless asked for, and the view reads it.
cat >"${TMP}/ext.yaml" <<EOF
http: "127.0.0.1:${EXT_PORT}"
api:
  enabled: true
auth:
  mode: "on"
  tokens:
    - token: e2e-ext-token
      id: e2e-ext
plugins_dir: "${TMP}/plugins"
plugins:
  e2e-board:
    digest: ${EXT_DIGEST}
    enabled: true
  e2e-page:
    digest: ${PAGE_DIGEST}
    enabled: true
    kbs: [atlas, annex]
    atlas_page: true
EOF
env -u CARTOGRAPHER_TOKENS -u CARTOGRAPHER_AUTH -u CARTOGRAPHER_API_ENABLED \
    CARTOGRAPHER_CREDENTIALS_DIR="${TMP}/ext-credentials" CARTOGRAPHER_AUDIT_LOG="${TMP}/ext-audit/audit.log" \
    "$EXT_BIN" serve --config "${TMP}/ext.yaml" \
    --kb "${TMP}/ext/atlas,${TMP}/ext/annex,${TMP}/ext/void" \
    >"${TMP}/ext.log" 2>&1 &
PIDS+=("$!")

node "${WEB_DIR}/e2e/app-origin.mjs" "$APP_PORT" >"${TMP}/app.log" 2>&1 &
PIDS+=("$!")

node "${WEB_DIR}/e2e/fixture.mjs" "${TMP}/surveyor"
"${REPO_ROOT}/test/lib/kb-bootstrap.sh" "${TMP}/surveyor/atlas"
SURVEYOR_PORT="$(free_port)"
CARTOGRAPHER_CREDENTIALS_DIR="${TMP}/surveyor-credentials" CARTOGRAPHER_AUDIT_LOG="${TMP}/surveyor-audit/audit.log" \
CARTOGRAPHER_AUTH=false "$BIN" serve --http "127.0.0.1:${SURVEYOR_PORT}" --kb "${TMP}/surveyor/atlas" \
    >"${TMP}/surveyor-server.log" 2>&1 &
PIDS+=("$!")

export E2E_LOCAL_URL="http://127.0.0.1:${LOCAL_PORT}"
export E2E_AUTH_URL="http://127.0.0.1:${AUTH_PORT}"
export E2E_EXT_URL="http://127.0.0.1:${EXT_PORT}"
export E2E_APP_URL="http://127.0.0.1:${APP_PORT}"
wait_health "$E2E_LOCAL_URL" "${TMP}/local.log"
wait_health "$E2E_AUTH_URL" "${TMP}/auth.log"
wait_health "$E2E_EXT_URL" "${TMP}/ext.log"
for _ in $(seq 1 60); do
    curl -sf "${E2E_APP_URL}/__requests" >/dev/null 2>&1 && break
    sleep 0.5
done
curl -sf "${E2E_APP_URL}/__requests" >/dev/null 2>&1 || {
    echo "[e2e-web] the app origin never answered; its log:" >&2
    cat "${TMP}/app.log" >&2
    exit 1
}
export SURVEYOR_URL="http://127.0.0.1:${SURVEYOR_PORT}" SURVEYOR_KB=atlas
wait_health "$SURVEYOR_URL" "${TMP}/surveyor-server.log"
# KEY=VALUE lines are the spec's environment, PID=<n> a process to stop (the scripted model).
while IFS= read -r line; do
    case "$line" in
        PID=*) PREPARED+=("${line#PID=}") ;;
        [A-Z_]*=*) export "$line" ;;
    esac
done < <(node "${WEB_DIR}/scripts/demo-surveyor.mjs" "$TMP" "$SURVEYOR_URL" atlas infra infra/gateway)

echo "[e2e-web] local ${E2E_LOCAL_URL}, auth ${E2E_AUTH_URL}, ext ${E2E_EXT_URL}, app ${E2E_APP_URL}"
cd "$WEB_DIR"
# A headless run talks to no display server. Handed one (WSLg exports DISPLAY
# and WAYLAND_DISPLAY), Chromium's GPU process stalls 70-100 s on it before its
# first WebGL context, so the first test's navigation never returns (#1665).
# A headed or UI run keeps them: it draws on that display.
case " $* " in
    *" --headed "*|*" --ui "*|*" --debug "*) ;;
    *) unset DISPLAY WAYLAND_DISPLAY ;;
esac
npx playwright test "$@"
