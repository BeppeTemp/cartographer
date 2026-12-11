#!/usr/bin/env bash
# signoff.sh — a maintainer's `make gate` + `git push`, with an attestation.
#
#   make signoff            run the gate on this branch, push it, attest the pushed sha
#
# For a maintainer (ADMIN, MAINTAIN or WRITE on the upstream repository): CI does
# not repeat the gate on a maintainer's PR, its `gate` check passes iff a `signoff`
# commit status of a maintainer exists on the head sha, and this script posts it.
# A contributor just pushes the branch and opens the PR: CI tests it.
#
# In order: refuse (an unknown gate mode, detached HEAD, main, a dirty tree, a contributor)
# -> hosted (the default): push, dispatch ci.yml on the branch and wait for every job of
# HOSTED_JOBS (step 4b) -> post the status. On the build host instead: run the
# targets (make -k: all of them, even after one fails) -> retry once the packages of the
# Go tests a red run names, when nothing else failed (step 4c) -> check HEAD did not move -> push
# (explicit remote and refspec) -> post the status -> re-run a failed ci.yml run of
# that sha. Any failure before the push changes nothing on the remote; any failure
# before the POST posts nothing.
#
#   SIGNOFF_GATE  where the gate runs (D2293): `hosted`, the default
#                 (also when unset or empty), or `host`. hosted: no make here or on a build
#                 host, the gate is ci.yml run on GitHub (step 4b): every job of HOSTED_JOBS,
#                 Linux, Windows and macOS, in parallel (D2040); SIGNOFF_MAKE and
#                 SIGNOFF_WINDOWS are not used, and a notice says so when one is set (never
#                 its value: it may name a private wrapper). host: the targets run through
#                 SIGNOFF_MAKE and SIGNOFF_WINDOWS below. Any other value, and host with
#                 SIGNOFF_HOSTED set, are refused before anything runs. The first line on
#                 stderr names the mode, `signoff: gate: <mode>`, and the status description
#                 starts with it (`gate=hosted run=<id> ...`, `gate=host <platform> ...`,
#                 steps 4b and 7), which scripts/land.sh copies into the train PR.
#                 `signoff.sh --hosted-jobs` prints HOSTED_JOBS and exits.
#   SIGNOFF_HOSTED  non-empty: the same as SIGNOFF_GATE=hosted (older setups).
#   SIGNOFF_PUSH_WAIT (5 s)  the pause before the second try of the push, doubled before the third; only a
#                 network error is tried again.
#   SIGNOFF_LOG_TRIES (5)  the reads of a failed hosted job's log, SIGNOFF_POLL apart, while it is empty.
#   SIGNOFF_RERUN  hosted: the id of a ci.yml run of this sha whose red the lander gates again. Its failed
#                 and cancelled jobs are rerun (`gh run rerun --failed`) and the verdict is the new
#                 attempt's, the legs that were green kept; a run of another sha, or a rerun GitHub
#                 refuses, dispatches a whole new run as without it.
#   SIGNOFF_BEFORE_FILE  hosted, set by the lander: `<branch> <sha> <newest run id before the dispatch>`, written
#                 only when a dispatch failed on transport or was killed (it may have created a run
#                 unseen) and removed in every other outcome; the next gate of that branch and sha
#                 adopts a run newer than the id instead of dispatching a second one.
#   SIGNOFF_ADOPT  hosted, set by the lander for a train a lander that stopped left on origin: nothing is
#                 dispatched, the newest ci.yml run of this branch and sha is the gate (followed while
#                 it runs, its verdict read as a dispatched run's is); no such run is a refusal.
#   LAND_INFRA_TRIES (3)  LAND_INFRA_WAIT (120 s)  the tries of a gh read, and of the status POST, that
#                 failed on a transport error (gh_net: the connection, or a 5xx; never a 4xx, whose
#                 answer is definite), and the wait between two. The dispatch and a rerun are never
#                 tried again: a second one would duplicate the run.
#   SIGNOFF_MAKE  with SIGNOFF_GATE=host, the command that runs make targets, split on whitespace (default
#                 `make`). A command that takes make's arguments and runs them on
#                 another machine from the same tree (for instance a wrapper that
#                 syncs the clean tree to a build host and runs make there); it
#                 must exit with make's code (2 for failed targets, which alone are
#                 retried: step 4c), and exit 75 (EX_TEMPFAIL) when the machine is
#                 unavailable: the gate then runs in CI instead (step 4b). Any other
#                 exit (255 when ssh or rsync dropped) is the wrapper's, not a test's:
#                 the signoff ends with `the build host failed (exit N) before the gate
#                 finished` and the lander gates the train again, no flake (step 4d); so
#                 does a 75 from a targeted retry or the deferred web-perf, which run after
#                 the gate started: CI cannot take over mid-gate. It
#                 gets plain words: `-k` and the targets, `test-rerun RERUN_PKGS=<a,b>`.
#                 The first call, `signoff-platform`, goes through the same rule: only
#                 126 and 127 (the wrapper is missing or not executable) are a
#                 configuration error, "check SIGNOFF_MAKE".
#
# Exits: 0 signed off; 1 refused or red (a `failed (exit N): nothing pushed` line);
# 69 (EX_UNAVAILABLE) the wrapper failed in the middle of the gate, or no hosted runner was
# acquired for a job of the hosted run (`the hosted runners failed (exit 0) ...`), or the dispatch of
# ci.yml (or the listing of its runs) failed on transport or was cut by the gh timeout, no test failed. The code
# is the signal scripts/land.sh reads: the log carries the change's own test output, so a
# line in it proves nothing. It is not 75 (EX_TEMPFAIL), which only SIGNOFF_MAKE and
# SIGNOFF_WINDOWS use, to say "the machine is unavailable, run the gate in CI": here the
# machine broke mid-gate, and the answer is to gate the same tree again. No make, go, ssh
# (255) or signal (128+n) exit is 69, and every command of this script is checked or ends in die.
#   SIGNOFF_WINDOWS with SIGNOFF_GATE=host, a command that runs its arguments natively on Windows from the
#                 same tree (empty: no Windows leg). It gets scripts/test-shard.sh, every
#                 shard at once (SIGNOFF_WINDOWS_SHARDS, default 4), over the packages a
#                 code change of the branch can break (scripts/affected-pkgs.sh --code:
#                 a change of documents or scripts has no Windows leg), in parallel with
#                 the targets, and the same script over the import paths of the named
#                 tests' packages for the retry and the probe, so the quarantined tests
#                 (test/quarantine.tsv) are out of those too; a failure (exit 1, the
#                 shards') fails the signoff, an exit 75 is reported and skipped
#                 (test-windows on main stays the net), any other exit is the wrapper's:
#                 `the Windows machine failed (exit N) before the gate finished` (step 4d).
#   SIGNOFF_PROBE_FILE  the lander's file for the probe of a confirmed failure, with a token
#                 on file descriptor 3 (`3<<<"$token"`): the file gets `<token> <words>` when the
#                 run ends, the words of the `signoff: probe:` line (step 4c), and an empty line
#                 when nothing was confirmed; no token, nothing written. Both are taken before
#                 any command runs: the variable is unset and descriptor 3 closed, so no target
#                 sees the path or the token (scripts/land.sh probe_of accepts nothing without it).
#   SIGNOFF_ONLY  hosted, set by the lander for a prefix gate of a bisection: space-separated job names
#                 (the name of a red job without its leg, `test`, `test-windows`, `web`...; [a-z0-9 -]
#                 only, and only the jobs of LEG_JOBS: anything else is refused) passed to ci.yml as its `only` input. Only those jobs
#                 run and the verdict waits for them alone; the other legs are the full gate's. Every
#                 hosted dispatch also sets the `full` input to false (no forge, no upgrade-e2e).
#                 A partial gate is green for those jobs alone: exit 0 for the lander, no `signoff`
#                 status posted, and ci.yml's `gate` fails on it (the hosted-gate-partial-runs decision: never a verdict on the tree).
#   SIGNOFF_RED_FILE  hosted, set by the lander: a red run writes there, one per line, the names (without
#                 their leg) of the jobs the run's API data says failed or timed out: the names
#                 for SIGNOFF_ONLY, never read from any output of the change under test.
#
# Plain bash 3.2 (the macOS default): no associative arrays, no GNU-only flags.
set -euo pipefail

