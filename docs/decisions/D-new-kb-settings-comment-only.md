---
topic: data-plane
amends: D903
---

# D-new-kb-settings-comment-only — A comment-only realignment of a KB's settings.yaml commits nothing

**Decision.** A KB's `settings.yaml` is realigned only when the realignment changes meaning — a
removed key, a reset `Off` value, a moved or reordered key. A file that would only change the
schema's comments — gaining them, dropping the comment of a retired key or refreshing an old
wording — is left as it is: no write, no commit, no push, no log line. The rule lives in
`realignSettingsLocked` (`internal/kb`), so every path that realigns a KB's settings — the mount, and
the re-run after a pull that replaced an unpushed realign — goes through the same gate.

**Why.** A KB's file is the operator's: a person writes it by hand, copies keys from
`cartographer config --all`, or uses the file `kb create` wrote. The schema's comments are a
convenience, not a setting; rewriting a file for their sake alone puts a commit in the KB's history
on the first start that nobody asked for, and on a read-only remote that commit cannot be pushed, so
`sync_status` reports a push failure for a change that should not have existed. The server YAML
already follows this rule (`config.RealignServerFileKeeping`: nothing is done to a file that only
lacks the comments); a KB's file now follows it too, and its commit is the only backup, so a commit
that changes nothing is pure noise.

**Alternatives rejected.**
- Keep committing for the comments alone, as D903 said: one commit per KB at the first start after
  the upgrade, a push failure on a read-only remote, and a log line for a file nobody changed.
- Write the file but commit nothing: a write that changes nothing still dirties the tree, which then
  needs a commit to keep clean — the same commit under another name.
- Put the rule in `realignKBSettings` (the mount path) instead: the pull path re-runs the realign
  itself after a remote replaces an unpushed realign (D2732) and would commit again; the rule belongs
  in the one function both paths share.

**Consequences.** D903 §Consequences is amended: the first start of a new version commits a realigned
`settings.yaml` to each KB that holds a removed key or a reset value, not to a KB whose realignment
would only change the schema's comments. A clone that already holds an unpushed comment-only realign
commit from an earlier binary keeps it and pushes it once; nothing drops it. A substantive realignment
still rewrites the file whole — the removed keys gone, the comments in — in one revertible commit, so
the pull-path re-run
(D2732) still finds work to do. A future change to the realign rule must keep the gate on
`Report.Substantive()` inside `realignSettingsLocked`, not in its callers, and must keep the error
cases: uncommitted edits are still an error, and a KB that is not a git repository still an empty
report.
