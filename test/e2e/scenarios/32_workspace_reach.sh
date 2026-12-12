#!/usr/bin/env bash
# scenarios/32_workspace_reach.sh — OPERATOR scenario: what a folder reaches. A binding
# can serve its own KBs only (`--isolated`), withhold a KB (`--exclude`) or read the KBs
# its KBs contain (`--subtree`); the options are checked at the command line, stored,
# listed, and an isolated folder receives its own KBs and one override line.
#
# Setup: client-kb depends on core-kb and contains desc-kb; a folder is bound to
# client-kb in turn with --exclude, --subtree and --isolated.
#
# Verifies (operator channel only — no agent/model):
#   1. --isolated with --no-lineage, --exclude, --subtree or --no-kb is a usage error.
#   2. --subtree and --isolated are listed and `workspace resolve` says what the folder gets;
#      after a sync the derived state and `status` hold the subtree (desc-kb of client-kb),
#      and `workspace resolve` names it read-only.
#   3. After a sync an isolated folder holds client-kb's skill and not core-kb's, and its
#      instructions file starts with the line naming client-kb only.
#   4. An isolated routed session (`isolated=1&kbs=client-kb`, what the bridge asks) is
#      confirmed by the server and its guide and kb_status name neither core-kb nor desc-kb;
#      the same call without isolated=1 still names them.
#   5. A bind without --isolated turns it off: core-kb's skill comes back.
#
# AC-kb-reach-30: this scenario is the criterion.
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

SCENARIO_NAME="32_workspace_reach"
echo "=== Scenario ${SCENARIO_NAME} ==="

DIR="${E2E_TMP_DIR}/${SCENARIO_NAME}"
SANDBOX="${DIR}/home"
BIN="${REPO_ROOT}/bin/cartographer"
SERVER_URL="http://127.0.0.1:${E2E_HTTP_PORT}/mcp"
CLIENT_KB="${DIR}/client-kb"
CORE_KB="${DIR}/core-kb"
DESC_KB="${DIR}/desc-kb"
FOLDER="${DIR}/code"

mkdir -p "$DIR" "$SANDBOX" "$FOLDER"

make_kb() {
    local dir="$1" name="$2"
    kb_make "$dir"
    mkdir -p "${dir}/skills/skill-${name}"
    printf -- '---\nname: skill-%s\ndescription: A skill of %s.\ninherit: true\n---\n# %s\n' "$name" "$name" "$name" > "${dir}/skills/skill-${name}/SKILL.md"
}
make_kb "$CLIENT_KB" client-kb
make_kb "$CORE_KB" core-kb
make_kb "$DESC_KB" desc-kb
printf 'depends_on:\n  - name: core-kb\n    remote: example.com/owner/core-kb\ncontains:\n  - name: desc-kb\n    remote: example.com/owner/desc-kb\n' > "${CLIENT_KB}/settings.yaml"

bootstrap_remote() {
    local dir="$1" name="$2"
    kb_bootstrap "$dir"
    git -C "$dir" remote add origin "https://example.com/owner/${name}.git"
    git -C "$dir" add -A
    git -C "$dir" -c user.name=e2e -c user.email=e2e@example.com commit -q -m "fixture" --allow-empty
    git -C "$dir" update-ref refs/remotes/origin/master HEAD
    git -C "$dir" symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/master
}
bootstrap_remote "$CLIENT_KB" client-kb
bootstrap_remote "$CORE_KB" core-kb
bootstrap_remote "$DESC_KB" desc-kb

printf 'http: "127.0.0.1:%s"\n' "$E2E_HTTP_PORT" > "${DIR}/config.yaml"
E2E_CONFIG="${DIR}/config.yaml" server_start "${CLIENT_KB},${CORE_KB},${DESC_KB}"
server_wait_health 20
trap 'server_stop' EXIT

run_client() {
    local out="$1"; shift
    (cd "$SANDBOX" && HOME="$SANDBOX" "$BIN" "$@") >"$out" 2>&1
}

echo ""
echo "--- Phase 1: connect and sync once, so the server's routed endpoint is recorded ---"
run_client "${DIR}/connect.log" connect claude --server-url "$SERVER_URL" --kb client-kb || true
if run_client "${DIR}/sync0.log" sync; then
    _assert_pass "first sync succeeds"
else
    _assert_fail "first sync failed: $(cat "${DIR}/sync0.log")"
fi

echo ""
echo "--- Phase 2: the usage errors of --isolated ---"
n=0
for extra in "--kb client-kb --no-lineage" "--kb client-kb --exclude core-kb" "--kb client-kb --subtree" "--no-kb"; do
    n=$((n + 1))
    # shellcheck disable=SC2086
    if run_client "${DIR}/usage${n}.log" workspace bind claude "$FOLDER" --isolated $extra; then
        _assert_fail "--isolated ${extra} was accepted"
    else
        assert_file_contains "${DIR}/usage${n}.log" "--isolated"
    fi
done

echo ""
echo "--- Phase 3: --subtree and --exclude are stored and listed ---"
if run_client "${DIR}/bind-subtree.log" workspace bind claude "$FOLDER" --kb client-kb --subtree; then
    _assert_pass "bind --subtree"
else
    _assert_fail "bind --subtree failed: $(cat "${DIR}/bind-subtree.log")"
fi
run_client "${DIR}/list-subtree.log" workspace list claude || true
assert_file_contains "${DIR}/list-subtree.log" "[subtree]"
if run_client "${DIR}/sync-subtree.log" sync; then
    _assert_pass "sync after the subtree bind"
else
    _assert_fail "sync after the subtree bind failed: $(cat "${DIR}/sync-subtree.log")"
