---
topic: project-governance
amends: D2040, D2415
---

# D2672 — A partial hosted run is never a gate verdict nor a proof that a tree was tested

**Decision.** A dispatched `ci.yml` takes two inputs. `full` (default true) false skips `forge` and `upgrade-e2e`, which the hosted gate never waits for; every hosted dispatch of `make signoff` sets it. `only` is a space-separated list of the jobs to run (`test`, `test-windows`, `web`, `helm`, ...: the names of `LEG_JOBS` in `scripts/signoff.sh`, one list pinned against ci.yml's `only` clauses by a test); the lander passes the jobs that were red to the prefix gates of a bisection. A run with `only` set is partial: its `gate` job fails (`scripts/ci-gate.sh`), its run name starts with `partial:` and `scripts/ci-same-tree.sh` never counts it, and `scripts/signoff.sh` exits 0 for its legs when they are green but posts no `signoff` status. `SIGNOFF_ONLY` with a name outside `LEG_JOBS` (`gate`, `changes`, `same-tree`, anything unknown) is refused before a dispatch.

**What the hosted gate guarantees.** A `signoff` status (`gate=hosted ...`) exists only for a full run (`only` empty) in which every job of `HOSTED_JOBS` completed with success, the aggregator `gate` counted green once its legs are. That is the proof ci-gate.sh accepts on a maintainer's PR and the train's `Gate:` line prints; a push to main skips its heavy legs only after a successful run with an empty `only` of the same tree (D2415). A partial run proves only the legs it ran: the lander's bisection reads that from the signoff's exit, and the prefix that lands is gated whole.

**Why.** The first version of the partial gate let `gate` pass, `signoff` post its status and the same-tree check accept any successful dispatched run, so anyone who can dispatch ci.yml could get a green required check, or a skip of main's heavy legs, with `-f only=none`; and an `only` naming a job that is not a leg made every real leg skip and the run green with nothing tested. It costs a red `gate` job on every partial run, which nothing reads.

**Alternatives rejected.**
- Skip the `gate` job on a partial run: a skipped required job reports as passed (D1592); failing it is the safe direction.
- Post a distinct `gate=hosted-partial` status: one more status context to teach every reader to ignore; no status is simpler.
- Trust the run's inputs in the same-tree check: the REST run list does not carry them; the run name and the run's failed `gate` do.

**Consequences.**
- A job added to ci.yml with an `only` clause is added to `LEG_JOBS`, or `TestSignoffLegJobsAreTheOnlyClausesOfCI` fails.
- A lander older than the ci.yml of the branch it gates (no `full`/`only` inputs) gets an HTTP 422 at the dispatch; `check_stale` and the signoff's error say so.
