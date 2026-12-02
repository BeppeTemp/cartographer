#!/usr/bin/env bash
# dco-check.sh — every commit a pull request adds certifies the Developer Certificate of
# Origin (https://developercertificate.org, CONTRIBUTING.md §Developer Certificate of Origin).
#
#   dco-check.sh [--warn] <base> <head>   exit 0, or 1 with one line per commit that does not
#
# --warn (or DCO_WARN=1): report only. The commits without a sign-off and the commands that
# fix them are printed as one GitHub Actions `::warning::` annotation, and the exit is 0. The
# `dco` workflow runs it so today (D2509): without --warn the check fails, which is
# what it becomes once `dco` is a required check.
#
# A commit of base..head certifies it with a line `Signed-off-by: <author name> <author email>`
# anywhere in its message (`git commit -s` writes it; a line beside `Closes #n` hides git's
# trailer block, so the line is not parsed as a trailer): the name and the email of the
# commit's author, the email compared without case. A merge commit is skipped: it adds no
# change of its own. A commit authored by a GitHub App or bot (`<name>[bot]`, an email at
# users.noreply.github.com) is skipped: a bot cannot certify, and the people who configured it
# answer for it. Run by the `dco` workflow on every pull request. Plain bash 3.2 (macOS).
set -euo pipefail

warn=; [ "${DCO_WARN:-}" != 1 ] || warn=1
if [ "${1:-}" = "--warn" ]; then warn=1; shift; fi
base=${1:-}
head=${2:-}
[ -n "$base" ] && [ -n "$head" ] || { echo "usage: dco-check.sh [--warn] <base> <head>" >&2; exit 2; }
git rev-parse -q --verify "$base^{commit}" >/dev/null || { echo "dco-check: $base is not a commit" >&2; exit 2; }
git rev-parse -q --verify "$head^{commit}" >/dev/null || { echo "dco-check: $head is not a commit" >&2; exit 2; }

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
bad=0
n=0
missing=
for c in $(git rev-list --no-merges --reverse "$base..$head"); do
  name=$(git log -1 --format=%an "$c")
  email=$(git log -1 --format=%ae "$c")
  case $name in *"[bot]") continue ;; esac
  case $(lower "$email") in *"[bot]@users.noreply.github.com") continue ;; esac
  n=$((n + 1))
  ok=0
  want=$(lower "$email")
  while IFS= read -r line; do
    line=${line%$'\r'}
    case $line in "Signed-off-by: "*) ;; *) continue ;; esac
    v=${line#Signed-off-by: }
    # <name> <email>: the last <...> is the email, what precedes it the name.
    case $v in *" <"*">") ;; *) continue ;; esac
    e=${v##* <}
    e=${e%>}
    who=${v% <*}
    if [ "$who" = "$name" ] && [ "$(lower "$e")" = "$want" ]; then ok=1; break; fi
  done < <(git log -1 --format=%B "$c")
  if [ "$ok" = 0 ]; then
    m="$(git log -1 --format='%h %s' "$c"): no 'Signed-off-by: $name <$email>' line"
    missing="$missing$m"$'\n'
    bad=$((bad + 1))
  fi
done
fix='sign off each commit as its author certifies the DCO (CONTRIBUTING.md §Developer Certificate of Origin):
  the last commit:  git commit --amend --no-edit -s
  every commit:     git rebase --signoff <base branch>   then push with --force-with-lease'
if [ "$bad" -gt 0 ] && [ -n "$warn" ]; then
  # One annotation: its data escapes %, CR and LF as the runner reads them, so a commit
  # subject can neither end it nor start a workflow command of its own.
  data="$bad of $n commit(s) not signed off; the check only warns today."$'\n'"$missing$fix"
  data=${data//%/%25}
  data=${data//$'\r'/%0D}
  data=${data//$'\n'/%0A}
  echo "::warning title=DCO sign-off missing::$data"
  exit 0
fi
if [ "$bad" -gt 0 ]; then
  printf '%s' "$missing" | sed 's/^/dco-check: /' >&2
  echo "dco-check: $fix" >&2
  exit 1
fi
echo "dco-check: $n commit(s) checked, every one signed off"
