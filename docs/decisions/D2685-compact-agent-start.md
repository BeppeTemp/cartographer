---
topic: control-plane
amends: D1097, D1110, D1183
amended_by: D2731, D2779
---

# D2685 — The agent's start names at most 50 KBs; the rest is on demand

**Decision.** The operating guide of `initialize` and the managed block name the first 50 KBs the caller reads, in the order they render them, and then one sentence: how many more KBs are mounted, that `kb_guide` with `kb: <name>` returns one KB's whole guide, and that a routed call naming no `kb` is refused with the names of all of them. For the KBs past the 50 nothing is read or rendered (no maps, no `instructions.md`). The cap is a constant, fixed, not a setting (no key, no environment variable). With 50 KBs or fewer both texts are byte for byte what they were. The count of "more" is of the KBs the caller reads (D1096). The `kb` argument's description, still fixed and free of any KB name, now says "Target KB: a name from the KB list in your instructions; for others, call `kb_guide` or any tool without `kb` to be told the names" (amends D1183). The provisioned entry paragraph is not touched. Amends D1097 (the guide is no longer one routing paragraph per KB without limit) and D1110 (its cap bounds one KB's text; the sum is now bounded by the cap on the KBs, the curated text of a KB past it is not sent).

**Why.** The start of an agent must not grow linearly with the KBs mounted: at 300 KBs it was measured at 223 KB. The measurement below says which surfaces grow.

**Alternatives rejected.** A setting for the cap: one more number to explain, and the deployments that need it are the ones that do not read documentation. A new `kb_list` tool: it would add a tool to every `tools/list` to say what the refusal of a call without `kb` already says. Shrinking the text per KB: it does not change the slope.

**Consequences.** A deployment with more than 50 KBs sees its guide and its managed block change once (the block through the next `sync`); at 50 or fewer nothing changes. A KB left out of the text stays bound and reachable. `kb_guide` for a KB past the cap does not say it was already sent in `initialize`. The relations line of the guide is decided from the KBs rendered, not from the ones past the cap.

## Evidence

Phase A of the load harness (`go run ./test/load phase-a`), run by the maintainer on the build host (6 CPUs, 11964 MiB) with a binary built from commit `c60ebd70`, generator defaults (`instructions_share` 0.1, 200 to 2000 concepts per KB).

| Surface | 50 KBs | 100 KBs | 300 KBs |
|---|---|---|---|
| A. `initialize.instructions`, not provisioned | 25448 B | 55216 B | not measured |
| B. `initialize.instructions`, `?provisioned=1` | 339 B | 339 B | not measured |
| C. managed block | 18384 B | 33234 B | not measured |
| `tools/list` | 38058 B | 38058 B | not measured |

300 KBs was not reachable on the build host: the server was killed for lack of memory at 11.5 GiB of anonymous RSS during `initialize` (peak RSS 3056 MiB at 50 KBs and 5600 MiB at 100). The memory of the harness at that scale is a finding of its own, not an agent-start effect.

The rule (a surface grows when it is larger at the top of the range than at 50 KBs by more than 1 KiB; every surface that grows is shrunk), applied line by line on 50 and 100 KBs, the widest range that was measured:

- A grows: +29768 B from 50 to 100 KBs. Shrunk (the guide cap).
- B does not grow: 339 B at both. Left alone.
- C grows: +14850 B from 50 to 100 KBs. Shrunk (the block cap).
- `tools/list` does not grow (38058 B at both): the routed `kb` argument is fixed (D1183).

Since A and C both grow, both caps are kept.

## Target

Confirmed by the maintainer on 2026-12-06: cap of 50 KBs; at 300 KBs the guide of a non-provisioned connection is at most 24 KiB and at most 512 bytes larger than at 50 KBs; the managed block has the same two bounds; the provisioned entry stays at most 400 bytes.

The target at 300 KBs could not be measured on the build host (memory, above). The "After" figures are taken at 50 and 100 KBs: with the cap the size at 100 KBs is the size at 50 plus the sentence, and so it is at 300, which unit tests pin on the rendering (`TestRenderGuide_CapBudget`, `TestBlock_CapsTheKBsAtFifty`). The end-to-end check at 300 KBs stays manual and open until the harness fits in the memory of a host.
