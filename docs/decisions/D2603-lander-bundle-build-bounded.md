---
topic: project-governance
---

# D2603 — The lander bounds the Atlas bundle build, and a timeout is a death that is not a test

**Decision.** The lander runs the bundle build (`make -s web`) under its own process-group timeout, `LAND_BUNDLE_TIMEOUT` (900 s by default), and a build that runs past it makes the lander die with "the Atlas bundle build timed out", the queue untouched, in each of the three places that build the bundle. The `git ls-files` call of `internal/webui` has a 30 s deadline, and a timeout is an error, never the tree-walk fallback.

**Why.** A `git ls-files` child of the build slept 27 minutes with no CPU while the lander sat in `composing` with no timeout and no log line. The cause of the git hang is not proven, so the fix is a bound, not a cure. A hang says nothing about the change, so it must not reject it: it is the same class of failure as a gate that cannot be dispatched. The cost is that a slow but healthy build on a loaded machine past the limit stops the lander, which the maintainer restarts.

**Alternatives rejected.** Rejecting the change on a timeout: it blames the change for an infrastructure hang. Falling back to walking the tree when git hangs: it hashes a different set of files than the tracked one, so the provenance would not match what CI computes. Bounding only the git call: any other child of the build could hang the same way.

**Consequences.** Every new place that builds the bundle goes through `build_bundle` and handles its exit 124 with `bundle_timeout_die`. `LAND_BUNDLE_TIMEOUT` replaces the default in the tests.