# The lander's out-of-band channel for the probe (SIGNOFF_PROBE_FILE and file descriptor 3,
# scripts/land.sh): the path of a file this run fills, once, with `<token> <words>` (the words of
# its `signoff: probe:` line), the token being the line read from descriptor 3. The lander accepts
# the file only with its token, which a test on its machine cannot know: it is in no environment,
# no argv and no log, and descriptor 3 is closed here, before any command of this script runs.
# The path is read into a plain variable and removed from the environment too, so no child (make,
# the tests under test) inherits it; the file is written by the exit trap of step 4, after every
# target is done, so what a test wrote there is gone. Without a token, nothing is written.
probe_file=${SIGNOFF_PROBE_FILE:-} probe_token= probe_words=
unset SIGNOFF_PROBE_FILE
# The hosted gate's partial run and the file for its red jobs (hosted() below): read into plain
# variables and unset, as the probe file is. A SIGNOFF_ONLY with anything outside [a-z0-9 -] is refused.
only=${SIGNOFF_ONLY:-} red_file=${SIGNOFF_RED_FILE:-}
unset SIGNOFF_ONLY SIGNOFF_RED_FILE
case "$only" in *[!a-z0-9\ -]*) echo "signoff: SIGNOFF_ONLY holds a character outside [a-z0-9 -]: refused" >&2; exit 2 ;; esac
if [ -n "$probe_file" ]; then read -r -u 3 probe_token 2>/dev/null || probe_token=; fi
exec 3<&-
write_probe() {
  [ -n "$probe_file" ] && [ -n "$probe_token" ] || return 0
  if [ -n "$probe_words" ]; then printf '%s %s\n' "$probe_token" "$probe_words"; else echo; fi 2>/dev/null >"$probe_file" || true
}

# The targets a signoff runs; `web-gate` is added when the diff needs it. Only
# test-install stays post-merge (it runs on push to main); a broken e2e scenario must
# never land (D1750, #1743).
TARGETS="gate smoke-http smoke e2e"
WEB_TARGET="web-gate"
# The jobs of ci.yml a gate in CI (step 4b) waits for: the required `gate` (test, which runs
# the targets above, and the web legs) and every leg `main-status` watches on main, so a
# change signed off in CI is the change main's CI would pass, Windows and macOS included
# (D2040). forge and upgrade-e2e run on a manual run only, never on main.
HOSTED_JOBS="gate test-windows web demo-edge docker helm test-macos test-linux-nosystemd"
# The jobs of ci.yml the `only` input can name: the test legs (HOSTED_JOBS without the `gate` aggregator),
# the set of ci.yml's `only` clauses (TestSignoffLegJobsAreTheOnlyClausesOfCI pins both). `changes`,
# `same-tree` and `gate` are not legs: naming one would skip every real leg and leave a green run that
# tested nothing. SIGNOFF_ONLY and SIGNOFF_RED_FILE hold these names only.
LEG_JOBS="test test-windows web demo-edge docker helm test-macos test-linux-nosystemd"
# A partial gate (SIGNOFF_ONLY) is a verdict on the legs it ran, never on the tree: it posts no
# `signoff` status, and ci.yml's `gate` job fails on a partial run (scripts/ci-gate.sh).
for w in $only; do
  case " $LEG_JOBS " in *" $w "*) ;; *) echo "signoff: SIGNOFF_ONLY names $w, which is no leg of ci.yml (one of: $LEG_JOBS): refused" >&2; exit 2 ;; esac
done

die() { echo "signoff: $*" >&2; exit 1; }

# Every gh call is bounded (LAND_GH_TIMEOUT), as the lander's are.
here=$(cd "$(dirname "$0")" && pwd)
. "$here/bounded.sh"
gh() { bounded gh "$@"; }

# gh_net <gh arguments>: a gh call tried again, up to LAND_INFRA_TRIES times LAND_INFRA_WAIT apart,
# only when it failed on a transport error: gh could not connect, or GitHub answered 5xx. Any other
# failure (a 4xx, a refusal) is an answer and is returned at once. For reads and for the status POST
# (posting the same status twice changes nothing); never for a dispatch or a rerun. The output of the
# last try is printed, its stderr too: a green gate lost its status to one dropped connection (#2438).
transport_re='error connecting|dial tcp|no such host|network is unreachable|connection (reset|refused)|i/o timeout|TLS handshake timeout|context deadline exceeded|unexpected EOF|HTTP 5[0-9][0-9]'
gh_net() {
  local n=1 max=${LAND_INFRA_TRIES:-3} out err rc
  err=$(mktemp "${TMPDIR:-/tmp}/signoff-gh.XXXXXX")
  while :; do
    rc=0; out=$(gh "$@" 2>"$err") || rc=$?
    if [ "$rc" = 0 ] || [ "$n" -ge "$max" ] || ! grep -iE "$transport_re" "$err" >/dev/null; then break; fi
    echo "signoff: GitHub did not answer (gh $1 ${2:-}): trying again ($n/$max done, in ${LAND_INFRA_WAIT:-120} s)" >&2
    n=$((n + 1))
    sleep "${LAND_INFRA_WAIT:-120}"
  done
  [ -z "$out" ] || printf '%s\n' "$out"
  cat "$err" >&2
  rm -f "$err"
  return "$rc"
}

# What a failed `git push` says when the network, not GitHub's answer, failed (the one retried by push()).
git_transport_re='error connecting|Could not resolve|Failed to connect|Connection (timed out|reset|refused|closed)|Operation timed out|TLS|SSL|GnuTLS|RPC failed|remote end hung up|early EOF|unexpected disconnect|HTTP 5[0-9][0-9]|returned error: 5[0-9][0-9]|i/o timeout'

