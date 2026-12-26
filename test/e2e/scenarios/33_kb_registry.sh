#!/usr/bin/env bash
# scenarios/33_kb_registry.sh — OPERATOR scenario: the registry KB drives the
# mounted set of a running server.
#
# kb-a is the registry KB. An entry naming an empty bare repository is committed,
# then set to archived, then back to active. Verifies, with curl and the binary only:
#   1. The KB is cloned, scaffolded and listed in /health within one interval.
#   2. Archived, it leaves kbs, shows in skipped_kbs and its clone stays on disk.
#   3. Active again, it is mounted, and the server was never restarted.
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

SCENARIO_NAME="33_kb_registry"
echo "=== Scenario ${SCENARIO_NAME} ==="

BIN="${REPO_ROOT}/bin/cartographer"
DIR="${E2E_TMP_DIR}/${SCENARIO_NAME}"
CONFIG="${DIR}/config.yaml"
LOG="${DIR}/server.log"
HOST="http://127.0.0.1:${E2E_HTTP_PORT}"
REGISTRY="${DIR}/kb-a"
mkdir -p "${DIR}/data" "${DIR}/remotes"
kb_make "$REGISTRY"
kb_bootstrap "$REGISTRY"
git init --quiet --bare -b main "${DIR}/remotes/kb-p1.git"

cat > "$CONFIG" <<YAML
http: "127.0.0.1:${E2E_HTTP_PORT}"
data: "${DIR}/data"
registry:
  kb: kb-a
  interval: 5s
  remotes:
    - "${DIR}/remotes"
YAML

# entry <lifecycle> commits the entry of kb-p1 in the registry KB.
entry() {
    mkdir -p "${REGISTRY}/data/kbs"
    printf -- '---\ntype: kb-entry\ntitle: kb-p1\nremote: %s\nlifecycle: %s\n---\n\n# kb-p1\n' \
        "${DIR}/remotes/kb-p1.git" "$1" > "${REGISTRY}/data/kbs/kb-p1.md"
    git -C "$REGISTRY" add -A
    git -C "$REGISTRY" -c user.name=User -c user.email=user@example.com commit --quiet -m "entry: $1"
}

# wait_log <text> <count> waits until the server log has the line count times.
wait_log() {
    local i
    for i in $(seq 1 60); do
        [[ "$(grep -cF -- "$1" "$LOG")" -ge "$2" ]] && return 0
        sleep 0.5
    done
    echo "[timeout] the log never had: $1" >&2
    return 1
}

CARTOGRAPHER_AUTH=false CARTOGRAPHER_TOKENS= \
CARTOGRAPHER_CREDENTIALS_DIR="${DIR}/credentials" CARTOGRAPHER_AUDIT_LOG="${DIR}/audit/audit.log" \
    "$BIN" serve --config "$CONFIG" --kb "$REGISTRY" >"$LOG" 2>&1 &
_SERVER_PID_FILE="${DIR}/server.pid"
echo "$!" > "$_SERVER_PID_FILE"
trap 'server_stop' EXIT
server_wait_health 20

echo ""
echo "--- Phase 1: an active entry is mounted ---"
entry active
wait_log 'registry: mounted KB "kb-p1"' 1
assert_mcp_contains "the KB is mounted" "$(curl -s "${HOST}/health")" '"name":"kb-p1"'

echo ""
echo "--- Phase 2: archived ---"
entry archived
wait_log 'registry: unmounted KB "kb-p1" (archived)' 1
HEALTH="$(curl -s "${HOST}/health")"
assert_mcp_contains "the KB is listed as skipped" "$HEALTH" '"skipped_kbs":[{"name":"kb-p1","reason":"archived by its registry entry"}]'
assert_mcp_not_discloses "no server path in /health" "$HEALTH" "${DIR}"
assert_file_exists "${DIR}/data/kb-p1/data/index.md"

echo ""
echo "--- Phase 3: active again, with no restart ---"
entry active
wait_log 'registry: mounted KB "kb-p1"' 2
assert_mcp_contains "the KB is mounted again" "$(curl -s "${HOST}/health")" '"name":"kb-p1"'
if kill -0 "$(cat "$_SERVER_PID_FILE")" 2>/dev/null; then
    echo "[OK] the server was never restarted"
else
    echo "[FAIL] the server is not running"
    E2E_FAILURES=$((E2E_FAILURES + 1))
fi

if [[ "$E2E_FAILURES" -eq 0 ]]; then
    echo "[SCENARIO ${SCENARIO_NAME}] PASS"
    exit 0
else
    echo "[SCENARIO ${SCENARIO_NAME}] FAIL (${E2E_FAILURES} assertion(s) failed)"
    exit 1
fi
