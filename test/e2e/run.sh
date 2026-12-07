#!/usr/bin/env bash
# Deterministic end-to-end test orchestrator.
#
# Usage:
#   ./test/e2e/run.sh [--only <scenario> | --optional | --script <path>] [--keep]
#
# The default loop runs scenarios/ only; --only also finds a scenario of optional/;
# --optional runs scenarios/ and then optional/ but 26_upgrade_from_previous (it needs
# the tags and has its own target, make e2e-upgrade): make e2e-nightly. --script runs one script
# at any path (a scratch usage scenario, make check-hosted USAGE=<script>), the same way.
#
# Every scenario drives the real binary through HTTP/CLI and asserts on
# filesystem, git state, HTTP status or process exit codes. No LLM is involved.

set -euo pipefail

E2E_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Exported: a script run with --script, outside scenarios/, finds lib/ through it.
export E2E_DIR
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

export E2E_HTTP_PORT="${E2E_HTTP_PORT:-47821}"
export REPO_ROOT

ONLY_SCENARIO=""
SCRIPT_PATH=""
OPTIONAL=false
KEEP=false

while [[ $# -gt 0 ]]; do
    case "$1" in
        --only)
            [[ $# -ge 2 ]] || { echo "[ERROR] --only requires a scenario" >&2; exit 2; }
            ONLY_SCENARIO="$2"
            shift 2
            ;;
        --script)
            [[ $# -ge 2 ]] || { echo "[ERROR] --script requires a path" >&2; exit 2; }
            SCRIPT_PATH="$2"
            shift 2
            ;;
        --optional)
            OPTIONAL=true
            shift
            ;;
        --keep)
            KEEP=true
            shift
            ;;
        *)
            echo "[ERROR] unknown flag: $1" >&2
            exit 2
            ;;
    esac
done
[[ -z "$ONLY_SCENARIO" || "$OPTIONAL" == false ]] || { echo "[ERROR] --only and --optional do not combine" >&2; exit 2; }
[[ -z "$SCRIPT_PATH" || ( -z "$ONLY_SCENARIO" && "$OPTIONAL" == false ) ]] || { echo "[ERROR] --script does not combine with --only or --optional" >&2; exit 2; }
[[ -z "$SCRIPT_PATH" || -f "$SCRIPT_PATH" ]] || { echo "[ERROR] script not found: ${SCRIPT_PATH}" >&2; exit 2; }

export E2E_TMP_DIR
E2E_TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/cartographer_e2e_XXXXXX")"
echo "[run] temp directory: ${E2E_TMP_DIR}"

# No git identity on this host (D996): a global user.name/user.email would hide
# every "host without a git identity" bug, the one that left 0.25.0 unable to
# publish. A scenario that commits by hand passes its identity with -c.
export GIT_CONFIG_GLOBAL="${E2E_TMP_DIR}/gitconfig" GIT_CONFIG_NOSYSTEM=1
# useConfigOnly: git must not guess an identity from the passwd entry and hostname.
printf '[init]\n\tdefaultBranch = master\n[user]\n\tuseConfigOnly = true\n' > "$GIT_CONFIG_GLOBAL"
unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL EMAIL
if git var GIT_COMMITTER_IDENT >/dev/null 2>&1; then
    echo "[ERROR] the isolated git config still yields an identity: the isolation regressed" >&2
    exit 1
fi

cleanup() {
    if [[ "$KEEP" == false ]]; then
        rm -rf "$E2E_TMP_DIR"
        echo "[run] cleanup done"
    else
        echo "[run] --keep: temp directory kept: ${E2E_TMP_DIR}"
    fi
}
trap cleanup EXIT

# The assertion helpers answer right before any scenario relies on them (D214).
echo "[run] lib/assert.sh self-test..."
bash "${E2E_DIR}/lib/selftest.sh" || { echo "[run] FAIL — lib/assert.sh self-test"; exit 1; }

# E2E_PREBUILT=1 runs the binary already at bin/cartographer (the nightly's release-shaped build)
# instead of replacing it with a plain `go build`.
if [[ "${E2E_PREBUILT:-}" == "1" ]]; then
    [[ -x "${REPO_ROOT}/bin/cartographer" ]] || { echo "[ERROR] E2E_PREBUILT=1 and no executable bin/cartographer" >&2; exit 1; }
    echo "[run] E2E_PREBUILT=1: using the existing bin/cartographer"
else
    echo "[run] build..."
    make -C "$REPO_ROOT" build
fi

SCENARIOS_DIR="${E2E_DIR}/scenarios"
TOTAL=0
FAILED=0
PASSED=0
# The scenarios' output is kept in E2E_TMP_DIR/<scenario>.out while it streams, so the
# report can name each failed scenario and show its [FAIL] lines at the end of the log,
# where a tail of the gate log or a reader looking for the verdict finds them (#1952).
# FAILED_LIST: "<scenario>: <first failing line>" per failed scenario; FAILED_NAMES: the names.
FAILED_LIST=""
FAILED_NAMES=""

run_scenario() {
    local script="$1"
    local name out rc first
    name="$(basename "$script" .sh)"
    out="${E2E_TMP_DIR}/${name}.out"
    TOTAL=$((TOTAL + 1))
    echo ""
    echo "======================================================"
    echo " Scenario: ${name}"
    echo "======================================================"

    # Not "if bash ...": the pipe is the point, and PIPESTATUS is the scenario's own exit.
    set +e
    bash "$script" 2>&1 | tee "$out"
    rc=${PIPESTATUS[0]}
    set -e
    if [[ "$rc" -eq 0 ]]; then
        PASSED=$((PASSED + 1))
    else
        FAILED=$((FAILED + 1))
        FAILED_NAMES="${FAILED_NAMES}${name}"$'\n'
        # The first failing assertion; a scenario that died without one (set -e, a crash)
        # is named by its exit code and last line. One line, ANSI codes and CRs removed.
        first="$(grep -m1 -F '[FAIL]' "$out" || true)"
        if [[ -z "$first" ]]; then
            first="no [FAIL] line, exit ${rc}: $(grep -v '^[[:space:]]*$' "$out" | tail -n 1 || true)"
        fi
        first="$(printf '%s' "$first" | tr -d '\r' | sed $'s/\033\\[[0-9;]*m//g' | cut -c1-200)"
        FAILED_LIST="${FAILED_LIST}${name}: ${first}"$'\n'
    fi
}

if [[ -n "$SCRIPT_PATH" ]]; then
    run_scenario "$(cd "$(dirname "$SCRIPT_PATH")" && pwd)/$(basename "$SCRIPT_PATH")"
elif [[ -n "$ONLY_SCENARIO" ]]; then
    # optional/ holds the scenarios the default loop skips (make e2e-upgrade).
    script="${SCENARIOS_DIR}/${ONLY_SCENARIO}.sh"
    [[ -f "$script" ]] || script="${E2E_DIR}/optional/${ONLY_SCENARIO}.sh"
    [[ -f "$script" ]] || { echo "[ERROR] scenario not found: ${ONLY_SCENARIO} (in scenarios/ or optional/)" >&2; exit 2; }
    run_scenario "$script"
else
    for script in "${SCENARIOS_DIR}"/*.sh; do
        [[ -f "$script" ]] || continue
        run_scenario "$script"
    done
    if [[ "$OPTIONAL" == true ]]; then
        for script in "${E2E_DIR}"/optional/*.sh; do
            [[ -f "$script" ]] || continue
            [[ "$(basename "$script" .sh)" == "26_upgrade_from_previous" ]] && continue
            run_scenario "$script"
        done
    fi
fi

echo ""
echo "======================================================"
echo " E2E Report"
echo "======================================================"
echo " Total   : ${TOTAL}"
echo " Passed  : ${PASSED}"
echo " Failed  : ${FAILED}"
echo "======================================================"

if [[ "$FAILED" -gt 0 ]]; then
    # The shape scripts/land.sh failing() reads: E2E FAILED: <scenario>: <first [FAIL] line>.
    # Then each failed scenario's [FAIL] lines (at most 20), or the end of its output when
    # it has none: the gate log keeps what failed even when its middle is cut.
    printf '%s' "$FAILED_LIST" | while IFS= read -r line; do
        echo "E2E FAILED: ${line}"
    done
    printf '%s' "$FAILED_NAMES" | while IFS= read -r name; do
        echo "------ ${name}"
        if grep -qF '[FAIL]' "${E2E_TMP_DIR}/${name}.out"; then
            grep -F '[FAIL]' "${E2E_TMP_DIR}/${name}.out" | head -n 20 || true
        else
            tail -n 20 "${E2E_TMP_DIR}/${name}.out" || true
        fi
    done
    echo "[run] FAIL — ${FAILED} scenario(s) failed"
    exit 1
fi

echo "[run] PASS — all scenarios passed"