# signoff.sh --hosted-jobs: the jobs a hosted gate waits for (the lander logs their count).
if [ "${1:-}" = --hosted-jobs ]; then echo "$HOSTED_JOBS"; exit 0; fi

cd "$(git rev-parse --show-toplevel)"


# signoff.sh --probe <linux|windows> <packages> <race packages> (comma-separated, `-` for
# none): the lander's bisection step (scripts/land.sh, D1878). It runs, on this
# tree, only the command the targeted retry below ran when it confirmed a red run (its
# `signoff: probe:` line): no refusal, no push, no status. Exit 0 green, 75 the machine is
# unavailable, the platform's own failure code red (make's 2 on linux, the shards' 1 on
# windows): any other exit (ssh's 255, a signal, a missing wrapper) is the wrapper's, not the
# tests', and is reported as 75 too: the lander then bisects with full gates, whose infra
# handling is aware of a lost host, instead of rejecting a change no test condemned.
if [ "${1:-}" = --probe ]; then
  plat=${2:?--probe <linux|windows> <packages> <race packages>} p0=${3:--} p1=${4:--}
  [ "$p0" != - ] || p0=
  [ "$p1" != - ] || p1=
  read -r -a mk <<<"${SIGNOFF_MAKE:-make}"
  rc=0 own=2
  # shellcheck disable=SC2086  # the package lists are word lists on purpose
  if [ "$plat" = windows ]; then
    own=1
    read -r -a wmk <<<"${SIGNOFF_WINDOWS:?the probe of a Windows failure needs SIGNOFF_WINDOWS}"
    [ -z "$p0" ] || "${wmk[@]}" bash scripts/test-shard.sh "${SIGNOFF_WINDOWS_SHARDS:-4}" all ${p0//,/ } || rc=$?
  else
    [ -z "$p0" ] || "${mk[@]}" test-rerun RERUN_PKGS="$p0" || rc=$?
    [ "$rc" != 0 ] || [ -z "$p1" ] || "${mk[@]}" test-rerun RERUN_PKGS="$p1" RERUN_RACE=1 || rc=$?
  fi
  case "$rc" in 0 | 75 | "$own") ;; *) echo "signoff: the probe's machine failed (exit $rc): not a verdict" >&2; rc=75 ;; esac
  exit "$rc"
fi

# 0. The gate mode, decided once, before any gh or make call (D2293):
# hosted unless SIGNOFF_GATE=host asks for the build host. A refusal here ran, pushed and
# posted nothing. In hosted mode the build host's variables are dropped, so step 3 computes no
# Windows leg and no child sees them; the notice never prints their value.
gate_mode=${SIGNOFF_GATE:-}
case "$gate_mode" in
  "") gate_mode=hosted ;;
  hosted | host) ;;
  *) die "SIGNOFF_GATE is hosted or host: $gate_mode" ;;
esac
if [ "$gate_mode" = host ] && [ -n "${SIGNOFF_HOSTED:-}" ]; then
  die "SIGNOFF_GATE=host and SIGNOFF_HOSTED contradict each other"
fi
echo "signoff: gate: $gate_mode" >&2
if [ "$gate_mode" = hosted ]; then
  if [ -n "${SIGNOFF_MAKE:-}" ] || [ -n "${SIGNOFF_WINDOWS:-}" ]; then
    echo "signoff: the gate is hosted: SIGNOFF_MAKE and SIGNOFF_WINDOWS are not used (SIGNOFF_GATE=host runs the gate on the build host)" >&2
  fi
  unset SIGNOFF_MAKE SIGNOFF_WINDOWS
fi

# 1. Refusals.
branch=$(git symbolic-ref --short -q HEAD || true)
[ -n "$branch" ] || die "HEAD is detached: check out the branch to sign off"
[ "$branch" != main ] || die "on main: signoff is for a feature branch (git switch -c feat/<slug>)"
dirty=$(git status --porcelain)
if [ -n "$dirty" ]; then
  echo "signoff: the tree is not clean; the tested tree must be HEAD:" >&2
  printf '%s\n' "$dirty" >&2
  exit 1
fi

# 2. Role: the viewer permission on the repository the PR targets.
"$here/upstream-repo.sh" --require-remote >/dev/null || die "cannot tell the upstream repository"
slug=$("$here/upstream-repo.sh")
perm=$(gh_net repo view "$slug" --json viewerPermission --jq .viewerPermission 2>/dev/null || echo UNKNOWN)
case "$perm" in
  ADMIN|MAINTAIN|WRITE) ;;
  *) die "permission on $slug is $perm: a contributor just pushes the branch and opens the PR, and CI tests it" ;;
esac

# 3. Base and web decision. The web path list has one source, ci-filters.sh.
remote=origin
git remote get-url upstream >/dev/null 2>&1 && remote=upstream
git fetch -q "$remote" main || die "cannot fetch $remote main (the merge-base must be current)"
web=$(git diff --name-only "$remote"/main...HEAD | "$here/ci-filters.sh" "$branch" | sed -n 's/^web=//p')
targets=$TARGETS
[ "$web" != true ] || targets="$targets $WEB_TARGET"
# The wall-clock budget of the web tests must not share the machine with the Windows
# leg (#1744): web-gate leaves it out and it runs after that leg has finished (step 4).
defer=
[ "$web" != true ] || [ -z "${SIGNOFF_WINDOWS:-}" ] || defer="SIGNOFF_DEFER_PERF=1"
win_pkgs=
if [ -n "${SIGNOFF_WINDOWS:-}" ]; then
  # Two steps, each status checked: a pipe into tr would hide a failure as an empty list.
  win_paths=$(git diff --name-only "$remote"/main...HEAD) || die "cannot list the changed paths against $remote/main"
  win_pkgs=$(printf '%s\n' "$win_paths" | "$here/affected-pkgs.sh" --code) || die "cannot compute the packages of the Windows leg"
  win_pkgs=$(printf '%s' "$win_pkgs" | tr '\n' ' ')
fi
win_pkgs=${win_pkgs% }
sha=$(git rev-parse HEAD)

