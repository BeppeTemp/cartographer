#!/usr/bin/env bash
# helm-push.sh <package.tgz> <oci repository> — `helm push`, tried again only when the registry
# does not yet show the manifest it was just given: helm uploads it by digest and tags it at
# once, and ghcr.io may answer "not found" to the tag (#2932). The same package file is pushed
# again, so the digest is the same and the wait is for that manifest; packaging it anew would
# start over. Any other failure exits at once. Both release.yml and preview.yml call it.
# Helm's output goes to stdout on success (the caller reads the digest there), else to stderr.
# HELM_PUSH_PAUSES: the seconds waited before each further try (the test sets zeros).
set -euo pipefail

package=${1:?usage: helm-push.sh <package.tgz> <oci repository>}
repository=${2:?usage: helm-push.sh <package.tgz> <oci repository>}
read -r -a pauses <<<"${HELM_PUSH_PAUSES:-5 10 20 30 45}"

for pause in "${pauses[@]}" ""; do
  if out=$(helm push "$package" "$repository" 2>&1); then
    printf '%s\n' "$out"
    exit 0
  fi
  printf '%s\n' "$out" >&2
  grep -Eq 'failed to perform "Tag" on destination: .*: not found' <<<"$out" || exit 1
  [ -n "$pause" ] || break
  echo "the registry does not show the manifest yet: pushing the same package again in ${pause}s" >&2
  sleep "$pause"
done
echo "::error::helm push still finds no manifest to tag after $((${#pauses[@]} + 1)) tries" >&2
exit 1
