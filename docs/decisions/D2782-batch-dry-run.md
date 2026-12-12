---
topic: control-plane
---

# D2782 — concept_batch previews through the real write path and binds the touched pages

**Decision.** `concept_batch` takes `dry_run: true`: the call goes through the real handler, the write gate and the repair-on-write, and `gitWrap` then restores the tree to `HEAD` instead of committing. The dry run returns the real results plus `dry_run: true` and a `plan_hash`; a later call that passes `plan_hash` is refused as `stale_plan` if a page it touches changed, was created or was deleted.

**Why.** A client that assembles a large batch learned whether the write gate accepts it only by writing it. Running the real path up to the commit, and not a second validator, makes the outcome identical by construction.

**Alternatives rejected.**

- Reusing `Tool.WritesNothing` for the preview: it makes the write veto skip the call, the opposite of what is wanted. A new field, `Tool.Previews`, keeps the preview visible to the hooks.
- Extending `gate_check`: it judges what is on disk against its own baseline, the dry run judges the findings a hypothetical write introduces against `HEAD`. Different question, so neither calls the other.
- A hash over the operations or the whole KB: the caller resends the operations, and an untouched page that changed is caught by the gate on the real call anyway. `plan_hash` binds the pre-state (content hash or `absent`) of the touched ids only.
- Syncing before the preview: it would pull, rebase and commit external changes, all durable. A preview skips them and refuses a tree that is not clean; a remote that moved on is caught by the real call's sync and by `plan_hash`.

**Consequences.**

- The `write_veto` request gains an optional boolean `dry_run`, present only when true: additive in hook protocol 1. The hook is consulted and told; a deny applies to the dry run as to the real call.
- The audit pair of a dry run is `read_only` with the resource `dry_run: true` and no commit sha, so no entry claims a write.
- `dry_run` and `plan_hash` join `lint.ToolParamFields`: a frontmatter key with either name is refused, as for every tool parameter.
- Previewed pages are on disk, visible to lock-free readers, until the restore, the window a refused write has today. The restore stays in `gitWrap`, under the lock; no hook runs there.
- Not `kb_repair`'s `dry_run` (default true) nor the hook's `mode: dry_run`.
- `dry_run` and `plan_hash` are refused frontmatter keys (`lint.ToolParamFields`): an existing page that already uses either name now raises `tool_param_field`, and a write of it is refused until the key is renamed.
- The restore (`reset --hard`, `clean -fd`) keeps git-ignored files, so a dry run whose target path is ignored is refused (`git check-ignore`) rather than previewed. A panic in the handler, the regeneration or the gate restores the tree through a `defer` in `gitWrap`; a restore that fails is answered as an error and the audit completion carries the resource `dry_run_restore_failed`.