fi
# The descendant is stored in the derived state and shown by status and resolve,
# and it is never pulled: no skill of desc-kb reaches the folder.
DERIVED="$(find "$SANDBOX" -name workspace-derived.json -print -quit)"
if [[ -n "$DERIVED" ]] && python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
sys.exit(0 if d.get("subtree", {}).get("client-kb") == ["desc-kb"] else 1)
' "$DERIVED"; then
    _assert_pass "the derived state holds desc-kb as the subtree of client-kb"
else
    _assert_fail "the derived state ${DERIVED:-<none>} has no subtree desc-kb of client-kb"
fi
run_client "${DIR}/status-subtree.log" status || true
assert_file_contains "${DIR}/status-subtree.log" "subtree: desc-kb (of client-kb)"
run_client "${DIR}/resolve-subtree.log" workspace resolve "$FOLDER" --provider claude || true
assert_file_contains "${DIR}/resolve-subtree.log" "+ desc-kb read-only (subtree"
assert_file_not_exists "${FOLDER}/.claude/skills/skill-desc-kb/SKILL.md"
if run_client "${DIR}/bind-exclude.log" workspace bind claude "$FOLDER" --kb client-kb --exclude core-kb; then
    _assert_pass "bind --exclude"
else
    _assert_fail "bind --exclude failed: $(cat "${DIR}/bind-exclude.log")"
fi
run_client "${DIR}/list-exclude.log" workspace list claude || true
assert_file_contains "${DIR}/list-exclude.log" "[exclude core-kb]"

echo ""
echo "--- Phase 4: an isolated folder holds its own KBs and one line ---"
if run_client "${DIR}/bind-isolated.log" workspace bind claude "$FOLDER" --kb client-kb --isolated; then
    _assert_pass "bind --isolated"
else
    _assert_fail "bind --isolated failed: $(cat "${DIR}/bind-isolated.log")"
fi
assert_file_contains "${DIR}/bind-isolated.log" "isolated: the folder serves client-kb only"
run_client "${DIR}/list-isolated.log" workspace list claude || true
assert_file_contains "${DIR}/list-isolated.log" "[isolated]"
run_client "${DIR}/resolve.log" workspace resolve "$FOLDER" --provider claude || true
assert_file_contains "${DIR}/resolve.log" "isolated: this folder gets its own KBs only"
if run_client "${DIR}/sync1.log" sync; then
    _assert_pass "sync after the isolated bind"
else
    _assert_fail "sync after the isolated bind failed: $(cat "${DIR}/sync1.log")"
fi
assert_file_exists "${FOLDER}/.claude/skills/skill-client-kb/SKILL.md"
assert_file_not_exists "${FOLDER}/.claude/skills/skill-core-kb/SKILL.md"
if grep -rqF "This folder uses only client-kb." "$FOLDER"; then
    _assert_pass "the folder's instructions carry the isolated line"
else
    _assert_fail "no isolated line under ${FOLDER}"
fi

echo ""
echo "--- Phase 4b: an isolated routed session names no KB outside its set ---"
ROUTED="http://127.0.0.1:${E2E_HTTP_PORT}/mcp/routed"
rpc() { # <query> <body> [curl args...]
    local query="$1" body="$2"
    shift 2
    curl -s --max-time 30 -X POST "${ROUTED}${query}" -H 'Content-Type: application/json' "$@" -d "$body"
}
INIT='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}}'
GUIDE='{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kb_guide","arguments":{}}}'
STATUS='{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kb_status","arguments":{}}}'
rpc "?kbs=client-kb&isolated=1" "$INIT" -D "${DIR}/iso-headers.txt" -o "${DIR}/iso-init.json"
rpc "?kbs=client-kb&isolated=1" "$GUIDE" -o "${DIR}/iso-guide.json"
rpc "?kbs=client-kb&isolated=1" "$STATUS" -o "${DIR}/iso-status.json"
if grep -qi '^Cartographer-Isolated: 1' "${DIR}/iso-headers.txt"; then
    _assert_pass "the server confirms the isolated session"
else
    _assert_fail "no Cartographer-Isolated header: $(cat "${DIR}/iso-headers.txt")"
fi
assert_file_contains "${DIR}/iso-init.json" "client-kb"
assert_file_contains "${DIR}/iso-guide.json" "client-kb"
assert_file_contains "${DIR}/iso-status.json" "client-kb"
for f in iso-init iso-guide iso-status; do
    assert_file_not_contains "${DIR}/${f}.json" "core-kb"
    assert_file_not_contains "${DIR}/${f}.json" "desc-kb"
done
# The same call without isolated=1 still names the related KBs: the check has teeth.
rpc "?kbs=client-kb" "$STATUS" -o "${DIR}/open-status.json"
assert_file_contains "${DIR}/open-status.json" "core-kb"

echo ""
echo "--- Phase 5: a bind without --isolated turns it off ---"
run_client "${DIR}/bind-plain.log" workspace bind claude "$FOLDER" --kb client-kb || true
if run_client "${DIR}/sync2.log" sync; then
    _assert_pass "sync after the plain bind"
else
    _assert_fail "sync after the plain bind failed: $(cat "${DIR}/sync2.log")"
fi
assert_file_exists "${FOLDER}/.claude/skills/skill-core-kb/SKILL.md"
if grep -rqF "This folder uses only" "$FOLDER"; then
    _assert_fail "the isolated line outlived the flag"
else
    _assert_pass "the isolated line went with the flag"
fi

echo ""
if [[ "${E2E_FAILURES}" -eq 0 ]]; then
    echo "[SCENARIO ${SCENARIO_NAME}] PASS"
    exit 0
else
    echo "[SCENARIO ${SCENARIO_NAME}] FAIL (${E2E_FAILURES} assertion(s) failed)"
    exit 1
fi
