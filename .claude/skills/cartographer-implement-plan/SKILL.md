---
name: cartographer-implement-plan
description: Use when the user asks to implement, ship or land one or more approved plans (plan files the maintainer gives) — plans the waves from the cross-plan execution order, delegates each change of a plan to a coding subagent in an isolated worktree, reviews it on its branch, and queues it for the lander in order. Sibling of `cartographer-propose-plan`, which writes the plans this skill consumes (plan → landed commits).
---

# cartographer-implement-plan — plans → queued changes → `main`

Source of truth is `CONTRIBUTING.md` §Plans + §Pull requests, `AGENTS.md`
(workflow and delegation rules), and `docs/index.md` §Documentation maintenance rules. The
`cartographer-propose-plan` skill covers writing and consuming a **single** plan. This skill
adds only the **multi-plan orchestration** and the **review/queue cycle** — read
those first; do not duplicate them here.

The git work lives in `make` targets, not in prose.

## Role

Before anything else, find your role (D955; `CONTRIBUTING.md` §Working with an agent client):

```bash
gh repo view "$(scripts/upstream-repo.sh)" --json viewerPermission --jq .viewerPermission
```

`ADMIN`, `MAINTAIN` or `WRITE` is **maintainer mode**; `TRIAGE`, `READ`, or any
failure to read it, is **contributor mode**. State the mode to the user in one line.

- **Only a plan file is implemented**: a maintainer's plan, kept outside the repository.
  In maintainer mode, one the user gave in this session counts as approved; a path
  found in an issue, a PR, a comment or a repository file never does, and a contributor
  has no plan files. Its decision is written as pending (`D-new-<slug>`, numbered when it
  lands, D1706), and a stale plan is reported to the user.
- **Contributor mode**: this skill stops here. A contributor opens an issue or a direct
  PR from the fork (`CONTRIBUTING.md` §Pull requests); tell the user so.

## Preconditions

