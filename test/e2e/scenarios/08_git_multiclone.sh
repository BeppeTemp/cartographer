#!/usr/bin/env bash
# scenarios/08_git_multiclone.sh — OPERATOR scenario: git as synchronization.
#
# Two independent cartographer instances, each on its own clone of the same
# KB-remote (shared bare repo). A write via MCP on instance A gets committed
# and pushed; a subsequent operation on instance B triggers a
# fetch+pull-rebase (SyncIn) and sees the concept created by A.
#
# Filesystem oracle: the concept created on A exists in clone B's working tree.
# Does NOT require the agent (only git + curl MCP).
#
# Expected environment variables: E2E_TMP_DIR, E2E_HTTP_PORT, REPO_ROOT.

set -uo pipefail

SCENARIO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
E2E_DIR="$(cd "${SCENARIO_DIR}/.." && pwd)"

# shellcheck source=../lib/assert.sh
source "${E2E_DIR}/lib/assert.sh"
# shellcheck source=../lib/kb.sh
source "${E2E_DIR}/lib/kb.sh"
# shellcheck source=../lib/server.sh
source "${E2E_DIR}/lib/server.sh"

SCENARIO_NAME="08_git_multiclone"
echo "=== Scenario ${SCENARIO_NAME} ==="

BIN="${REPO_ROOT}/bin/cartographer"
if [[ ! -x "$BIN" ]]; then
    echo "[ERROR] binary not found: ${BIN}" >&2
    exit 1
fi

DIR="${E2E_TMP_DIR}/${SCENARIO_NAME}"
# The host has no git identity (run.sh), and a local server refuses a write to a KB with a
# remote without one (D1974): the server file names it.
IDENT_CFG="${DIR}/identity.yaml"
mkdir -p "$DIR"
printf 'git:\n  identities:\n    default: "Ada Example <ada@example.test>"\n' > "$IDENT_CFG"
mkdir -p "$DIR"
BARE="${DIR}/remote.git"
KBA="${DIR}/kbA"
KBB="${DIR}/kbB"
# Each instance gets a port free when it binds (e2e_serve), not E2E_HTTP_PORT + n (#2275).
PORT_A=""
PORT_B=""

PID_A=""
PID_B=""
cleanup() {
    [[ -n "$PID_A" ]] && kill "$PID_A" 2>/dev/null
    [[ -n "$PID_B" ]] && kill "$PID_B" 2>/dev/null
}
trap cleanup EXIT

mcp() {
    local port="$1" kb="$2" payload="$3"
    curl -sf -X POST "http://127.0.0.1:${port}/mcp?kb=${kb}" \
        -H 'content-type: application/json' -d "$payload" >/dev/null
}

# --- Setup: bare remote + clone A initialized as KB ---
echo "[08] init bare remote + KB on clone A"
git init --bare "$BARE" >/dev/null 2>&1
# A KB is always initialized on main; make the remote advertise the same branch
# so the scenario does not depend on the host's init.defaultBranch.
git -C "$BARE" symbolic-ref HEAD refs/heads/main
kb_bootstrap "$KBA"

# Start instance A on KBA (made a KB by kb_bootstrap above: serve never creates one).
CARTOGRAPHER_AUTH=false K_SERVICE=e2e \
    e2e_serve "${DIR}/srvA.log" --config "$IDENT_CFG" --kb "$KBA" || { echo "[ERROR] server A not responding"; exit 1; }
PID_A="$E2E_SERVE_PID"; PORT_A="$E2E_SERVE_PORT"

# Connect KBA to the bare repo and initial push (operator operation, direct git).
BRANCH="$(git -C "$KBA" branch --show-current)"
git -C "$KBA" remote add origin "$BARE" 2>/dev/null
git -C "$KBA" push -u origin "$BRANCH" >/dev/null 2>&1

# Clone B from the bare repo and start instance B.
echo "[08] clone B from remote + start instance B"
git clone "$BARE" "$KBB" >/dev/null 2>&1
CARTOGRAPHER_AUTH=false K_SERVICE=e2e \
    e2e_serve "${DIR}/srvB.log" --config "$IDENT_CFG" --kb "$KBB" || { echo "[ERROR] server B not responding"; exit 1; }
