#!/usr/bin/env bash
# hosted-check.sh — `make check-run` on a GitHub-hosted runner (CHECK_MAKE=./scripts/hosted-check.sh).
#
#   hosted-check.sh check-run CHECK_PKGS="<list>" [CHECK_E2E=1] [CHECK_TIMEOUT=<min>]
#   hosted-check.sh check-run CHECK_USAGE=<script> [CHECK_TIMEOUT=<min>]
#
# What `make check` hands to CHECK_MAKE. The worktree state (uncommitted changes of tracked files
# and staged new files; never untracked ones) becomes a temporary commit on top of HEAD, built with plumbing
# in a private index so the user's index, HEAD and reflog are untouched; it is pushed to
# `check/<slug>-<path hash>-<sha12>`, hosted-check.yml is dispatched on it, this script waits and prints the
# failing log excerpt, and the branch is deleted on every exit path. A check/* branch is never a
# PR and never lands. Pushing needs write access: a contributor's push is refused (exit 75) and
# the check runs locally.
#
# The Linux leg is a `check` job (`make check-run CHECK_SPLIT=1`: fmt-check, vet, race, the e2e
# scenarios when asked) and `test (<n>/<count>)` shard jobs, the plain `go test` of CHECK_PKGS
# (scripts/test-shard.sh), as many as `scripts/ready-check-plan.sh --count` says for the packages (the
# `shards` input; #2626). CHECK_BASE=<commit> in the environment (`CHECK_BASE=<reviewed commit> make
# check-hosted`) makes every `affected-pkgs.sh --changed` of the check, this script's included, read the
# paths changed since that commit, so a re-check after a review fix round covers the fix only.
#
# Legs run in parallel in the dispatched run: Linux and, when the Windows
# list is not empty, Windows (the sharded `go test` of the packages the train gate's Windows leg
# covers). The script computes that list itself, from the same changed paths `make check` uses
# (`affected-pkgs.sh --changed | affected-pkgs.sh --code`): `make check` hands it nothing but
# CHECK_PKGS. A list that cannot be computed is exit 1 with the reason, never 75. A third leg,
# the browser suite (`make e2e-web` without the @video test), runs when those changed paths touch
# the frontend or its bundle (web/, internal/webui/: the pattern of scripts/ready-check-plan.sh),
# as the train gate's `web (browser)` leg would (#2437). The legs are
# read from the one poll of the run; a red check names the red leg(s) and prints each one's log
# excerpt.
#
# CHECK_USAGE=<script> (make check-hosted USAGE=<script>) runs that one script alone, as a scenario
# (`test/e2e/run.sh --script`, binary built by the job), instead of the three legs: no package is
# computed, the script need not be tracked (an untracked file named there is pushed with the branch,
# the one exception to "never untracked"), and the [PASS]/[FAIL] lines and `usage: exit <n>` are
# printed whatever the verdict. CHECK_TIMEOUT=<minutes> raises the job's timeout-minutes (default 30,
# at most 120), for a measurement; a run whose job was cancelled by that timeout is reported as
# `timeout`, not `cancelled`.
#
# Exit: 0 green, 1 red or cancelled or timed out, 2 bad call, 75 GitHub cannot run it (gh missing
# or unauthenticated, push or dispatch refused, run never appeared, network lost). Never 75 for a
# red check (D1704). The dispatch needs hosted-check.yml on the default branch: before the first
# landing it fails with 75.
#
#   HOSTED_CHECK_TEST_WIN_PKGS=<list>
#                                 TEST SEAM, never for a real run: a list in the environment (empty:
#                                 no Windows leg) replaces the computation, which needs the checkout's
#                                 upstream/main; a note on stderr says when it is used. No changed
#                                 paths are read then, so no browser leg either
#   HOSTED_CHECK_DRY=1            build the commit and print the branch, push nothing
#   HOSTED_CHECK_POLL=15          seconds before the first poll of the run; doubles after each poll
#   HOSTED_CHECK_POLL_MAX=60      ceiling of that back-off (a run costs ~15 calls, not ~720 an hour:
#                                 parallel checks share one REST quota)
#   HOSTED_CHECK_DISPATCH_POLL=5  seconds between the polls for the dispatched run to appear
#   HOSTED_CHECK_DISPATCH_TRIES=30  polls for the dispatched run to appear
#   HOSTED_CHECK_TIMEOUT=3600     seconds of waiting for the run, then cancel and exit 1
#   HOSTED_CHECK_RATE_FLOOR=0     a failed poll with this many core calls left or fewer waits for
#                                 the quota reset (capped at the timeout) instead of counting as lost
#   HOSTED_CHECK_GH_TRIES=4       tries of each read-only gh call (list, poll, jobs) before it counts as
#                                 failed; the dispatch is never retried (a second run would duplicate it)
#   HOSTED_CHECK_GH_WAIT=15       seconds between those tries
#   HOSTED_CHECK_TAIL=150         lines of the failed log printed
#   HOSTED_CHECK_PUSH_TRIES=3     tries of the push when it fails on a transport error (a refusal is
#                                 not retried); HOSTED_CHECK_PUSH_WAIT=5 seconds before the second,
#                                 doubling
set -euo pipefail

