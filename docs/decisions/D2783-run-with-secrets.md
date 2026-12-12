---
topic: skills-services-secrets
amends: D2491, D1656
---

# D2783 — A skill script runs with its secrets through `cartographer run`, which masks the exact values it resolved

**Decision.** `cartographer run <kb>/<skill>/<script> [args...]` runs a file of an approved skill of the
KB with the environment the skill's `run_env` declares, and masks the resolved secret and keychain values
in the script's stdout and stderr. The goal is narrow: a value does not enter the agent's transcript. It is
not a sandbox, and the docs say so. The declared command is a skill script, so it is gated by D1141 like any
executable file a KB ships, and it is authorized through `provisioning.ApprovalStands` on the bytes that run:
the client writes the skill into a private 0700 directory under its own directory (never under `TMPDIR`),
hashes exactly those files and asks the stored approval about that hash, so a manifest that carries an
approved hash over other bytes is refused. `run_env` is a block list of `NAME=value` in the `SKILL.md`
frontmatter (templates take `${VAR}`, `${secret:}` and `${keychain:}`; at most 32; `BASH_ENV`, `ENV`,
`LD_*`, `DYLD_*` and the token variable refused), covered by the approval hash. The binding of D2491
extends from MCP descriptors to skills: approving prints and records where each secret reference points,
and `run` checks the targets before any value is read and again on the read that reveals one (a value
fetched for a target that moved is discarded unprinted). `approve --pending` never approves such a skill.
The child gets an allow-listed environment of the caller (`LANG`, `LC_*`, `TERM`, `TZ`, `TMPDIR`), `HOME`,
`USER` and `LOGNAME` from the user database (never the caller's: the caller is the agent, and a `HOME` it
chose would let an approved tool read a `.curlrc` or a credential helper it wrote and print the secret into a
file; no lookup refuses the run, with no fallback; the private directory, the script's working directory, is made under that same home), a fixed `PATH` and the entries, no controlling terminal and its own session.
Arguments and stdin are the caller's and are not approved. Exit codes: the script's own, `125` a refusal
before anything started, `126` and `127` a script that cannot start, `128+n` a signal; not on Windows.

**Masking.** Each stream has a writer that replaces every occurrence of a value, and of its value without a
trailing `\r\n`, with `<redacted>`; the lines of a multi-line value of 8 bytes or more are masked too. It
emits what cannot start a value at once and holds back only a tail that is a proper prefix of one. The held
tail is flushed through the replacement at a normal end and dropped on a signal or a kill; a timer never
flushes it, since that would print a prefix of a secret. A resolved value shorter than 6 bytes refuses the run:
masking it would match ordinary text and tell a reader what it is; the minimum applies to the form the writer
masks too, the value without its trailing `\r` and `\n`. A signal that arrives while the values are read
cancels the read and ends the run as a signal. The limits are exact-value ones: a
transformed value, a value split between the two streams, a value written to a file or sent out, and
output of a process that outlives `run` are not caught.

**Folded in.** The same plan adds, as other changes, `env:NAME` and one `os:<darwin|linux|windows>` in
`requires` (evaluated on the client at each sync, entries ANDed, a side that does not know the machine reads
them as unmet or `unverified`), and an observation for an agent `tools` list written in another client's
vocabulary. The neutral `capabilities` vocabulary is out of scope. What changes in D1656 is the `requires` grammar of a
skill, an agent or a hook: it gains `env:NAME` and one `os:<darwin|linux|windows>`, which the capability
table of that decision does not judge (the client evaluates them on its own machine).

**Why.** A script that needs a credential is the common case an agent meets with a shell and no MCP, and
the alternatives either put the value in the transcript or make the agent ask the user to paste it. The
approval already exists for what runs on this machine (D1141) and for what a secret reference points at
(D2491); reusing both keeps one consent model. Hashing the bytes written, not a field of the manifest,
closes the gap between what was approved and what runs.

**Alternatives rejected.**

- Exec the script directly with no output masking: the value reaches the transcript the moment the script
  prints its environment or a failing request.
- A sandbox (namespaces, a separate user): not portable to the clients' machines and a promise this
  command cannot keep; the threat model is a transcript, not a hostile script.
- An arbitrary command line with secrets injected: unapproved code with the user's secrets; a declared
  skill script is the unit the approval can bind.
- Masking by substring or by fixed width: either misses a split value or hides ordinary text.
- Flushing the held tail on a timer: it would print a prefix of a secret for a stalled stream.

**Consequences.** A skill that cites a secret is approved per item and again when its script, its
`run_env` or a target changes. The masking cannot be extended to a transformed value without a different
mechanism. A change to the allow-list, the minimum length or the exit codes is a change of this decision
and of `docs/configurator.md` §`cartographer run`.
