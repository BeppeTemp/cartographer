---
topic: project-governance
amends: D2415
---

# D100055 — The hosted check runs its Windows tests in eight shards when `internal/mcpserver` is in

**Decision.** `make check-hosted` splits its Windows leg by `scripts/ready-check-plan.sh --count-windows`: eight shards when the packages hold `internal/mcpserver` (or are `./...`), the pre-check's count (one, two or four) otherwise. Its Linux tests, the pre-check, `ci.yml` (six) and `make signoff` (four) keep their counts.

**Why.** In 39 green hosted checks the Windows leg, always four shards, ended after 16.1 minutes (median) and every other leg after 7.5, so Windows alone decided the wait. A shard is about 2.3 minutes of setup and build and the rest is tests, most of it `internal/mcpserver` (505 to 1179 s a shard in ten of those runs, the longest 21 seconds short of its 20-minute timeout), which shrink with the count. The shards of one run differ by the speed of their runner, not by their tests: the slow index changes from run to run. Replaying five days of the account's jobs on its 20 concurrent ones, eight shards give a median of about 9.8 minutes instead of 16.4. The cost is four more runners per check, 14 or 15 in all: two checks at once queue for each other more often (the longest wait of a job goes from 1.2 to 2.4 minutes on average), which the figure includes.

**Alternatives rejected.**
- Deal the tests by measured duration: the spread comes from the runners, and a table of durations has to be kept up to date.
- Six shards: about two minutes slower than eight for two runners less.
- Ten or twelve: under a minute faster at the median, and a check then holds most of the account's 20 jobs.
- Eight for every slow package: with `cmd/cartographer` and not `internal/mcpserver`, four shards already end in 7 minutes, with the Linux legs.
- Eight in the pre-check too: a train is composed without waiting for it (D2414), so its length is not what a change waits for.

**Consequences.** The workflow accepts one-digit shard indexes: more than ten shards need its validation changed. The estimate is a simulation, to be read again on the first checks. The pre-check and a build-host signoff still run `internal/mcpserver` in four shards, close to the 20-minute timeout.
