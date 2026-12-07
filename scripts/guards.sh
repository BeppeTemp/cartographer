#!/usr/bin/env bash
# guards.sh — the cheap deterministic repo guards, run before a change is reported.
#
#   guards.sh [<package pattern>...]      run, for the packages given (as `make guards` computes
#                                         them from the change; `./...` or none = all rows)
#   guards.sh --no-packages               no Go package affected: only the provenance check
#   guards.sh --list                      print the rows of scripts/guards.tsv
#
# `go vet` over the packages, then the guard tests listed in scripts/guards.tsv whose package is
# among them, and the bundle provenance check when GUARD_WEB=1 (web/ changed). `make guards`
# adds the commit-lint of MSG=<file> and routes this script as `make check` does.
# Plain bash 3.2 (the macOS default).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
cd "$here/.."
tsv=scripts/guards.tsv
rows() { tr -d '\r' <"$tsv" | awk -F'\t' '!/^#/ && NF >= 2 { print $1 "\t" $2 }'; }

if [ "${1:-}" = --list ]; then rows; exit 0; fi

# --no-packages: the change affects no Go package (only the provenance check may run).
none=
if [ "${1:-}" = --no-packages ]; then none=1; shift; fi
all=
for p in "$@"; do [ "$p" != ./... ] || all=1; done
[ $# -gt 0 ] || [ -n "$none" ] || all=1

# The quarantined flaky tests (test/quarantine.tsv) are out of every verdict, the guards' too; a list
# that does not parse fails, never skips nothing.
qskip=$("$here/quarantine.sh" --skip) || { echo "guards: the quarantine list does not parse (scripts/quarantine.sh --skip)" >&2; exit 1; }

rc=0
if [ -n "$all" ]; then go vet ./... || rc=1; elif [ $# -gt 0 ]; then go vet "$@" || rc=1; fi
while IFS=$'\t' read -r pkg names; do
  [ -n "$pkg" ] || continue
  run=$all
  for p in "$@"; do [ "$p" != "$pkg" ] || run=1; done
  [ -n "$run" ] || continue
  re="^(${names//,/|})\$"
  echo "guards: $pkg $names"
  go test -count=1 ${qskip:+-skip "$qskip"} -run "$re" "$pkg" || rc=1
done < <(rows)
if [ -n "${GUARD_WEB:-}" ]; then
  echo "guards: bundle provenance"
  go run ./internal/webui/gen --check web internal/webui/dist || rc=1
fi
[ "$rc" = 0 ] || { echo "guards: FAILED" >&2; exit 1; }
echo "guards: OK"