push() { # explicit remote and refspec: a worktree branch tracks upstream/main, and a
  # bare `git push` would follow push.default=upstream to main.
  # Quiet, its output only on failure: GitHub's "Create a pull request" hint is noise here.
  # A transport error is tried again, three times with a doubling pause (SIGNOFF_PUSH_WAIT, 5 s: the
  # first). A refusal, or a stale lease, is an answer and fails at once.
  local out n=1 wait=${SIGNOFF_PUSH_WAIT:-5}
  while ! out=$(git push -q --force-with-lease -u origin "$branch:$branch" 2>&1); do
    if [ "$n" -ge 3 ] || ! grep -qiE "$git_transport_re" <<<"$out"; then
      # A first try that reached the remote and lost the reply leaves the lease stale: the remote holding
      # this very sha after a retry is the push done.
      if [ "$n" -gt 1 ] && [ "$(git ls-remote origin "refs/heads/$branch" 2>/dev/null | cut -f1)" = "$sha" ]; then break; fi
      die "the push failed: nothing posted: $out"
    fi
    echo "signoff: the push hit a network error: trying again ($n/3 done, in ${wait} s)" >&2
    sleep "$wait"
    n=$((n + 1)) wait=$((wait * 2))
  done
}
post() { # $1 = the status description
  if ! gh_net api -X POST "repos/$slug/statuses/$sha" -f state=success -f context=signoff \
    -f description="${1:0:140}" >/dev/null; then
    die "the branch is pushed but the status is not posted: run make signoff again (a 422 about the commit means $sha is not on $slug yet: open the PR, then run it again)"
  fi
}
still_head() {
  [ "$(git rev-parse HEAD)" = "$sha" ] && [ "$(git symbolic-ref --short -q HEAD || true)" = "$branch" ] ||
    die "HEAD moved during the run: the new commit was not signed off, run it again"
}
# 4b. The hosted gate (the default), or the machine of SIGNOFF_MAKE is unavailable: push,
# dispatch ci.yml on the branch and post the status only when every job of HOSTED_JOBS is green.
# The description starts with the mode, `gate=hosted`, and `fallback=host-unavailable` when the
# build host was asked for: the 140-character cut can only lose its tail (` - make <targets>`).
hosted() { # $1 = why the gate runs in CI, $2 = `fallback` when the build host was asked for
  echo "signoff: $1: ci.yml runs the gate, every job of: $HOSTED_JOBS" >&2
  still_head
  push
  local t0 id= v= i existing before run fb= jobs att lrc saved sb ss sbf derr drc dtxt
  [ "${2:-}" != fallback ] || fb=" fallback=host-unavailable"
  read -r -a jobs <<<"$HOSTED_JOBS"
  t0=$(date +%s)
  # Run ids only grow, and no clock is involved (createdAt is GitHub's, this host's may skew):
  # the run to follow is the first one newer than the newest that already exists for this
  # branch and sha. A retried signoff left a finished run there, whose verdict is not this
  # attempt's (same approach as scripts/hosted-check.sh).
  list_runs() {
    gh_net run list -R "$slug" --workflow ci.yml --branch "$branch" --event workflow_dispatch --commit "$sha" \
      --json databaseId --jq '.[].databaseId'
  }
  # A listing killed by bounded (124) is a dead connection, not a refusal: exit 69.
  list_die() { [ "$1" != 124 ] || host_die "the listing of the ci.yml runs of $branch" "$1"; die "cannot list the ci.yml runs of $branch: nothing posted"; }
  # The second path (SIGNOFF_RERUN): the same run, its failed jobs again. A run id keeps across
  # attempts, so the run to follow is that one once its attempt number has grown: until then its
  # jobs are the red attempt's.
  if [ -n "${SIGNOFF_ADOPT:-}" ]; then
    # The third path (SIGNOFF_ADOPT): a run of this very sha exists, dispatched by a lander that
    # stopped before it read the verdict or posted the status. The sha is the tree and its base, so
    # that run is this gate: it is followed and judged below as a dispatched one, never dispatched again.
    lrc=0; existing=$(list_runs 2>/dev/null) || lrc=$?
    [ "$lrc" = 0 ] || list_die "$lrc"
    id=$(printf '%s\n' "$existing" | sort -n | tail -n 1)
    [ -n "$id" ] || die "no ci.yml run of $sha on $branch to adopt: nothing posted"
    echo "signoff: ci.yml run $id already ran this tree: its verdict is the gate, nothing dispatched" >&2
  elif [[ "${SIGNOFF_RERUN:-}" =~ ^[0-9]+$ ]] &&
    att=$(gh run view "$SIGNOFF_RERUN" -R "$slug" --json attempt,headSha --jq '"\(.attempt) \(.headSha)"' 2>/dev/null) &&
    [ "${att#* }" = "$sha" ] && [[ "${att%% *}" =~ ^[0-9]+$ ]] &&
    gh run rerun "$SIGNOFF_RERUN" -R "$slug" --failed >/dev/null 2>&1; then
    id=$SIGNOFF_RERUN
    echo "signoff: ci.yml run $id: its failed jobs run again (attempt $((${att%% *} + 1)))" >&2
    for i in $(seq 1 "${SIGNOFF_DISPATCH_TRIES:-30}"); do
      v=$(gh run view "$id" -R "$slug" --json attempt --jq .attempt 2>/dev/null || true)
      [[ "$v" =~ ^[0-9]+$ ]] && [ "$v" -gt "${att%% *}" ] && break
      v=
      sleep "${SIGNOFF_POLL:-10}"
    done
    [ -n "$v" ] || die "the new attempt of ci.yml run $id did not appear: nothing posted"
    v=
  else
  # Captured first: a failed list must stop here, not read as "no run yet" (which would
  # reopen the stale-run case).
  # SIGNOFF_BEFORE_FILE (set by the lander, which gates the same tree again after a 69): `<branch> <sha>
  # <before>` written at the first dispatch, so a retry compares with the newest run that existed
  # before it. A dispatch that failed on transport may have created its run all the same: the retry
  # adopts a run newer than that, and dispatches again only when there is none.
  saved=; sb= ss= sbf=
  if [ -n "${SIGNOFF_BEFORE_FILE:-}" ] && [ -r "$SIGNOFF_BEFORE_FILE" ]; then
    read -r sb ss sbf <"$SIGNOFF_BEFORE_FILE" || true
    if [ "$sb $ss" = "$branch $sha" ] && [[ "$sbf" =~ ^[0-9]+$ ]]; then saved=1; before=$sbf; fi
  fi
  if [ -z "$saved" ]; then
    lrc=0; existing=$(list_runs 2>/dev/null) || lrc=$?
    [ "$lrc" = 0 ] || list_die "$lrc"
    before=$(printf '%s\n' "$existing" | sort -n | tail -n 1)
    before=${before:-0}
  else
    lrc=0; existing=$(list_runs 2>/dev/null) || lrc=$?
    [ "$lrc" = 0 ] || list_die "$lrc"
    id=$(printf '%s\n' "$existing" | sort -n | awk -v b="$before" '$1 > b { print; exit }')
    [ -z "$id" ] || echo "signoff: ci.yml run $id was created by the dispatch of the gate before: adopted, nothing dispatched again" >&2
  fi
  # The file lives only between a dispatch that may have created a run unseen and the next gate:
  # every other outcome (run adopted, dispatch ok, refused) removes it, so no later gate of the
  # same branch and sha adopts an old run. A failed write or remove is ignored (best effort).
  bf_clear() { [ -z "${SIGNOFF_BEFORE_FILE:-}" ] || rm -f "$SIGNOFF_BEFORE_FILE" 2>/dev/null || true; }
  [ -z "$id" ] || bf_clear
  if [ -z "$id" ]; then
  # A dispatch that failed on transport (a TLS timeout) or was killed by bounded (124) is not a
  # refusal: exit 69, which the lander gates again, and the retry adopts the run the dispatch
  # created after all (above). Any other failure is an answer. Never retried in place.
  derr=$(mktemp "${TMPDIR:-/tmp}/signoff-dispatch.XXXXXX")
  drc=0; gh workflow run ci.yml -R "$slug" --ref "$branch" -f full=false ${only:+-f "only=$only"} >/dev/null 2>"$derr" || drc=$?
  dtxt=$(cat "$derr"); rm -f "$derr" # removed at once: every exit below is a die
  [ -z "$dtxt" ] || printf '%s\n' "$dtxt" >&2
  if [ "$drc" != 0 ] && { [ "$drc" = 124 ] || printf '%s\n' "$dtxt" | grep -iE "$transport_re" >/dev/null; }; then
    [ -z "${SIGNOFF_BEFORE_FILE:-}" ] || printf '%s %s %s\n' "$branch" "$sha" "$before" >"$SIGNOFF_BEFORE_FILE" 2>/dev/null || true
    host_die "the dispatch of ci.yml on $branch" "$drc"
  fi
  bf_clear
  # An HTTP 422 "Unexpected inputs" is a branch whose ci.yml predates the `full`/`only` inputs (cut before
  # the lander's scripts): rebase it onto main.
  if [ "$drc" != 0 ] && printf '%s\n' "$dtxt" | grep -qi 'unexpected inputs'; then
    die "cannot dispatch ci.yml on $branch: its ci.yml has no full/only inputs (HTTP 422, Unexpected inputs): rebase the branch onto main; nothing posted"
  fi
  [ "$drc" = 0 ] || die "cannot dispatch ci.yml on $branch: nothing posted"
  fi
  for i in $(seq 1 "${SIGNOFF_DISPATCH_TRIES:-30}"); do
    [ -z "$id" ] || break
    id=$(list_runs 2>/dev/null | sort -n | awk -v b="$before" '$1 > b { print; exit }' || true)
    [ -z "$id" ] || break
    sleep "${SIGNOFF_POLL:-10}"
  done
  [ -n "$id" ] || die "the dispatched ci.yml run of $sha did not appear: nothing posted"
  fi
  echo "signoff: waiting for ci.yml run $id" >&2
  # The verdict (hosted_verdict) is read as soon as it is known: the first red job ends the
  # wait, the rest of the run is cancelled (its runners are free for the next gate), and the
  # failing Go tests of its failed jobs are printed for the lander's failing().
  for i in $(seq 1 "${SIGNOFF_GATE_TRIES:-240}"); do
    v=
    run=$(gh run view "$id" -R "$slug" --json status,jobs,createdAt 2>/dev/null) && v=$(printf '%s' "$run" | hosted_verdict) || true
    [ -z "$v" ] || break
    sleep "${SIGNOFF_POLL:-15}"
  done
  case "$v" in
    green) ;;
    infra\ *)
      gh run cancel "$id" -R "$slug" >/dev/null 2>&1 || true
      hosted_jobs "$run"
      echo "signoff: ci.yml run $id: no hosted runner was acquired for ${v#infra }" >&2
      host_die "the hosted runners" 0 ;;
    red\ *)
      gh run cancel "$id" -R "$slug" >/dev/null 2>&1 || true
      hosted_jobs "$run"
      hosted_red_file "$run"
      hosted_failures "$run"
      die "the jobs ${v#red } of ci.yml run $id are red: nothing posted" ;;
    *) gh run cancel "$id" -R "$slug" >/dev/null 2>&1 || true
       hosted_unfinished "$run"
       die "the jobs of ci.yml run $id are unfinished after the wait: nothing posted" ;;
  esac
  # The run's own clock (the latest completedAt of its jobs - createdAt): a lander that slept
  # while it waited would inflate this host's t0-based wait (one train reported 204m for a 14m
  # run), and the run's updatedAt moves when anything touches it after it completed. Unreadable
  # or missing timestamps fall back to the wait.
  secs=$(printf '%s' "$run" | jq -r '
    def ts: sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601;
    [.jobs[].completedAt | select(type == "string" and . != "" and (startswith("0001-") | not)) | ts] as $c
    | if ($c | length) == 0 then empty else ($c | max) - (.createdAt | ts) | if . >= 0 then floor else empty end end' 2>/dev/null) || secs=
  case "$secs" in ''|*[!0-9]*) secs=$(( $(date +%s) - t0 )) ;; esac
  if [ -n "$only" ]; then
    # A partial run: green for the legs it ran, which is no verdict on the tree. No `signoff` status
    # (ci-gate.sh and the train's Gate line read that status), exit 0 for the lander's bisection.
    echo "signoff: partial gate green for: $only (ci.yml run $id): no signoff status posted, it is not a gate for ${sha:0:12}"
    exit 0
  fi
  post "gate=hosted$fb run=$id legs=${#jobs[@]} $(printf '%dm%02ds' $((secs / 60)) $((secs % 60))) - make $targets"
  echo "signoff: ${sha:0:12} on $branch signed off by ci.yml run $id"
  exit 0
}

