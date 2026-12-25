---
topic: control-plane
---

# D-new-map-description — A Map takes a one-line description

**Decision.** `map_create` and `map_update` take an optional `description`, stored in `_map.md`: one
line, at most 140 characters counted in runes after trimming, no control character or line
separator. A longer or multi-line value is refused with a message that names the limit; `""` removes
the key. A preset carries it as `map_description`.

**Why.** An agent sees the names of the Maps and not what each is for, so it guesses where to write.
`map_list` and the Atlas Map panel already showed the key, but no tool could write it. It is a
signpost: the long explanation belongs in the Map's `index.md`.

**Where it is shown.** On request only: `atlas_overview`, `map_list`, the `kb_guide` of one KB and
`GET /kbs/{kb}/overview`, which the Atlas rail draws, each only for a Map the caller sees. The `initialize` text and the managed
block keep the Map names alone: they are paid at every session start for every connected KB (D1182,
D1316). `kb_guide` gets the descriptions through `contract.GuideKB.ArchiveNotes`, which only it
fills, so one renderer and one source of the Map names remain. A hand-written value over the limit is
shown cut at 140 with `…` after its first line, except by `map_list`, which returns it whole.

**Alternatives rejected.**

- The descriptions in the managed block or in `initialize`, also only for a KB with few Maps: a
  size rule in the session start.
- A second tool or a `kb_guide` argument for them: `kb_guide` already has one entry per KB.
- A lint finding for a missing description: there is no deterministic fix, existing KBs would be
  nagged, and a contract adds rules only on the author's word (D907).
- Reusing a preset's own `description`: it is a sentence about the preset, often over the limit, and
  it holds that YAML key.

**Consequences.** No migration: an existing KB is unchanged. The key is not part of the lint contract,
so changing it needs no reason. A value written by hand is not checked. The two new arguments and
their clauses raise the agent `tools/list` budget (D285) to 35150 bytes at 1 KB and 44600 at 9 KBs.
`initialize` is now a part of `kb_guide {}` rather than the same text: `kb_guide` stays the whole
guide (D1100) and only adds the descriptions.
