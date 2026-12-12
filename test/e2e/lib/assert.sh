#!/usr/bin/env bash
# lib/assert.sh — assertion helpers for E2E tests.
# The functions do NOT terminate the script: they accumulate failures in E2E_FAILURES (integer).
# The caller decides the exit code based on the value of E2E_FAILURES.
#
# Trap (D214): never `echo "$body" | grep -q …` here or in a scenario. The scenarios
# run under `set -o pipefail`; grep -q exits on the first match and echo, still
# writing a body larger than the pipe, dies of SIGPIPE (141), so a passing check
# reports "lacks" and a not-discloses check passes on a leak. Use a here-string
# (`grep -qF -- "$needle" <<<"$body"`); lib/selftest.sh pins it with a 300 KB body.

# Global failure counter (initialized to 0 by the runner).
E2E_FAILURES="${E2E_FAILURES:-0}"

# _assert_pass <msg>
#   Prints [PASS] and the message.
_assert_pass() {
    echo "[PASS] $1"
}

# _assert_fail <msg>
#   Prints [FAIL] and the message; increments E2E_FAILURES.
_assert_fail() {
    echo "[FAIL] $1"
    E2E_FAILURES=$((E2E_FAILURES + 1))
}

# assert_dir_exists <path> <msg>
#   Verifies that the directory exists.
assert_dir_exists() {
    local path="$1"
    local msg="${2:-directory exists: ${path}}"
    if [[ -d "$path" ]]; then
        _assert_pass "$msg"
    else
        _assert_fail "$msg — directory not found: ${path}"
    fi
}

# assert_file_exists <path>
#   Verifies that the file exists.
assert_file_exists() {
    local path="$1"
    if [[ -f "$path" ]]; then
        _assert_pass "file exists: ${path}"
    else
        _assert_fail "file not found: ${path}"
    fi
}

# assert_file_not_exists <path>
#   Verifies that the file/path does not exist.
assert_file_not_exists() {
    local path="$1"
    if [[ -e "$path" ]]; then
        _assert_fail "file unexpectedly exists: ${path}"
    else
        _assert_pass "file absent: ${path}"
    fi
}

# assert_file_contains <path> <substring>
#   Verifies that the file contains the given substring.
assert_file_contains() {
    # `--` before the substring: one that starts with `-` (a flag name) is text,
    # not a grep option (without it grep fails and the assertion reads as absent).
    local path="$1"
    local substring="$2"
    if [[ ! -f "$path" ]]; then
        _assert_fail "assert_file_contains: file not found: ${path}"
        return
    fi
    if grep -qF -- "$substring" "$path" 2>/dev/null; then
        _assert_pass "file '${path}' contains '${substring}'"
    else
        _assert_fail "file '${path}' does not contain '${substring}'"
    fi
}

# assert_file_not_contains <path> <substring>
#   Verifies that the file does not contain the given substring (an absent
#   file trivially satisfies this).
assert_file_not_contains() {
    local path="$1"
    local substring="$2"
    if [[ ! -f "$path" ]]; then
        _assert_pass "file absent (therefore lacks '${substring}'): ${path}"
    elif grep -qF -- "$substring" "$path" 2>/dev/null; then
        _assert_fail "file '${path}' unexpectedly contains '${substring}'"
    else
        _assert_pass "file '${path}' does not contain '${substring}'"
    fi
}

# assert_git_log_nonempty <kb_dir>
#   Verifies that the KB has at least one git commit (written operations).
assert_git_log_nonempty() {
    local kb_dir="$1"
    if [[ ! -d "${kb_dir}/.git" ]]; then
        _assert_fail "assert_git_log_nonempty: not a git repo: ${kb_dir}"
        return
    fi
    local count
    count=$(git -C "$kb_dir" rev-list --count HEAD 2>/dev/null || echo 0)
    if [[ "$count" -gt 0 ]]; then
        _assert_pass "git log not empty in KB '${kb_dir}' (${count} commits)"
    else
        _assert_fail "git log empty in KB '${kb_dir}'"
    fi
}