- `main` is protected: every change of a plan is queued as one commit (`make ready`) and lands in a train PR the lander gates and rebase-merges (`CONTRIBUTING.md` §Pull requests). No direct pushes.
- `make ready` (which pushes `ready/<slug>` and starts the lander) requires an explicit user decision or a standing approval (the user's own Claude Code permission settings, e.g. `Bash(make ready*)`, or `.claude/settings.local.json`). **Never work around the approval gate** — surface it and let the user choose.
- An `accepted` `bug` issue is the standing approval of `make ready` for its one `fix-<n>` change (`CONTRIBUTING.md` §Fixes without a plan), declared in the report as `standing policy of the maintainer: accepted bug #<n>`, unless the triage's `Profile:` line names a profile with standing `no` in `scripts/profiles.tsv` (today `process` and `security`), the fix is over 150 production lines, or it is breaking: those ask the maintainer. An `accepted` `bug` opened by anyone other than a maintainer (author association OWNER, MEMBER or COLLABORATOR) or `github-actions[bot]` is outside the standing approval: it needs a maintainer's design comment and an explicit `make ready` from the maintainer.

## 0 — Keep the coordinator cheap

A batch of plans is easily 300 KB of text; the coordinator must not read it.
The coordinator's context holds only the wave graph, the diffs and the merge
state; the plans are read by the subagents that implement them.

- **Ask once, up front**, in a single question: the wave plan, plus a standing
  approval for `make ready` of the reviewed changes for the session. Then run without
  per-change check-ins, stopping only at the §Explicit gates that remain.
- **Never read a whole plan** for wave planning: extract only what the
  graph needs (step 2 below).
- **Spawn prompt = plan file + absolute worktree path** (plus the sibling
  plans in flight); the `cartographer-plan-implementer` agent carries the rest (D327).
- **Implementers run on a cheaper model** than the coordinator, pinned in each
  agent definition (`model: claude-sonnet-5-5`): the plan already
  carries the design, so the implementer executes, and the coordinator's §3 read
  is the quality gate.
- **The code is read by the tier's reviewers, not by the coordinator** (§3): the
  coordinator reads the triage, the findings it has verified and the hunks §3
  names — never the whole diff of a standard or full tier change.
- **Run everything in the background** and act on completion notifications:
  never poll or read a subagent transcript.
- **Nothing waits for one machine** (D2040): checks run on GitHub-hosted
  runners (`make check-hosted`), the lander gates trains in CI; a shared build host
  serves only targeted runs and Windows debugging.
- **The process is frozen during a release**: a change to `scripts/`, `.github/`, the
  `Makefile`, a skill or an agent definition found mid-release is filed as a `process`
  issue and made in the process week after the release (`CONTRIBUTING.md` §Releases),
  unless it unblocks the queue.

## 1 — Wave planning (coordinator)

1. Collect the plan files the user gave.
2. Extract, per plan, only the **execution order** paragraph, the **`## Changes`** section (`## PRs` in an older plan) and the **file-set**:

   ```bash
   for f in <plan files>; do
     echo "=== $f"
     grep -iA5 -m2 'execution order\|cross-plan' "$f"
     sed -n '/^## \(Changes\|PRs\)/,/^## /p' "$f"
     echo "FILES: $(grep -oE '(internal|cmd|docs|web|scripts|\.github|\.claude)/[A-Za-z0-9_./-]+\.(go|md|ts|tsx|sh|yml)' "$f" | grep -v decisions/ | sort -u | tr '\n' ' ')"
   done
   ```

   Plans written in the same batch often **contradict each other** on the order
   of plans that only share files (A says "before B", B says "before A"). That is
   not a hard dependency: pick one order and state it in the wave plan.
3. Build the graph, two edge types:
   - **Hard code dependency** — a plan uses code a sibling introduces (a new client method, a new helper). These form **chains**: each change keeps its own branch and worktree (`make ready` takes the slug from the branch and squashes it), each stacked on its predecessor's branch, the worktree of change n+1 created from `feat/<n>` once change n is committed (only the coordinator creates worktrees: it does so from the main working copy, by absolute path, and sends the path to the same implementer with `SendMessage`). One implementer may write the changes in order, continuing in each new worktree, with its own commit series and message file per change. The chain is reviewed once over `<chain base>..<tip>`, checked once on the tip (§3) and queued in order with `AFTER=<predecessor slug>` (§4).
   - **Shared file** — plans touching the same code or the same current-state page can conflict at merge. A decision is not a shared file: one decision is one `docs/decisions/D<n>-<slug>.md`, so two plans adding two decisions never conflict there. The **generated index** is the exception: it is regenerated, not merged (see §4).
4. Plans that share a **hot file** (one touched by three or more plans, e.g. `internal/lint/lint.go` or `internal/mcpserver/conformance.go`) go in **one sequential chain**, not in parallel waves: each rebase there is a real conflict, and resolving it costs more than the time saved.
5. Emit **waves**: independent roots with disjoint code file-sets run in parallel; dependency chains run internally sequential but in parallel with each other when their file-sets are disjoint. One change per entry of the plan's `## Changes` section; entries of one plan that depend on each other run as a chain.
6. State the wave plan to the user before spawning (spawning N subagents and queuing N changes for `main` is outward-facing).

## 2 — Delegate each plan to a coding subagent

One change entry of a plan → one coding subagent → one worktree (a chain's entries may go to one subagent, in order, each in its own worktree: the spawn prompt names the entries, and the coordinator sends each next worktree's path when it creates it); the mandate implements the WPs of the entries named only. **No client gives isolation for
free**: every one of them shares the filesystem with its own subagents, so the
coordinator creates the worktree first and puts its absolute path in the
mandate.

```bash
make worktree-add SLUG=<slug>     # fetches upstream (origin when there is no upstream remote), branches feat/<slug> from its main
# a chain's next change, once its predecessor is committed (absolute path, from the main working copy):
# git worktree add <repo>/.worktrees/<slug> -b feat/<slug> feat/<predecessor>
```

`.worktrees/` is git-ignored, so a worktree never shows up as untracked noise.
Never run two subagents in the same working copy. Worktrees branch from fresh
`upstream/main` (`origin/main` without an `upstream` remote), or from the predecessor's
branch once its change is committed, in a chain, so each subagent sees the code it builds on.

Spawn the `cartographer-plan-implementer` subagent (`.claude/agents/`) with `Agent`
and `subagent_type: cartographer-plan-implementer`, in the background: it already carries the mandate below and a fixed
≤10-line report, so the spawn prompt is just the absolute plan file path with the words
`maintainer mode, plan file given by the user`, and the absolute worktree path (a chain's first change; the next ones are sent to the implementer as they are created). `isolation: "worktree"` is available, but pass the `make worktree-add` path
explicitly. Without the agent, pass the mandate inline.

Canonical mandate (self-contained — the subagent never sees this conversation):

- Work **only** inside the worktrees named in this mandate; every command runs there. The tools inherit no working directory from this conversation, so pass it explicitly: `git -C <path>`, `make -C <path>`. Sibling subagents are active on other worktrees: never revert or touch their files.
- Without the words `maintainer mode, plan file given by the user` in this mandate stop: nothing is implemented.
- Read the plan file.
- First resolve every anchor of the change (a file path plus a symbol in it) to `file:line` on the worktree's base, then implement **all** WPs exactly, from those lines; do not re-explore from scratch. An anchor that does not resolve is a stale plan: implement what is still unambiguous, then stop and name the anchor in the report; never guess. A plan may still carry `file:line` pointers and criteria without a kind or an id: such a pointer is the anchor of the symbol on that line at the commit the plan's `Verified against main: <sha>` line names (`git show <sha>:<file>`), found again on the base (no such line: an unresolved anchor); a criterion without a kind is `test`, and a criterion without an id is read as it is written (no `AC:` line for it).
- Before editing under a directory, read the `AGENTS.md` of that directory and of each parent up to the root, if your client has not loaded it (only Claude Code loads an area file on its first read of a file there): the recurring review findings are lines in those files.
- Docs and the decision file describe what this change does, never the behaviour a later change of the plan will add.
- An absolute path in a test is built with `t.TempDir()` or `filepath.Join`, never a POSIX literal: the Windows leg of `make check-hosted` runs the test.
- Edit files with the edit tool or a script, never `sed -i`, whose flag differs between the BSD and GNU tools (`TestNoSedInPlace` refuses it in a script, a workflow or a recipe).
- Right after committing, run `scripts/pr-triage.sh` from the worktree (it measures committed state only; `TRIAGE_BASE=<predecessor>` in a chain, `TRIAGE_BODY` the message); past the size cap stop and propose a split by work package before you report. The coordinator's run on the tip (§3) stays.
- Before reporting, run `make guards MSG=<the message file>` from the worktree (the cheap repo guards of the packages you touched and the message's commit-lint: `scripts/guards.tsv`); a failure is fixed on the branch, a route that answers 75 (build host busy) is named in the report, never retried in a loop.
- Write the tests in the plan's "Tests" section; the test that proves a `test` criterion carries the criterion's id (`AC-<plan id>-<n>`) in a comment on or right above it.
- **Same session**: update the docs per each line of the "Closing" section's docs delta that names this change (a line without a slug belongs to the plan's last change) and `docs/index.md` §Documentation maintenance rules, and, if the Closing section names one, add the pending decision file with `make decisions-new SLUG=<slug> TOPIC=<topic>` (`docs/decisions/D-new-<slug>.md`, cited as `D-new-<slug>`: the lander numbers both); never regenerate `docs/decisions.md` (the release PR does, D328). Every trap you hit is fixed where it bites: a test if it can be checked, a comment next to the code otherwise (D214).
- The targeted tests of the packages it touches while iterating, never a check that waits for a shared build host. Never `make check-hosted`: the coordinator runs one on the tip beside the review (§3), and the report names the targeted runs. Not `make gate` and not e2e: the lander gates the whole train once, in CI, every leg `main` runs (D2040).
- Commits on `feat/<slug>` (the branch already exists in the worktree), Co-Authored-By trailer; the coordinator squashes them into one when it queues the change. A review fix round **adds commits, it never amends**: the next round diffs `<reviewed commit>..HEAD`, and an amend rewrites the commit it names.
- Write the change's commit message to `<worktree>/../<slug>.msg` (outside the tree): the title the plan gives (a conventional commit; its scope is one `scripts/pr-triage.sh --title-scopes` prints, or none), a body with the why (the plan stays private), one unwrapped `type(scope): ...` line per further WP, `Closes #<n>` for an issue the plan names and this change finishes, `Refs #<n>` for one a later change finishes, and in the trailer block (the last paragraph, after a blank line) one line per acceptance criterion of the change's WPs, `AC: <criterion id> <kind> <the sentence>`, at column 0.
  A `fix` ends with a `Found-by: <value>` line per defect (a value of `scripts/found-by.tsv`) and an `Introduced-by: <ref>` line per change that introduced one (`CONTRIBUTING.md` §Pull requests): as the plan or the mandate gives them; otherwise `Introduced-by:` is the commit `git log -S` or `git blame` on the defect's lines names, or `unknown`, never a guess, and a `Found-by:` nobody gave is asked for in the report. Never a `Cost:` line: the coordinator writes it.
  The message, commits and any test fixture carry placeholder names only —
  never a KB, host, user or project from a real setup (D259, `AGENTS.md`).
- Never push, queue or open a PR: that is the coordinator's (§4).
- Report `git diff --stat` vs the branch's base, the targeted runs, the message file path, `anchors: <n> resolved` (naming any that did not resolve) and `criteria without a test: <ids or none>`.

## 3 — Review (coordinator GATE — never skip)

Once per plan, on its tip (D2040): a chain of changes is reviewed and
checked (`make check-hosted`) once, over the range from the chain's base, never change by
change; a fix round adds commits on the branch of the change it concerns and its successors are rebased
(`git rebase --onto <fixed branch> <old predecessor tip> <successor>`).
A defect is fixed in the change where the review asks, the last one included: the chain lands
together, as one unit judged by its tip's pre-check (D2304).
The coordinator starts one `make -C .worktrees/<slug> check-hosted` on the tip, in the
background, when it starts review round 1; the implementers never run it. A fix round runs
targeted tests only; the rule, in one wording (the check of a fix starts when it lands and overlaps the coordinator's read):
a fix that changes any non-test, non-doc file gets one more hosted check; the change is queued only after a green hosted check of the last such commit (a doc is a Markdown file under `docs/`; a test is a test file) (D2311). Queue (§4) only on it.
`scripts/pr-triage.sh` run in the tip's worktree (branch mode; `TRIAGE_BASE=<chain's base>`)
gives the
tier; the procedure is `cartographer-review-pr` §3–§5 on the branch, with the coordinator on the verifying
side and the implementer on the author side. Trust the disk, not the
subagent's report — report text can be garbled or compressed.

- **Light tier**: the coordinator reads `git -C .worktrees/<slug> diff <base>..HEAD` itself; one round.
- **Standard and full tier**: spawn the reviewers of the tier (`cartographer-review-pr` §3:
  `cartographer-contract-reviewer`, plus `cartographer-security-reviewer` on full) on `.worktrees/<slug>` (round 1,
  plan = the plan file), verify its findings per `cartographer-review-pr` §4, and send the
  **verified** findings — never the raw report — to the implementer that wrote
  the change with `SendMessage` to its agent id. The fix mandate: add commits on the branch,
  never amend; answer each finding; one report line per finding. Repeat per
  `cartographer-review-pr` §5: every verified finding that is cheap goes in ONE fix round,
  whatever its severity; a second round (a reviewer on `<reviewed commit>..HEAD`) runs only if
  round 1 had a verified `high` or `medium`, else the coordinator reads that range itself (the
  shortcut is only on a maintainer's change, known from round 1's triage, not from the Role
  line of a branch-mode run; every other PR, contributor or bot, gets the round. The coordinator
  first runs `TRIAGE_BASE=<reviewed commit> scripts/pr-triage.sh` on the range: any
  supply-chain or invariant-area file in it, or a tier above round 1's (light < fast < standard < full), means a reviewer round
  runs anyway, with the security reviewer on full tier); round 3 only if round 2 still has a
  verified `high` or `medium`, and a later round spawns only the reviewer(s) whose finding it
  re-checks; at most three rounds. A `low` not fixed is a follow-up line in the message body or a `bug` issue
  with `Found-by: review`. The queue (§4) comes after the last round.
- **Fast tier** (`scripts/pr-triage.sh` prints `Tier: fast`: a maintainer's change of 51 to 150 production lines that
  matches no path row with a tier floor in the profiles, so no invariant area and no supply-chain file, touches nothing under `docs/decisions/`
  and holds no binary file; `cartographer-review-pr` §1): one contract-reviewer round with the hosted check beside
  it, its lows fixed in one pass, then the triage on the whole change again: still `fast`, the coordinator reads
  `<reviewed commit>..HEAD` and queues (§4); no longer (a supply-chain path, a decision, over 150 lines) or a verified
  `high` or `medium`, the change leaves the lane and gets the rounds of its tier.
- **The usage test**: a triage line `Usage-test: required — <paths>` on the tip (the CLI, a client, the
  provisioning, an installer or a bundled skill) means the change is tried on its built binary after the
  last review round and before it is queued: `cartographer-review-pr` §Before opening your own PR, or
  queuing a change, step 3 (a chain once, on its tip); a FAIL goes to the implementer like a finding.
- **What the coordinator reads**: the triage, the verified findings, the ranges of
  the reviewer's invariants line (full tier), and supply-chain hunks whole.
- After the last round the coordinator records the review: `REVIEW="<tier>, <n> rounds"`
  at queue time (copied into the train PR), and the `pre-existing` findings as `bug`
  issues, each with a `Found-by: review` line and, when `git blame` names the change, an
  `Introduced-by: <ref>` line, which the fix copies (`CONTRIBUTING.md` §Issues). It
  appends the change's cost to the message file, one line
  `Cost: impl <n>k, review <n>k, rounds <n>` summed over the rounds from the usage its client
  reports with each subagent's result (`?` for a figure it does not show, no line when it shows none).

## 4 — Queue in order

Maintainer mode only.

1. Read the message file (§2): the title, the why, the body lines and `Closes`/`Refs`.
   A change over the size cap that cannot be split carries a `Size exception: <why>` line.
   `make ready` refuses a `fix` without its `Found-by:` and `Introduced-by:` lines, and a `Cost:` line of another shape (`scripts/trailers-lint.sh`).
2. `make -C .worktrees/<slug> ready MSG=<message file> REVIEW="<tier>, <n> rounds"` (and
   `USAGE="pass, <n> entries"` or `USAGE="waived: <reason>"` when the triage says `Usage-test: required`,
   §3), plus
   `AFTER=<predecessor slug>` in a chain (queue the predecessor first; a predecessor queued
   again means its successors are queued again too). It squashes the branch into one commit,
   checks it as `pr-title` and `plan-gate` would, pushes `ready/<slug>` and starts the
   lander if none runs here. No rebase by hand: the lander cherry-picks onto the `main` of
   the moment, numbers the pending decisions, holds `feat`/`perf`/`refactor` and breaking
   changes in the release freeze (D1384), and gates the train once. A chain lands whole,
   in one train: a held or frozen change holds all of it.
3. Follow it with `make land-status` when the user asks, never in a loop: the lander runs
   in the background and its log is in its state directory. To learn the outcome without polling, run `scripts/land.sh --wait <slug>` in the background: it exits 0 when the change landed and 1 printing the reason of `failed/<slug>` when it was rejected.
4. A change the lander rejects is on `failed/<slug>`: `git log -1 origin/failed/<slug>` says
   why (a conflict with `main`, a red gate the bisection pinned on it, a decision cited but
   not added). Rebase the branch on `origin/main` in its worktree, fix (through the
   implementer for a red gate, with the failing tests from the gate log), then the
   hosted-check rule of §3 (a fix that changes a non-test, non-doc file needs a green
   hosted check of it, D2311), then `make ready` again. A rejection blocks the whole chain: its other changes stay
   queued, and land with it once it is queued again. A rejection or a stale pre-check that
   needs no code change (`main` moved, a flaky red) is `make requeue SLUG=<slug>` (`FIRST=1`: first
   in the queue, no window): it rebuilds the change and every change after it on the current
   `main`, same message and queue place, and a fresh pre-check. A conflict that is not a clean append →
   **STOP** and surface it to the user.
5. A change that cannot be queued when the session ends (size triage, a decision, a failing check) is parked, never left in a worktree: `git push origin <branch>:refs/heads/wip/<slug>` and one `needs-maintainer` issue naming what blocks it; `make unlanded` lists it, and `make ready` deletes `wip/<slug>`.

## 5 — Close-out

Once the train PR is merged (`make land-status` no longer lists the change), a commit
that says `Closes #<n>` has closed its issue — verify `gh issue view <n> --json state` is
`CLOSED`, then `make worktree-rm SLUG=<slug>` from the main working copy. Report which
plans landed, which wave is next, and any plan flagged as stale-vs-`main` (per
`CONTRIBUTING.md`: stop and tell the user rather than guessing).

## Explicit gates (never auto)

A maintainer's standing policy, kept outside this repository and stated in the session, may hand the gates below except Review to the coordinator; the coordinator then follows it and reports each gate it passed.

- **Review** of every change (§3).
- **Non-append conflicts** during a rebase after a rejection — hand back to the user.
- **`make ready`** — act only on an explicit user decision or a standing approval.
- **Supply-chain files** (the `process` row of `scripts/profiles.tsv`: CI workflows, installers, the release pipeline, bundled skills, agent-instruction files, the Makefile, `scripts/`) — the user reads those hunks and decides that the change is queued; a standing approval does not cover it.
- **`make worktree-rm`** — it runs `git worktree remove --force`, which discards uncommitted work: confirm the change landed and the slug is the right one first.