# hosted_verdict: reads `gh run view --json status,jobs` on stdin and prints `green` when every
# job of HOSTED_JOBS completed with success, `red <jobs>` as soon as one completed otherwise
# (failure, cancelled, skipped, timed out: a skipped required leg tested nothing), and nothing
# while they run, and `infra <jobs>` instead of `red` when the red is the hosted runners' capacity:
# no job of the run completed failure or timed_out, and a job of HOSTED_JOBS completed cancelled
# without a step having run (GitHub cancels a job no runner picked up: "The job was not acquired
# by Runner of type hosted"), a gate that tested nothing. Read here, before signoff's own
# `gh run cancel`, which would make every unfinished job look cancelled. A leg of one of them (`test-windows (3/4)`, `web (browser)`: the aggregator
# completes only after all its legs) that fails is red at once. A job of HOSTED_JOBS missing
# from a completed run is red too: a renamed job must fail the gate, never wait it out.
# `infra` is returned only once no job of HOSTED_JOBS (nor a leg of one) is still queued or in
# progress: a capacity-cancelled job waits for the others, so a genuine failure among them is
# seen as red; meanwhile nothing is printed and the caller keeps polling.
# An aggregator (`gate`: the legs `test (...)` and `web (...)`; `test-windows`; `web`) that has not
# completed counts as green once all its legs completed with success: its own few seconds waited, once
# a run's jobs queued for runners (124 s behind the legs in one run). Sound in a full run: `gate`
# needs [changes, same-tree, test, web-leg] and, on a dispatched run with no `only`, ci-gate.sh passes
# exactly when `test` and `web-leg` succeed (a dispatched run has no same-tree skip, and no
# `only`), so those legs all green is `gate` green; a failed leg is red here at once, whatever `gate`
# is doing. A job that completed `cancelled` with no step never got a runner (capacity: `infra` when
# nothing else failed); one cancelled after it ran steps was stopped (GitHub reports a job ended by
# `timeout-minutes` so) and counts as failed, so a hang is never hidden behind an infra retry. The JSON is
# read before the signoff's own `gh run cancel`, which therefore cannot make a job look so. With SIGNOFF_ONLY (the `only`
# variable) the jobs waited for are those named there and their legs, every one of which must succeed
# (a skipped one is red: it tested nothing), and no other job of the run is read.
hosted_verdict() {
  jq -r --arg want "$HOSTED_JOBS" --arg only "$only" '
    def legpre($n): if $n == "gate" then ["test (", "web ("] elif $n == "test-windows" then ["test-windows ("] elif $n == "web" then ["web ("] else [] end;
    def isleg($n): .name as $x | legpre($n) | any(. as $p | $x | startswith($p));
    def isdone: .status == "completed";
    def ok: .status == "completed" and .conclusion == "success";
    def named($b): .name == $b or (.name | startswith($b + " ("));
    . as $root
    | ($want | split(" ") | map(select(. != ""))) as $fw
    | ($only | split(" ") | map(select(. != ""))) as $ow
    | (($ow | length) > 0) as $partial
    | (if $partial then $ow else $fw end) as $w
    | (if $partial then [.jobs[] | select(. as $x | $w | any(. as $b | $x | named($b)))]
       else [.jobs[] | select(.name as $n | $w | index($n))] end) as $j
    | (if $partial then []
       else [.jobs[] | select(. as $x | $w | any(. as $n | $x | isleg($n) or (.name | startswith($n + " ("))))
        | select(isdone and (.conclusion == "failure" or .conclusion == "timed_out")) | .name] end) as $legs
    | ([$j[] | select(isdone and .conclusion != "success") | .name] + $legs) as $red
    | (if $partial then [$w[] | . as $b | select([$j[] | select(named($b))] | length == 0)]
       else [$w[] | select(. as $n | [$j[].name] | index($n) | not)] end) as $missing
    | [$j[] | select(isdone and .conclusion == "cancelled" and ((.steps // []) | length) == 0) | .name] as $unacquired
    | ([.jobs[] | select(isdone and (.conclusion == "failure" or .conclusion == "timed_out" or (.conclusion == "cancelled" and ((.steps // []) | length) > 0)))] | length) as $failed
    | (if $partial then [$j[] | select(isdone | not)]
       else [.jobs[] | select(. as $x | $w | any(. as $n | $x | .name == $n or isleg($n) or (.name | startswith($n + " ("))))
        | select(isdone | not)] end) as $pending
    | (if $partial then ($j | length) > 0 and ($pending | length) == 0
       else ($w | all(. as $n | ([$j[] | select(.name == $n and ok)] | length) > 0
            or ([$root.jobs[] | select(isleg($n))] as $l | ($l | length) > 0 and ($l | all(ok))))) end) as $all
    | if ($red | length) > 0 and $failed == 0 and ($unacquired | length) > 0 and ($pending | length) > 0 then ""
      elif ($red | length) > 0 and $failed == 0 and ($unacquired | length) > 0 then "infra " + ($unacquired | join(" "))
      elif ($red | length) > 0 then "red " + ($red | join(" "))
      elif ($missing | length) == 0 and $all then "green"
      elif .status == "completed" then "red " + ($missing | join(" ")) + " (missing)"
      else "" end'
}

# hosted_red_file <run JSON>: SIGNOFF_RED_FILE gets the names of the jobs the run's data says failed or
# timed out, a leg's name without its leg (`test (checks)` is `test`), one per line and only a name of
# LEG_JOBS (never `gate`, `changes`, `same-tree`): what the lander passes as SIGNOFF_ONLY to a prefix
# gate. Best effort.
hosted_red_file() {
  [ -n "$red_file" ] || return 0
  printf '%s' "$1" | jq -r --arg legs "$LEG_JOBS" '($legs | split(" ")) as $k | [.jobs[] | select(.status == "completed" and (.conclusion == "failure" or .conclusion == "timed_out"))
    | .name | sub(" \\(.*$"; "")] | unique | .[] | select(. as $n | $k | index($n))' >"$red_file" 2>/dev/null || true
}

# hosted_jobs <run JSON>: one `signoff: job <name>: <conclusion>` line per completed job that is
# not green, so the gate log names the job even when no Go test failed (the lander's failing()
# reads only `--- FAIL:` lines, these do not match). A job cancelled with no step never got a runner:
# it is `not acquired`, in the log for a human and no cause for the lander's failing_jobs.
hosted_jobs() {
  printf '%s' "$1" | jq -r '.jobs[] | select(.status == "completed" and .conclusion != "success")
    | (if .conclusion == "cancelled" and ((.steps // []) | length) == 0 then "not acquired" else (.conclusion | tostring) end) as $c
    | "signoff: job \(.name | gsub("[^A-Za-z0-9 ._()/-]";"_")): \($c | gsub("[^A-Za-z0-9 ._()/-]";"_"))"' >&2 2>/dev/null || true
}

# hosted_unfinished <run JSON>: one `signoff: job <name>: unfinished` line per job the verdict waits for
# (HOSTED_JOBS, or SIGNOFF_ONLY's names, and their legs: hosted_verdict's `$pending`) still queued or in
# progress when the wait ran out, so a hung leg is named in the gate log (the lander's failing_jobs
# reads it). $run is the JSON fetched before the `gh run cancel`, so a job the cancel stops is not listed.
hosted_unfinished() {
  printf '%s' "$1" | jq -r --arg want "$HOSTED_JOBS" --arg only "$only" '
    def legpre($n): if $n == "gate" then ["test (", "web ("] elif $n == "test-windows" then ["test-windows ("] elif $n == "web" then ["web ("] else [] end;
    def isleg($n): .name as $x | legpre($n) | any(. as $p | $x | startswith($p));
    def named($b): .name == $b or (.name | startswith($b + " ("));
    ($want | split(" ") | map(select(. != ""))) as $fw
    | ($only | split(" ") | map(select(. != ""))) as $ow
    | (($ow | length) > 0) as $partial
    | (if $partial then $ow else $fw end) as $w
    | .jobs[] | select(.status != "completed")
    | select(if $partial then (. as $x | $w | any(. as $b | $x | named($b)))
             else (. as $x | $w | any(. as $n | $x | .name == $n or isleg($n) or (.name | startswith($n + " ("))))
             end)
    | "signoff: job \(.name | gsub("[^A-Za-z0-9 ._()/-]";"_")): unfinished"' >&2 2>/dev/null || true
}

# hosted_failures <run JSON>: the `--- FAIL:` lines of the run's failed jobs, without the job,
# step and time columns of `gh run view --log`, so the lander's failing() names the tests, and the
# `FAIL<TAB><package>` line that ends each failed package, which tells the lander where they live.
# A job's log is not served for a moment after the job fails: the read is repeated up to
# SIGNOFF_LOG_TRIES (5) times, SIGNOFF_POLL apart, while it returns no line at all; a log with
# lines and no `--- FAIL:` is final (the failure is not a Go test).
hosted_failures() {
  local jid log try tab=$'\t' # BSD sed reads no \t in a regular expression
  for jid in $(printf '%s' "$1" | jq -r '.jobs[] | select(.status == "completed" and .conclusion == "failure") | .databaseId' 2>/dev/null); do
    for try in $(seq 1 "${SIGNOFF_LOG_TRIES:-5}"); do
      log=$(gh run view -R "$slug" --job "$jid" --log 2>/dev/null) || log=
      [ -z "$log" ] || break
      [ "$try" = "${SIGNOFF_LOG_TRIES:-5}" ] || sleep "${SIGNOFF_POLL:-15}"
    done
    printf '%s\n' "$log" |
      sed -E "s/^[^$tab]*$tab[^$tab]*$tab[^ ]+ //" | grep -E "^(--- FAIL: |FAIL$tab[^ $tab]+)" | head -n 20 >&2 || true
  done
}

# 4d. A wrapper failure (#1843). Make fails with exit 2, the Windows shards
# with exit 1, an unavailable machine says 75: any other exit is the wrapper's (ssh and rsync
# exit 255 when the connection drops), the log may stop before the targets did and no test
# failed. The exit code, 69 (see Exits above), is what scripts/land.sh gate_once() reads, never a
# line of the log, which holds the change's own output: it gates the train again, bounded, and
# files no flaky issue. A wrapper that dies like this is not red. The line is for people.
hostrc=
host_die() { # $1 = what failed, $2 = its exit code
  echo "signoff: $1 failed (exit $2) before the gate finished: nothing pushed, nothing posted" >&2
  exit 69
}

# 4c. The targeted retry (D1755). When every failure of a red log is a
# named Go test (scripts/test-failures.sh: not a build, vet, smoke, e2e or web failure,
# a timeout, a panic or a data race), the packages of those tests run once more, whole
# and uncached, where they failed: the race ones as the `race` target runs them. Green:
# the tests are flaky, named on a `signoff: flaky:` line the lander files as a bug, and
# the signoff goes on, as the rest of the run (make -k) was green. Red: a `signoff:
# confirmed on a targeted retry:` line, which the lander reads as no flake. A retry
# that fails with an exit that is not the tests' own (make's 2, the Windows retry's 1) is a
# wrapper failure (4d): return 2, the exit in $hostrc. That includes 75: a retry that cannot
# run (the machine was lost between the gate and the retry) says nothing about the tests, and
# a signoff ending in the red line without a "confirmed" line made the lander re-run and, with
# the host still down, bisect; it exits 69 and the lander gates the same tree again (amends
# D1755: "a retry that cannot run fails the signoff like a red one"). Only plain words reach
# the wrappers: the packages joined by commas (RERUN_PKGS), never a regular expression. The Windows
# retry is the leg's own script (test-shard.sh) over the packages' import paths: it drops the
# quarantined tests on the far side, so a quarantined flake is never "confirmed" by its retry.
uniq_words() { printf '%s\n' "$@" | sort -u | paste -sd ' ' -; }
flaky=
retry() { # $1 = linux|windows, $2 = the red log; 0 when the retry is green
  local plan prc=0 names= p0= p1= race pkg name rrc=0 own=2
  [ "$1" != windows ] || own=1
  plan=$("$here/test-failures.sh" "$2") || prc=$?
  [ "$prc" = 0 ] && [ -n "$plan" ] || return 1
  while read -r race pkg name; do
    names="$names ${pkg##*/}.$name"
    if [ "$race" = 1 ]; then p1="$p1 $pkg"; else p0="$p0 $pkg"; fi
  done <<<"$plan"
  # shellcheck disable=SC2086  # the package lists are word lists on purpose
  p0=$(uniq_words $p0) p1=$(uniq_words $p1)
  echo "signoff: retrying once on $1, the packages of:$names" >&2
  # shellcheck disable=SC2086
  if [ "$1" = windows ]; then
    [ -n "$p0" ] || return 1
    "${wmk[@]}" bash scripts/test-shard.sh "${SIGNOFF_WINDOWS_SHARDS:-4}" all $p0 || rrc=$?
  else
    [ -z "$p0" ] || "${mk[@]}" test-rerun RERUN_PKGS="${p0// /,}" || rrc=$?
    [ "$rrc" != 0 ] || [ -z "$p1" ] || "${mk[@]}" test-rerun RERUN_PKGS="${p1// /,}" RERUN_RACE=1 || rrc=$?
  fi
  case "$rrc" in
    0) echo "signoff: flaky:$names failed and passed on a targeted retry" >&2; flaky="$flaky$names"; return 0 ;;
    75) hostrc=75; echo "signoff: the targeted retry could not run (machine unavailable)" >&2; return 2 ;;
    "$own") echo "signoff: confirmed on a targeted retry:$names" >&2
       # The lander bisects a red train with this command only (signoff.sh --probe).
       p0=${p0// /,} p1=${p1// /,}
       probe_words="$1 ${p0:--} ${p1:--}"
       echo "signoff: probe: $probe_words" >&2
       return 1 ;;
    *) hostrc=$rrc; echo "signoff: the targeted retry did not run to the end (exit $rrc)" >&2; return 2 ;;
  esac
}

# 4e. What a red Windows leg printed, package by package (#1952, #1870). The leg's log is
# every package's `go test` output whole, one after the other (scripts/test-shard.sh): a
# package ends on its `ok`, `?` or `FAIL<TAB><package>` line. The output of each package that
# failed goes to the gate log from its first `--- FAIL`, `panic:`, `fatal error:` or data race
# line (a build failure from its first line), cut to its first 45 and last 15 lines when longer
# than 60 (a panic's header and the top of its trace are at the start, the verdict at the end),
# and of the packages past the 8th only the verdict line. What follows the last verdict (the
# wrapper's own words, a leg cut short) is printed as it is, its last 40 lines. A `tail` of the
# whole log used to cut the `panic:` header and every package but the last.
win_failures() { # $1 = the leg's log
  tr -d '\r' <"$1" | awk -v max=60 -v head=45 -v pkgs=8 '
    function flush(verdict,   i, start, n, from, label) {
      if (nb == 0) return
      if (verdict) { label = $2; shown++ }
      else label = "the end of the log"
      if (shown > pkgs && verdict) { print buf[nb]; nb = 0; return }
      start = 1
      if (verdict) for (i = 1; i <= nb; i++)
        if (buf[i] ~ /^(--- FAIL|panic: |fatal error: |WARNING: DATA RACE)/) { start = i; break }
      if (!verdict && nb > 40) start = nb - 39
      n = nb - start + 1
      if (n <= max) { for (i = start; i <= nb; i++) print buf[i] }
      else {
        for (i = start; i < start + head; i++) print buf[i]
        print "signoff: (" (n - max) " lines of the output of " label " cut)"
        for (i = nb - (max - head) + 1; i <= nb; i++) print buf[i]
      }
      nb = 0
    }
    /^(ok|\?)[ \t]/ { nb = 0; next }
    /^FAIL[ \t]+[^ \t]/ { buf[++nb] = $0; flush(1); next }
    { buf[++nb] = $0 }
    END { flush(0) }'
}

# 4. Targets. Hosted (step 0): no build host at all, the gate is ci.yml's (step 4b).
# On the build host, first the platform probe, so a broken wrapper is found before the gate is spent.
[ "$gate_mode" != hosted ] || hosted "the gate is hosted (the default)"
read -r -a mk <<<"${SIGNOFF_MAKE:-make}"
prc=0
probe=$("${mk[@]}" -s --no-print-directory signoff-platform) || prc=$?
[ "$prc" != 75 ] || hosted "the build host is unavailable (exit 75)" fallback
# 126/127: the wrapper is not executable or not found, a configuration error. Any other exit
# is the host failing at its first call (an ssh drop is the likeliest moment): gated again.
case "$prc" in
  0) ;;
  126 | 127) die "the platform probe failed (exit $prc): check SIGNOFF_MAKE" ;;
  *) host_die "the build host" "$prc" ;;
esac
platform=$(printf '%s\n' "$probe" | awk 'NF { l = $0 } END { print l }')
[ -n "$platform" ] || die "the platform probe printed nothing"
# The platform is the one word of the description the tree under test prints (its Makefile's
# signoff-platform): only `<os>/<arch>`, so it cannot add a `windows=` or `web=` word to the
# status the lander copies into the train PR.
[[ "$platform" =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || die "the platform probe printed no <os>/<arch>"
echo "signoff: running make $targets on $platform" >&2
start=$(date +%s)
# The Windows leg runs beside the targets; its log and end time go to temp files.
win_pid= win_log= win_n=0
if [ -n "$win_pkgs" ]; then
  read -r -a wmk <<<"$SIGNOFF_WINDOWS"
  win_log=$(mktemp "${TMPDIR:-/tmp}/signoff-windows.XXXXXX")
  read -r -a win_list <<<"$win_pkgs"
  win_n=${#win_list[@]}
  echo "signoff: Windows leg on $win_n package(s)" >&2
  # shellcheck disable=SC2086  # the packages are a word list on purpose
  # Sharded as the CI's test-windows legs are (D785): internal/mcpserver alone is most of it.
  ( r=0; "${wmk[@]}" bash scripts/test-shard.sh "${SIGNOFF_WINDOWS_SHARDS:-4}" all $win_pkgs >"$win_log" 2>&1 || r=$?
    echo "$r $(date +%s)" >"$win_log.end" ) &
  win_pid=$!
fi
# The leg's wrapper is a child of the subshell: stop it too, or it keeps the machine busy.
mlog=$(mktemp "${TMPDIR:-/tmp}/signoff-make.XXXXXX")
trap '[ -z "$win_pid" ] || { pkill -TERM -P "$win_pid" 2>/dev/null; kill "$win_pid" 2>/dev/null; } || true; [ -z "$win_log" ] || rm -f "$win_log" "$win_log.end"; rm -f "$mlog"; write_probe' EXIT
# -k: a red run still runs every other target, so its log is the whole evidence (4c).
# Only make's own failure (exit 2) is retried, and on Windows the shards' (exit 1): any
# other exit is the wrapper's, and the log may then stop before the targets did.
set +e
# shellcheck disable=SC2086  # the targets are a word list on purpose
"${mk[@]}" -k $targets $defer 2>&1 | tee "$mlog"
rc=${PIPESTATUS[0]}
set -e
secs=$(( $(date +%s) - start ))
[ "$rc" != 75 ] || hosted "the build host is unavailable (exit 75)" fallback
case "$rc" in
  0) ;;
  2) lrc=0; retry linux "$mlog" || lrc=$?
     [ "$lrc" != 2 ] || host_die "the build host" "$hostrc"
     [ "$lrc" = 0 ] || die "make $targets failed (exit $rc): nothing pushed, nothing posted" ;;
  *) host_die "the build host" "$rc" ;;
esac
duration=$(printf '%dm%02ds' $((secs / 60)) $((secs % 60)))
# The status's `windows=` word: the number of packages of the leg, `none` when it did not run,
# `unavailable` on its exit 75.
windows=none
if [ -n "$win_pid" ]; then
  wait "$win_pid" || true
  win_pid=
  read -r wrc wend <"$win_log.end" || { wrc=1; wend=$(date +%s); }
  wsecs=$(( wend - start ))
  windows=$win_n
  case "$wrc" in
    0) echo "signoff: the Windows leg is green ($(printf '%dm%02ds' $((wsecs / 60)) $((wsecs % 60))))" >&2 ;;
    75) windows=unavailable; echo "signoff: warning: the Windows machine is unavailable, leg skipped" >&2 ;;
    1) echo "signoff: the Windows leg is red: the output of its failing package(s):" >&2
       winout=$(win_failures "$win_log")
       if [ -n "$winout" ]; then printf '%s\n' "$winout" >&2; else tail -n 40 "$win_log" >&2; fi
       lrc=0; retry windows "$win_log" || lrc=$?
       [ "$lrc" != 2 ] || host_die "the Windows machine" "$hostrc"
       [ "$lrc" = 0 ] || die "the Windows leg failed (exit $wrc): nothing pushed, nothing posted" ;;
    *) tail -n 40 "$win_log" >&2; host_die "the Windows machine" "$wrc" ;;
  esac
fi

# The deferred web budget test, now that nothing else is running.
if [ -n "$defer" ]; then
  echo "signoff: web-perf, alone" >&2
  wprc=0; "${mk[@]}" web-perf NPM_CI= || wprc=$?
  case "$wprc" in
    0) ;;
    2) die "make web-perf failed (exit $wprc): nothing pushed, nothing posted" ;;
    *) host_die "the build host" "$wprc" ;;
  esac