# mcp_call <base_url> <kb> <token> <json_body>
#   POSTs a JSON-RPC body to <base_url>?kb=<kb> with a bearer token and
#   prints the raw HTTP response body. HTTP status is always 200 for a
#   well-formed JSON-RPC request (D118): authorization outcomes are carried
#   in the JSON-RPC result (isError + text), not the HTTP status code.
mcp_call() {
    local base="$1" kb="$2" token="$3" body="$4"
    curl -s -X POST "${base}?kb=${kb}" \
        -H "Content-Type: application/json" \
        -H "Authorization: Bearer ${token}" \
        -d "${body}"
}

# assert_mcp_ok <desc> <response_body>
#   Verifies a tools/call response succeeded (isError absent/false).
assert_mcp_ok() {
    local desc="$1" body="$2"
    if grep -qF -- '"isError":true' <<<"$body"; then
        _assert_fail "${desc} — expected success, got an application error: ${body}"
    else
        _assert_pass "$desc"
    fi
}

# assert_mcp_error_text <desc> <response_body> <expected_text>
#   Verifies a tools/call response is an application error whose content
#   text is exactly <expected_text> (e.g. "forbidden" or the D118 generic
#   non-disclosure string "not found"). "forbidden" also accepts the reasoned
#   form "forbidden: <code>: <hint>" (D343); "not found" stays exact, since a
#   reason there would confirm the id exists.
assert_mcp_error_text() {
    local desc="$1" body="$2" want="$3"
    local reasoned="\"text\":\"${want}\""
    [ "$want" = "forbidden" ] && reasoned="\"text\":\"forbidden: "
    if grep -qF -- '"isError":true' <<<"$body" && { grep -qF -- "\"text\":\"${want}\"" <<<"$body" || grep -qF -- "$reasoned" <<<"$body"; }; then
        _assert_pass "$desc"
    else
        _assert_fail "${desc} — expected isError with text '${want}', got: ${body}"
    fi
}

# assert_mcp_not_discloses <desc> <response_body> <forbidden_substring>
#   Verifies the response body does not leak the given substring (e.g. a
#   hidden concept's id or title) — the D118 non-disclosure invariant.
assert_mcp_not_discloses() {
    local desc="$1" body="$2" needle="$3"
    if grep -qF -- "$needle" <<<"$body"; then
        _assert_fail "${desc} — response unexpectedly discloses '${needle}': ${body}"
    else
        _assert_pass "$desc"
    fi
}

# assert_mcp_contains <desc> <response_body> <needle>
#   Verifies the response body contains the given substring: the positive twin
#   of assert_mcp_not_discloses.
assert_mcp_contains() {
    local desc="$1" body="$2" needle="$3"
    if grep -qF -- "$needle" <<<"$body"; then
        _assert_pass "$desc"
    else
        _assert_fail "${desc} — response lacks '${needle}': ${body:0:400}"
    fi
}

# assert_concept_exists <kb_dir> <pattern>
#   Looks for a .md file under <kb_dir> that:
#     1. Matches the pattern (passed to find -name)
#     2. Has valid YAML frontmatter (starts with '---')
assert_concept_exists() {
    local kb_dir="$1"
    local pattern="$2"
    local found
    found=$(find "$kb_dir" -name "$pattern" -name "*.md" 2>/dev/null | head -1)

    if [[ -z "$found" ]]; then
        _assert_fail "concept not found (pattern '${pattern}') in ${kb_dir}"
        return
    fi

    # Check YAML frontmatter: the first non-empty line must be '---'
    local first_line
    first_line=$(grep -m1 "." "$found" 2>/dev/null || true)
    if [[ "$first_line" == "---" ]]; then
        _assert_pass "concept found with YAML frontmatter: ${found}"
    else
        _assert_fail "concept found but without valid YAML frontmatter: ${found}"
    fi
}
