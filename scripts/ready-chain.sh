#!/usr/bin/env bash
# ready-chain.sh — a maintainer queues a chain of stacked worktrees with one command.
#
#   make ready-chain FIRST=<slug> LAST=<slug> [REVIEW="<tier>, <n> rounds"] [USAGE=<record>]
#
# The chain is the worktrees whose branch (feat/<slug> or exp/<slug>) lies on the way from
# FIRST's branch to LAST's: each branch holds the commits of the one before it (a branch that
# does not is refused, nothing touched). The first is rebased onto origin/main, each next one
# onto its predecessor's rebased head (git rebase --onto, in its own worktree, which must be
# clean; a conflict is aborted and named). Then `make ready` runs in each worktree in order, with
# MSG=<worktree>/../<slug>.msg (the message file next to the worktrees, all checked before the
# first rebase) and AFTER=<predecessor>; the lander starts once, after the last. REVIEW is the
# record of every change (scripts/ready.sh refuses one below a change's tier).
# A chain already queued that only needs main again is `make requeue` (scripts/requeue.sh).
# Plain bash 3.2 (the macOS default).
set -euo pipefail

die() { echo "ready-chain: $*" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
cd "$(git rev-parse --show-toplevel)"

first=${FIRST:-} last=${LAST:-}
slug_re='^[a-z0-9][a-z0-9-]*$'
[[ "$first" =~ $slug_re && "$last" =~ $slug_re ]] || die "FIRST=<slug> LAST=<slug> are required (lowercase letters, digits and dashes)"
[ -n "${REVIEW:-}" ] || die "REVIEW=\"<tier>, <n> rounds\" is required (scripts/ready.sh has the form)"
git fetch -q --no-tags origin main || die "cannot fetch origin"

# The worktrees on a feat/ or exp/ branch: "<slug> <path> <branch>".
wts=()
path=
while IFS= read -r line; do
  case "$line" in
    "worktree "*) path=${line#worktree } ;;
    "branch refs/heads/feat/"* | "branch refs/heads/exp/"*)
      b=${line#branch refs/heads/}
      wts+=("${b#*/} $path $b") ;;
  esac
done < <(git worktree list --porcelain)

find_wt() { local w; for w in ${wts[@]+"${wts[@]}"}; do [ "${w%% *}" != "$1" ] || { echo "$w"; return 0; }; done; return 1; }
fw=$(find_wt "$first") || die "no worktree on a feat/ or exp/ branch for FIRST=$first"
lw=$(find_wt "$last") || die "no worktree on a feat/ or exp/ branch for LAST=$last"
fb=${fw##* } lb=${lw##* }

# Members: the worktrees whose branch head is between the two, by the number of commits over main.
members=()
for w in ${wts[@]+"${wts[@]}"}; do
  b=${w##* }
  git merge-base --is-ancestor "$fb" "$b" || continue
  git merge-base --is-ancestor "$b" "$lb" || continue
  members+=("$(git rev-list --count "origin/main..$b") $w")
done
[ ${#members[@]} -gt 0 ] || die "FIRST=$first is not an ancestor of LAST=$last: the chain is stacked from FIRST to LAST"
sorted=()
while IFS= read -r l; do sorted+=("$l"); done < <(printf '%s\n' "${members[@]}" | sort -n -k1,1)
slugs=() paths=() branches=()
prev=
for l in "${sorted[@]}"; do
  read -r _ s p b <<<"$l"
  if [ -n "$prev" ]; then
    [ "$prev" != "$b" ] || die "$s is not stacked on the change before it"
    git merge-base --is-ancestor "$prev" "$b" || die "$s is not stacked on the change before it"
  fi
  slugs+=("$s") paths+=("$p") branches+=("$b")
  prev=$b
done
[ "${slugs[0]}" = "$first" ] && [ "${slugs[${#slugs[@]}-1]}" = "$last" ] || die "the chain does not run from $first to $last"

# Everything the run needs, before the first rebase.
i=0
while [ "$i" -lt "${#slugs[@]}" ]; do
  p=${paths[i]}
  [ -s "$p/../${slugs[i]}.msg" ] || die "the message file $p/../${slugs[i]}.msg is missing or empty"
  [ -z "$(git -C "$p" status --porcelain)" ] || die "the worktree of ${slugs[i]} is not clean: commit or drop the changes first"
  i=$((i + 1))
done

echo "ready-chain: ${slugs[*]}"
i=0
newbase=origin/main
while [ "$i" -lt "${#slugs[@]}" ]; do
  p=${paths[i]} s=${slugs[i]}
  # The commits this change adds are those over the old head of the one before it.
  if [ "$i" -eq 0 ]; then upto=$(git merge-base origin/main "${branches[i]}"); else upto=$oldprev; fi
  oldprev=$(git -C "$p" rev-parse HEAD)
  if [ "$(git -C "$p" rev-parse "$upto")" != "$(git -C "$p" rev-parse "$newbase")" ]; then
    git -C "$p" rebase -q --onto "$newbase" "$upto" || {
      git -C "$p" rebase --abort >/dev/null 2>&1 || true
      die "$s does not rebase onto $([ "$i" -eq 0 ] && echo origin/main || echo "${slugs[i-1]}"): resolve it in $p, then run again; nothing was queued"
    }
  fi
  newbase=$(git -C "$p" rev-parse HEAD)
  i=$((i + 1))
done

i=0
while [ "$i" -lt "${#slugs[@]}" ]; do
  p=${paths[i]} s=${slugs[i]}
  after=
  [ "$i" -eq 0 ] || after=${slugs[i-1]}
  nolander=1
  [ "$i" -lt $((${#slugs[@]} - 1)) ] || nolander=${READY_NO_LANDER:-}
  (cd "$p" && MSG="$p/../$s.msg" AFTER="$after" HOLD="${HOLD:-}" NOW="${NOW:-}" REVIEW="$REVIEW" USAGE="${USAGE:-}" PROFILE="${PROFILE:-}" READY_NO_LANDER="$nolander" "$here/ready.sh") ||
    die "make ready failed for $s: the changes before it are queued; fix it and run again"
  i=$((i + 1))
done
