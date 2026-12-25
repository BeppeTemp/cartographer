---
topic: control-plane
amends: D907
---

# D-new-unattended-repair-holds-role-types — An unattended repair holds back the value_case_variant fix of a type an access rule selects by (the case fix of unknown_type is still applied by check "*" and by the Surveyor's doctor)

**Decision.** A `value_case_variant` fix of `type` is held back when a role rule of the KB, of a token or of a proxy group, selects by that type in any case. Only a `kb_repair` that names `value_case_variant` (alone or in a list), without `unattended`, applies it: the write path, the background repair and `check: "*"` leave it. A caller with nobody reading the plan passes `unattended: true`, a public argument of the tool: `cartographer kb repair --apply` and the mechanical step of the `cartographer-kb-doctor` skill do. A repair that leaves some out says how many and why (`held_back`), and the lint finding says an access rule selects by the type; neither names a rule, a role or a token.

**Why.** Role rules match a type byte for byte, so changing the case of a type changes who can read or write the page, and counting spellings across the KB is not a statement of who should. The cost: such pages keep two spellings until a person repairs them, and an agent that names the check and omits the argument is not stopped. The argument and this rule are a deviation from the plan, which expected no new tool argument and no decision file.

**Alternatives rejected.**
- Let `check: "*"` apply it: `kb_status` suggests that call, so an agent following the server's own advice would change access without a word.
- Hold the fix in every `kb_repair`: an operator who means to unify the type would have no call that does it.
- Hold it only in the server's own repairs: `kb repair --apply` and a doctor session are unattended too, and reach the server as ordinary tool calls.
- Match role types case-insensitively: it widens or narrows existing grants for every KB, which is an access change of its own.
- Leave `value_case_variant` on `type` out of every automatic repair: it would leave a plain KB, with no role rules, split for no gain.

**Consequences.** A new unattended caller of `kb_repair` has to pass `unattended: true`. A new source of role rules has to be counted by `TokenStore.SelectedTypes`, which the lint cache key includes since the rules reload without a file of the KB changing. The hold covers `value_case_variant` only: the case fix of `unknown_type` is unchanged. `kb repair --apply` repeats the call without the argument against a server that refuses it.
