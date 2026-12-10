---
topic: data-plane
---

# D2693 — kb_repair writes the missing index of an expanded folder

**Decision.** `expanded_missing_index` carries the fix `write_index_stub` (Field = the folder id `map/dir`). An explicit `kb_repair` writes an `index.md` stub into the folder, under the folder's own name, listing its direct pages; the check stays out of the unattended repair (`AutoRepairSafe` false).

**Why.** The finding had no remedy reachable over MCP: `concept_write` refuses the reserved `index.md` and a non-canonical folder id, `index_patch` handles only root and Map indexes, and the repair skipped the check. A stub is new content in a place the author did not choose, so it is applied only when someone asks for it.

**Alternatives rejected.** Making the check auto-repair-safe: it would add pages nobody asked for. Renaming a legacy folder to a slug: it changes ids and links, which is `concept_move`'s job. Letting `concept_write` accept `index.md`: it would open the reserved name to every writer.

**Consequences.** The repair never overwrites: a folder that already has an `index.md`, or a sibling `<dir>.md` (which would make `expanded_ambiguous`), is skipped with the reason; a symlink on the path, or a directory entry whose case differs from the asked name, is refused. A folder with assets only gets a bare Index stub. A change to the stub's shape has to keep the listed pages out of `orphan` and `index_incomplete`.