usage() { echo "usage: hosted-check.sh check-run [CHECK_PKGS=<packages>] [CHECK_E2E=1] [CHECK_USAGE=<script>] [CHECK_TIMEOUT=<minutes>]" >&2; exit 2; }
note() { echo "hosted-check: $*" >&2; }
unavailable() { note "$*"; exit 75; }

# 1. Arguments, validated before any git or gh call (builtins only).
# The hosted check has no guards job: `make guards` (guards-run) gets 75 and runs them locally, or
# wherever CHECK_LOCAL_FALLBACK says.
[ "${1:-}" = guards-run ] && unavailable "the hosted check offers no guards job: the guards run locally (or as CHECK_LOCAL_FALLBACK says)"
[ "${1:-}" = check-run ] || usage
shift
pkgs=
e2e=false
usage_script='' tmin=''
for a in "$@"; do
  case "$a" in
    CHECK_PKGS=*) pkgs=${a#CHECK_PKGS=} ;;
    CHECK_E2E=1) e2e=true ;;
    CHECK_USAGE=*) usage_script=${a#CHECK_USAGE=} ;;
    CHECK_TIMEOUT=*) tmin=${a#CHECK_TIMEOUT=} ;;
    *) usage ;;
  esac
done
# Whole-string match (a newline is not in the class), and no word may start with `-`: the list
# is expanded unquoted by make, where a newline starts a command and `-exec=...` a go test flag.
check_list() {
  [[ "$1" =~ ^[A-Za-z0-9_./\ -]*$ ]] || { note "bad package list"; exit 2; }
  local w
  for w in $1; do
    if [[ "$w" == -* ]]; then note "bad package list: $w looks like a flag"; exit 2; fi
  done
}
check_list "$pkgs"
# A relative path of a shell script in the repository, whole-string match (no newline), no `..` and no
# leading `-` (it reaches the workflow as an input and `bash`/`run.sh` as an argument).
if [ -n "$usage_script" ]; then
  [[ "$usage_script" =~ ^[A-Za-z0-9_][A-Za-z0-9_./-]*\.sh$ ]] && [[ "/$usage_script/" != */../* ]] || { note "bad USAGE script path: $usage_script"; exit 2; }
fi
# Minutes: 1 to 120. The cap keeps a typo from holding a runner for a day.
if [ -n "$tmin" ]; then
  [[ "$tmin" =~ ^[1-9][0-9]{0,2}$ ]] && [ "$tmin" -le 120 ] || { note "bad TIMEOUT: $tmin (minutes, 1 to 120)"; exit 2; }
fi
# The test seam: set (even empty) it replaces the computation of step 3. Its name is not one a
# shell or a CI job would export by accident, and a run that uses it says so.
winpkgs=${HOSTED_CHECK_TEST_WIN_PKGS-} win_given=${HOSTED_CHECK_TEST_WIN_PKGS+1}
check_list "$winpkgs"
[ -z "$win_given" ] || note "HOSTED_CHECK_TEST_WIN_PKGS is set: the Windows packages are NOT computed (test seam)"

dry=${HOSTED_CHECK_DRY:-}
poll=${HOSTED_CHECK_POLL:-15}
poll_max=${HOSTED_CHECK_POLL_MAX:-60}
# Absolute: the script runs from any directory and later changes to the toplevel.
src=${BASH_SOURCE[0]}
case "$src" in */*) here=${src%/*} ;; *) here=. ;; esac
here=$(cd "$here" && pwd)

# 2. Preconditions (75: GitHub cannot run it).
if [ -z "$dry" ]; then
  command -v gh >/dev/null 2>&1 || unavailable "gh is not installed"
  gh auth status >/dev/null 2>&1 || unavailable "gh is not authenticated"
  repo=$("$here/upstream-repo.sh" 2>/dev/null) && [ -n "$repo" ] || unavailable "cannot tell the upstream repository"
fi
cd "$(git rev-parse --show-toplevel)"
remote=origin
git remote get-url upstream >/dev/null 2>&1 && remote=upstream

# 3. The commit of the worktree state.
slug=$(git symbolic-ref --short -q HEAD || echo detached)
slug=$(printf %s "$slug" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9\n' '-' | cut -c1-40)
# Two worktrees on the same branch name (or both detached) must not sweep each other's branch.
slug=$slug-$(printf '%06x' $(($(pwd -P | cksum | cut -d' ' -f1) % 16777216)))
tmp=$(mktemp)
pushed=0 id='' done_=0 branch=''
repo=${repo:-}
# shellcheck disable=SC2329 # runs through the EXIT trap
cleanup() {
  rm -f "$tmp"
  if [ -n "$id" ] && [ "$done_" = 0 ]; then gh run cancel "$id" -R "$repo" >/dev/null 2>&1 || true; fi
  if [ "$pushed" = 1 ]; then git push -q "$remote" --delete "$branch" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

# Tracked changes only: the private index starts as a copy of the real one (staged new files
# count) and `add -u` takes the edits and deletions of tracked files. An untracked file may be a
# stray secret and this branch is public, so none is ever pushed; the ones left out are listed.
cp "$(git rev-parse --git-path index)" "$tmp" 2>/dev/null || GIT_INDEX_FILE=$tmp git read-tree HEAD
GIT_INDEX_FILE=$tmp git add -u
if [ -n "$usage_script" ]; then
  [ -f "$usage_script" ] && [ ! -L "$usage_script" ] || { note "USAGE script not found (or a symlink): $usage_script"; exit 2; }
  GIT_INDEX_FILE=$tmp git add -- "$usage_script" || { note "cannot add $usage_script (ignored by git?)"; exit 2; }
fi
untracked=$(git ls-files --others --exclude-standard | grep -vxF -- "${usage_script:-/}" || true)
if [ -n "$untracked" ]; then
  note "untracked files are NOT in the checked state (git add them to include them):"
  printf '  %s\n' "$untracked" | head -n 20 >&2
  # affected-pkgs.sh picks packages from the working tree, untracked files included: a new
  # package that is not pushed would be skipped and the check would come back green untested.
  if [ -z "$usage_script" ] && printf '%s\n' "$untracked" | grep -qE '^(cmd|internal)/'; then
    note "untracked files under cmd/ or internal/: git add the new files first (a green check would not cover them)"
    exit 2
  fi
fi

# The packages of the Windows leg: what the train gate's leg runs (affected-pkgs.sh --code) over the
# paths `make check` selects its packages from. Two steps, each status checked: a pipe into the
# list would hide a failure as an empty list, and a check that tests nothing must not pass.
web=false
if [ -n "$usage_script" ]; then
  # The script alone: no package, no Windows leg, no browser leg.
  pkgs='' winpkgs='' e2e=false
  note "usage: $usage_script runs alone (no package check)"
elif [ -z "$win_given" ]; then
  changed=$("$here/affected-pkgs.sh" --changed) || { note "cannot compute the changed paths (see above): not running a check that would test nothing"; exit 1; }
  # The browser leg: the pre-check's rule (scripts/ready-check-plan.sh, `web`), kept equal by a test.
  if printf '%s\n' "$changed" | grep -qE '^(web|internal/webui)/'; then web=true; fi
  winpkgs=$(printf '%s\n' "$changed" | "$here/affected-pkgs.sh" --code) || { note "cannot compute the Windows packages (see above)"; exit 1; }
  winpkgs=${winpkgs//$'\n'/ }
  check_list "$winpkgs"
fi
# Every run says what the Windows leg will test: a skipped leg is not a silent one.
nwin=0
for _ in $winpkgs; do nwin=$((nwin + 1)); done
if [ "$nwin" = 0 ]; then note "no Windows leg: no Go code changed"; else note "Windows leg: $nwin package(s): $winpkgs"; fi
[ "$web" = false ] || note "browser leg: the frontend or its bundle changed"

tree=$(GIT_INDEX_FILE=$tmp git write-tree)
if [ "$tree" = "$(git rev-parse 'HEAD^{tree}')" ]; then
  sha=$(git rev-parse HEAD)
else
  sha=$(GIT_AUTHOR_NAME=check GIT_AUTHOR_EMAIL=check@example.com GIT_COMMITTER_NAME=check GIT_COMMITTER_EMAIL=check@example.com \
    git -c commit.gpgsign=false commit-tree "$tree" -p HEAD -m "check: $slug worktree state")
fi
branch=check/$slug-${sha:0:12}

# The Linux test shards, as many as the pre-check would use for these packages (ready-check-plan.sh);
# the job is skipped when there is no package.
# shellcheck disable=SC2086  # the packages are a word list on purpose
nlin=$("$here/ready-check-plan.sh" --count $pkgs) || nlin=4
lin_shards=[$(seq 0 $((nlin - 1)) | paste -sd, -)]

if [ -n "$dry" ]; then
  note "dry run: would push $sha to $remote $branch and dispatch hosted-check.yml (pkgs='$pkgs' linux_shards=$lin_shards win_pkgs='$winpkgs' usage='$usage_script' timeout=${tmin:-30} e2e=$e2e web=$web)"
  exit 0
fi

# 4. Sweep the previous states of this worktree, left by a killed run (best effort).
while read -r _ ref; do
  b=${ref#refs/heads/}
  [[ "$b" =~ ^check/$slug-[0-9a-f]{12}$ ]] && [ "$b" != "$branch" ] || continue
  git push -q "$remote" --delete "$b" >/dev/null 2>&1 || true
done < <(git ls-remote --heads "$remote" "refs/heads/check/$slug-*" 2>/dev/null || true)

# 5. Push.
pushed=1 # set before the push: a push that fails half-way is deleted too
# A transport error (TLS timeout, dropped connection, 5xx) is tried again, HOSTED_CHECK_PUSH_TRIES times
# with a doubling pause; anything else (a refusal) is an answer. The force push is idempotent.
push_re='error connecting|Could not resolve|Failed to connect|Connection (timed out|reset|refused|closed)|Operation timed out|TLS|SSL|GnuTLS|RPC failed|remote end hung up|early EOF|unexpected disconnect|HTTP 5[0-9][0-9]|returned error: 5[0-9][0-9]|i/o timeout'
push_n=1 push_wait=${HOSTED_CHECK_PUSH_WAIT:-5}
while ! out=$(git push -q --force "$remote" "$sha:refs/heads/$branch" 2>&1); do
  if [ "$push_n" -ge "${HOSTED_CHECK_PUSH_TRIES:-3}" ] || ! grep -qiE "$push_re" <<<"$out"; then
    pushed=0
    unavailable "the push of $branch failed (write access needed): $out"
  fi
  note "the push of $branch hit a network error: trying again ($push_n/${HOSTED_CHECK_PUSH_TRIES:-3} done, in ${push_wait}s)"
  sleep "$push_wait"
  push_n=$((push_n + 1)) push_wait=$((push_wait * 2))
done

# gh_ro <gh args>: a read-only gh call retried HOSTED_CHECK_GH_TRIES times, HOSTED_CHECK_GH_WAIT
# seconds apart, so a flaky network does not end the check. Exhausted core quota is not retried
# (the poll waits for the reset itself). Prints the output of the first success.
gh_ro() {
  local tries=${HOSTED_CHECK_GH_TRIES:-4} i=1 out rl rem wait=${HOSTED_CHECK_GH_WAIT:-15}
  while :; do
    if out=$(gh "$@" 2>/dev/null); then printf '%s\n' "$out"; return 0; fi
    [ "$i" -lt "$tries" ] || return 1
    rl=$(gh api rate_limit --jq '.resources.core.remaining' 2>/dev/null) || rl=
    read -r rem <<<"$rl"
    if [[ "$rem" =~ ^[0-9]+$ ]] && [ "$rem" -le "${HOSTED_CHECK_RATE_FLOOR:-0}" ]; then return 1; fi
    sleep "$wait"
    i=$((i + 1)) wait=$((wait * 2))
  done
}

# 6. Dispatch. Run ids only grow: the run to follow is the first one newer than the newest
# that already exists on this branch (an earlier check of the same state left a finished run).
list_runs() {
  gh_ro run list -R "$repo" --workflow hosted-check.yml --branch "$branch" --event workflow_dispatch --commit "$sha" \
    --json databaseId --jq '.[].databaseId'
}
# Capture first: a failed list must be 75, not "no run yet" (which would reopen the stale-run case).
existing=$(list_runs 2>/dev/null) || unavailable "cannot list the runs of $branch"
before=$(printf '%s\n' "$existing" | sort -n | tail -n 1)
before=${before:-0}
# The Windows shards: the pre-check's count, or 8 with internal/mcpserver (ready-check-plan.sh).
# shellcheck disable=SC2086  # the packages are a word list on purpose
nshard=$("$here/ready-check-plan.sh" --count-windows $winpkgs) || nshard=8
shards=[$(seq 0 $((nshard - 1)) | paste -sd, -)]
gh workflow run hosted-check.yml -R "$repo" --ref "$branch" -f pkgs="$pkgs" -f win_pkgs="$winpkgs" -f e2e="$e2e" -f win_shards="$shards" -f shards="$lin_shards" \
  -f usage="$usage_script" -f timeout="${tmin:-30}" -f web="$web" >/dev/null ||
  unavailable "cannot dispatch hosted-check.yml on $branch (is it on the default branch?)"

# 7. Find the run.
for _ in $(seq 1 "${HOSTED_CHECK_DISPATCH_TRIES:-30}"); do
  # single try: this loop is its own retry (HOSTED_CHECK_DISPATCH_TRIES)
  id=$(HOSTED_CHECK_GH_TRIES=1 list_runs 2>/dev/null | sort -n | awk -v b="$before" '$1 > b { print; exit }' || true)
  [ -z "$id" ] || break
  sleep "${HOSTED_CHECK_DISPATCH_POLL:-5}"
done
[ -n "$id" ] || unavailable "the dispatched run of $branch did not appear"
note "run $id on $branch"

# 8. Wait. Back-off: the interval doubles up to poll_max, and the ceiling is elapsed time. The
# elapsed time is the larger of the wall clock and the sum of the naps (a stubbed sleep in tests).
# A raised job timeout lifts the default ceiling above it (plus the queue and the polls' slack).
timeout=${HOSTED_CHECK_TIMEOUT:-$(( ${tmin:-30} * 60 + 600 > 3600 ? ${tmin:-30} * 60 + 600 : 3600 ))}
last='' fails=0 concl='' jobs='' slept=0 interval=$poll start=$SECONDS
nap() { sleep "$1"; slept=$((slept + $1)); }
elapsed() { local e=$((SECONDS - start)); [ "$slept" -le "$e" ] || e=$slept; echo "$e"; }
# Core quota exhausted: print the seconds to wait for its reset (capped at the time left), else nothing.
# `gh api rate_limit` does not count against the quota.
quota_wait() {
  local rl rem reset w left
  rl=$(gh api rate_limit --jq '.resources.core | "\(.remaining) \(.reset)"' 2>/dev/null) || return 0
  read -r rem reset <<<"$rl"
  [[ "$rem" =~ ^[0-9]+$ && "$reset" =~ ^[0-9]+$ ]] || return 0
  [ "$rem" -le "${HOSTED_CHECK_RATE_FLOOR:-0}" ] || return 0
  w=$((reset - $(date +%s) + 1)); [ "$w" -ge 1 ] || w=1
  left=$((timeout - $(elapsed))); [ "$w" -le "$left" ] || w=$left
  [ "$w" -ge 1 ] || w=1
  echo "$w"
}
while [ "$(elapsed)" -lt "$timeout" ]; do
  if v=$(gh_ro run view "$id" -R "$repo" --json status,conclusion,jobs \
    --jq '.status + " " + .conclusion + " " + ([.jobs[]? | .name + "=" + .conclusion] | join(","))'); then
    fails=0
    status=${v%% *}
    if [ "$status" != "$last" ]; then
      note "$status ($((SECONDS / 60))m$(printf %02d $((SECONDS % 60)))s)"
      last=$status
    fi
    if [ "$status" = completed ]; then
      done_=1
      # "<conclusion> <job>=<conclusion>,...": the legs come from the same poll as the verdict.
      rest=${v#* } concl=${rest%% *} jobs=
      case "$rest" in *\ *) jobs=${rest#* } ;; esac
      break
    fi
  elif w=$(quota_wait) && [ -n "$w" ]; then
    note "GitHub API quota exhausted: waiting ${w}s for its reset"
    nap "$w"
    continue
  else
    fails=$((fails + 1))
    [ "$fails" -lt 3 ] || unavailable "lost GitHub while waiting for run $id (cancelled if reachable, else it expires)"
  fi
  nap "$interval"
  interval=$((interval * 2)); [ "$interval" -le "$poll_max" ] || interval=$poll_max
done
if [ "$done_" = 0 ]; then
  note "run $id still running after the ceiling: cancelling"
  exit 1
fi

# 9. Verdict.
# The usage script's own lines, whatever the verdict: its [PASS]/[FAIL] results and the exit code the job
# printed (the log of a green run is not fetched otherwise).
# Best effort, also for a cancelled run (it never changes the verdict).
if [ -n "$usage_script" ]; then
  ulog=$(gh_ro run view "$id" -R "$repo" --log) || ulog=
  [ -n "$ulog" ] || note "the log of run $id could not be read (gh run view --log failed)"
  printf '%s\n' "$ulog" | awk -F'\t' '$1 == "usage" { print $3 }' | grep -E '\[(PASS|FAIL)\]|usage: exit [0-9]+' || true
fi
case "$concl" in
  success) echo "check: OK (hosted-check run $id)"; exit 0 ;;
  cancelled)
    # A job cancelled by its timeout-minutes ran for that long; a cancel by hand or by a newer
    # check of the branch ended it sooner. Each cancelled job is compared with its own limit:
    # check and usage CHECK_TIMEOUT (30), browser 30, a Windows shard 60, the collector 5.
    # shellcheck disable=SC2016 # $l and $r are jq variables
    hit=$(gh_ro run view "$id" -R "$repo" --json jobs --jq '[.jobs[]? | select(.conclusion == "cancelled" and (.startedAt // "") != "" and (.completedAt // "") != "")
      | ((if (.name | startswith("windows (")) then 60 elif .name == "windows" then 5 elif .name == "browser" then 30 else '"${tmin:-30}"' end) as $l
        | (((.completedAt | fromdateiso8601) - (.startedAt | fromdateiso8601)) / 60 | floor) as $r
        | select($r >= $l - 1) | "\($r) \($l) \(.name)")] | first // ""') || hit=
    if [ -n "$hit" ]; then
      read -r ran lim jobname <<<"$hit"
      note "run $id: timeout (job $jobname stopped at its limit after $ran min of $lim; CHECK_TIMEOUT / make TIMEOUT=<min> raises check and usage, at most 120)"
    else
      note "run $id was cancelled (a newer check of the same branch supersedes it, or it was cancelled by hand)"
    fi
    exit 1 ;;
  *)
    tail_n=${HOSTED_CHECK_TAIL:-150}
    log=$(gh_ro run view "$id" -R "$repo" --log-failed) || note "the failed log of run $id could not be read (gh run view --log-failed failed)"
    red='' shown=0
    # A failed log line is "<job>\t<step>\t<text>": each red leg gets its own excerpt.
    IFS=, read -r -a legs <<<"$jobs"
    for leg in ${legs[@]+"${legs[@]}"}; do
      name=${leg%%=*} c=${leg#*=}
      case "$c" in success | skipped | '') continue ;; esac
      case "$name" in check) label=Linux ;; "test ("*) label="Linux $name" ;; usage) label=Usage ;; windows) label=Windows ;; browser) label=Browser ;; *) label=$name ;; esac
      red=${red:+$red, }$label
      excerpt=$(printf '%s\n' "$log" | awk -F'\t' -v j="$name" '$1 == j' | tail -n "$tail_n")
      note "--- $label leg ($name): $c"
      if [ -n "$excerpt" ]; then printf '%s\n' "$excerpt" >&2; shown=1; fi
    done
    [ "$shown" = 1 ] || printf '%s\n' "$log" | tail -n "$tail_n" >&2
    note "run $id: $concl${red:+ (red: $red)}"
    exit 1
    ;;
esac
