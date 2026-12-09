#!/usr/bin/env bash
# affected-pkgs.sh — the Go packages a change can break, for the fast tier
# (`make check`) and the Windows leg of `make signoff`.
#
#   affected-pkgs.sh            changed paths on stdin -> package patterns on stdout
#   affected-pkgs.sh --seeds    the same input -> only the seed directories (no go list)
#   affected-pkgs.sh --code     the same input -> the packages a code change can break,
#                               without the readers of repository files (the Windows
#                               leg: what a reader checks is not platform behaviour)
#   affected-pkgs.sh --changed  the paths this checkout changed since its merge-base with
#                               upstream/main (origin/main without an `upstream` remote),
#                               the working tree and untracked files included; with
#                               CHECK_BASE=<commit> in the environment, since that commit
#                               instead (a re-check after a review fix round covers only
#                               the fix: the reviewed commit, an ancestor of HEAD; the
#                               train gate still runs everything, #2626)
#
# Output: one `./<dir>` per line, `./...` alone when everything is selected, nothing
# when no Go test can see the change. Seeds are the package directories the paths
# touch; the output adds every package whose test binary depends on a code seed (the
# reverse test dependencies inside the module, from `go list -test`). A reader seed
# (a test that reads a repository file outside its package) is not expanded: the file
# changes what that test reads, not the code the importers of its package run.
#
# It is an accelerator, not a proof: `make gate` (and the train gate) still run
# the whole suite, so a reader of repository files this table misses is caught
# there. internal/repodocs/affected_pkgs_test.go pins the table.
#
# Plain bash 3.2 (the macOS default).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

if [ "${1:-}" = --changed ]; then
  if [ -n "${CHECK_BASE:-}" ]; then
    # A commit this branch holds: a name that is not one, a flag-looking word or a commit off
    # this history would select a wrong set of packages, and a check must not test nothing by mistake.
    case "$CHECK_BASE" in -*) echo "affected-pkgs.sh: bad CHECK_BASE: $CHECK_BASE looks like a flag" >&2; exit 1 ;; esac
    base=$(git rev-parse --verify --quiet "$CHECK_BASE^{commit}") || {
      echo "affected-pkgs.sh: CHECK_BASE=$CHECK_BASE is not a commit of this repository" >&2
      exit 1
    }
    git merge-base --is-ancestor "$base" HEAD || {
      echo "affected-pkgs.sh: CHECK_BASE=$CHECK_BASE is not an ancestor of HEAD (use the commit that was reviewed)" >&2
      exit 1
    }
    # A stale exported CHECK_BASE would narrow every check silently: say so once, on stderr.
    echo "affected-pkgs: CHECK_BASE=$(git rev-parse --short "$base") narrows the changed packages" >&2
  else
    remote=origin
    git remote get-url upstream >/dev/null 2>&1 && remote=upstream
    base=$(git merge-base "$remote/main" HEAD 2>/dev/null) || {
      echo "affected-pkgs.sh: no merge-base with $remote/main (is the ref missing or the clone shallow?): run git fetch $remote main" >&2
      exit 1
    }
  fi
  { git diff --name-only "$base"; git ls-files --others --exclude-standard; } | sort -u
  exit 0
fi

# Every test that reads repository files outside its own package: the repodocs
# checks read docs, scripts, workflows and the Makefile, and internal/repodocs/landertest (the
# tests of the lander, signoff, ready, status and the triage, apart from repodocs so that the
# two run in parallel) the scripts and workflows; internal/mcpserver checks
# the tool names the markdown cites; internal/webui hashes web/; internal/provisioning
# (TestSourceSitesAreClassified) counts the source comparisons of every non-test Go file
# under cmd/ and internal/ (it pins files of the command, the control plane, lint, the
# plugin core, the client config and the KB), which no import edge links to it (#2437).
repo_readers="internal/repodocs internal/repodocs/landertest"
md_readers="internal/repodocs internal/repodocs/landertest internal/mcpserver internal/docskb"
# Every test that scans the source of the whole tree: internal/procattr
# (TestEveryChildProcessIsHidden), internal/repodocs and internal/boundaries (the
# import graph of every package) read every package, so a Go file changed anywhere
# can break them while no dependency edge says so. The procattr guard is platform
# behaviour (Windows console windows), so --code keeps it; the import graph is not,
# so --code leaves boundaries out like repodocs.
guards_code="internal/procattr"
guards_reader="internal/repodocs internal/repodocs/landertest internal/boundaries"

all=false
seeds="" readers="" guards=""
add() { case " $seeds " in *" $1 "*) ;; *) seeds="$seeds $1" ;; esac; }
guard() { case " $guards " in *" $1 "*) ;; *) guards="$guards $1" ;; esac; }
reader() { case " $readers " in *" $1 "*) ;; *) readers="$readers $1" ;; esac; }

while IFS= read -r p; do
  [ -n "$p" ] || continue
  case "$p" in
    go.mod | go.sum) all=true ;;
    cmd/* | internal/*)
      # The nearest directory that holds Go files: a file in testdata/, an
      # embedded skill or a template belongs to the package that reads it.
      d=$(dirname "$p")
      while :; do
        case "$d" in cmd | internal | .) d=; break ;; esac
        if ls "$d"/*.go >/dev/null 2>&1; then break; fi
        d=$(dirname "$d")
      done
      [ -z "$d" ] || add "$d"
      case "$p" in
        *.go)
          for g in $guards_code; do guard "$g"; done
          for r in $guards_reader; do reader "$r"; done
          case "$p" in *_test.go) ;; *) reader internal/provisioning ;; esac
          ;;
      esac
      ;;
    web/*) reader internal/webui ;;
    *.md) for r in $md_readers; do reader "$r"; done ;;
    *) for r in $repo_readers; do reader "$r"; done ;;
  esac
done

if [ "$all" = true ]; then
  echo "./..."
  exit 0
fi
# --code: no readers, and never internal/repodocs or its landertest subpackage, which check the
# repository's documents and scripts wherever they run (test-shard.sh leaves them out of the
# Windows CI too).
drop=
[ "${1:-}" != --code ] || { readers=; drop='./internal/repodocs|./internal/repodocs/landertest'; }

if [ "${1:-}" = --seeds ]; then
  for s in $seeds $guards $readers; do echo "./$s"; done | awk '!seen[$0]++'
  exit 0
fi
[ -n "$seeds" ] || { for r in $guards $readers; do echo "./$r"; done | sort -u; exit 0; }

mod=$(go list -m)
# Every package and every test binary `<pkg>.test` (go list reports one only for a
# package with tests), each with its whole dependency list: a package is selected when
# it is a seed or when it or its test binary depends on one.
go list -test -f '{{if .ForTest}}{{else}}{{.ImportPath}} {{join .Deps " "}}{{end}}' ./... |
  awk -v mod="$mod" -v seeds="$seeds" '
    BEGIN { n = split(seeds, s, " "); for (i = 1; i <= n; i++) want[mod "/" s[i]] = 1 }
    {
      pkg = $1; sub(/\.test$/, "", pkg)
      if (index(pkg, mod "/") != 1) next
      hit = (pkg in want)
      for (i = 2; i <= NF && !hit; i++) if ($i in want) hit = 1
      if (hit) print "./" substr(pkg, length(mod) + 2)
    }
    END { n = split(readers, r, " "); for (i = 1; i <= n; i++) print "./" r[i] }' readers="$guards $readers" |
  { grep -vxE "${drop:-./-none-}" || true; } | sort -u