fi

# 5. Still the same commit (the tree may differ: a web build rewrites tracked bundle files).
still_head

# 6. Push.
push

# 7. Status: the mode first, then what ran (the lander copies it up to ` - make` into the train PR).
web_ran=no
case " $targets " in *" $WEB_TARGET "*) web_ran=yes ;; esac
# shellcheck disable=SC2086  # the flaky names are a word list on purpose: $# counts them
set -- $flaky
post "gate=host $platform windows=$windows web=$web_ran $duration${flaky:+ flaky=$#} - make $targets"

# 8. Re-run a failed ci.yml run of this sha: its gate ran before the status existed.
# A run in progress is left alone, its gate is polling. Warnings only from here on.
if runs=$(gh run list -R "$slug" --workflow ci.yml --commit "$sha" --json databaseId,status,conclusion,event 2>/dev/null); then
  for id in $(printf '%s' "$runs" | jq -r '.[] | select(.status == "completed" and .conclusion == "failure") | .databaseId'); do
    gh run rerun -R "$slug" "$id" --failed >/dev/null 2>&1 || echo "signoff: warning: could not re-run run $id" >&2
  done
else
  echo "signoff: warning: could not list the ci.yml runs of $sha" >&2
fi

# 9. Summary.
echo "signoff: ${sha:0:12} on $branch signed off: make $targets, $platform, $duration"
if ! gh pr view "$branch" -R "$slug" --json number >/dev/null 2>&1; then
  echo "signoff: no open PR for $branch yet: gh pr create"
fi