PID_B="$E2E_SERVE_PID"; PORT_B="$E2E_SERVE_PORT"

# --- A writes a concept (autocommit + push to the bare repo) ---
echo "[08] write on instance A"
mcp "$PORT_A" "kbA" '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"shared","title":"Shared"}}}'
# One concept_batch: the write gate (D907) refuses an orphan page or one missing from its map index,
# and a child needs its parent expanded first.
mcp "$PORT_A" "kbA" '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"concept_batch","arguments":{"operations":[{"op":"write","id":"shared/notes","index_entry":true,"frontmatter":{"type":"Index","title":"Notes"},"body":"# Notes\n\nSee [[shared/notes/from-a]].\n"},{"op":"expand","id":"shared/notes"},{"op":"write","id":"shared/notes/from-a","index_entry":true,"frontmatter":{"type":"note","title":"From A"},"body":"Concept created on instance A."}]}}}'

# --- B performs an operation: SyncIn (fetch+pull) must bring in A's concept ---
echo "[08] operation on instance B (triggers SyncIn)"
mcp "$PORT_B" "kbB" '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"local-b","title":"Local B"}}}'

# --- Assertions (filesystem oracle) ---
echo ""
echo "--- Assertions ---"
CONCEPT_IN_B="${KBB}/data/shared/notes/from-a.md"
assert_file_exists "$CONCEPT_IN_B"
assert_file_contains "$CONCEPT_IN_B" "instance A"

# --- A person removes a page from the history and force-pushes (AC-rewritten-remote-1) ---
echo "[08] rewrite the remote's history, then restart A and write"
mcp "$PORT_A" "kbA" '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"concept_write","arguments":{"id":"shared/notes/from-a","frontmatter":{"type":"note","title":"From A"},"body":"Concept created on instance A. CANARY","force":true}}}'
for _ in $(seq 1 100); do
    [[ -n "$(git -C "$BARE" log --oneline -SCANARY main)" ]] && break
    sleep 0.2
done
if [[ -z "$(git -C "$BARE" log --oneline -SCANARY main)" ]]; then
    echo "[FAIL] setup: the page to remove never reached the remote"
    E2E_FAILURES=$((E2E_FAILURES + 1))
fi
PERSON="${DIR}/person"
git clone "$BARE" "$PERSON" >/dev/null 2>&1
git -C "$PERSON" reset -q --hard HEAD~1
git -C "$PERSON" push -q --force origin main
# A restart rather than waiting out the freshness window: the record is on disk.
kill "$PID_A" 2>/dev/null
wait "$PID_A" 2>/dev/null
CARTOGRAPHER_AUTH=false K_SERVICE=e2e \
    e2e_serve "${DIR}/srvA2.log" --config "$IDENT_CFG" --kb "$KBA" || { echo "[ERROR] server A not responding"; exit 1; }
PID_A="$E2E_SERVE_PID"; PORT_A="$E2E_SERVE_PORT"
mcp "$PORT_A" "kbA" '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"map_create","arguments":{"name":"after-rewrite","title":"After"}}}'
for _ in $(seq 1 100); do
    git -C "$BARE" cat-file -e "main:data/after-rewrite" 2>/dev/null && break
    sleep 0.2
done
assert_file_exists "${KBA}/data/after-rewrite/index.md"
assert_file_contains "${DIR}/srvA2.log" "history was rewritten"
if git -C "$BARE" cat-file -e "main:data/after-rewrite/index.md" 2>/dev/null &&
    [[ -z "$(git -C "$BARE" log --oneline -SCANARY main)" ]]; then
    echo "[PASS] the removed commit stayed off the remote"
else
    echo "[FAIL] the remote: the write did not land, or the removed commit came back"
    E2E_FAILURES=$((E2E_FAILURES + 1))
fi

# --- Report ---
echo ""
if [[ "$E2E_FAILURES" -eq 0 ]]; then
    echo "[SCENARIO ${SCENARIO_NAME}] PASS"
    exit 0
else
    echo "[SCENARIO ${SCENARIO_NAME}] FAIL (${E2E_FAILURES} assertion(s) failed)"
    exit 1
fi
