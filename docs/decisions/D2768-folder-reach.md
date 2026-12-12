---
topic: sync-provisioning
---

# D2768 — a binding's exclude also withholds a trade or transversal KB from its folder

**Decision.** `exclude` of an explicit workspace binding removes, besides the KBs that came by lineage, the declared trade (D2593) and transversal (D2410) KBs it names, for that binding's folder only. The folder's projection carries none of the excluded trade KB's artifacts, and the bridge session of the folder names it neither in `kbs=` nor in `readonly=`. An `exclude` entry that matches no lineage, trade or transversal KB of the binding is a `sync` warning, never a failure.

**Why.** A trade or transversal KB reached every folder with no way to keep it out of one, so people bound ancestors and siblings by hand and mixed clients. The binding already holds the folder's decisions on this machine and `exclude` already means "never this KB here", so widening its meaning needs no new key and no change to a KB. The user-level instructions block is written once for every folder and cannot be per folder: it stays as it is. The cost is that an excluded KB's instructions are still read from the user-level block.

**Alternatives rejected.** A new key per kind (`no_trade`, `no_transversal`): two keys for one intent, and a person would have to know which kind a KB is. The provider-level `exclude`: trade and transversal KBs exist only in workspace scope and are never added to a provider binding, so it has nothing to remove. Silently ignoring an unmatched entry: a typo would withhold nothing and say nothing.

**Consequences.** Amends D2400 ("`exclude` removes only KBs that came by lineage" becomes: it also removes trade and transversal KBs), D2593 and D2410 (a binding can withhold the KB from its folder; the user-level block is outside any folder). `--exclude` is no longer a usage error with `--no-lineage` or `--no-kb` on `workspace bind` (`connect` and `client bind` keep their checks, lineage only). In a client-roots session a trade or transversal KB is withheld only when every resolved binding excludes it. A derived binding has no `exclude`, so derived folders are unchanged.

## The folder's override line

**Decision.** The user-level block cannot be per folder, so an excluding folder's managed block carries one client-owned line, first in the block after the `@AGENTS.md` import, naming the excluded declared trade and transversal KBs and saying to ignore instructions about them from other instruction files. It is part of `InstructionsParts`, so it is inside the measured block; its trigger is a fold into the recorded `PathsSectionHash` (it depends on configuration only, so `status` recomputes the same value), and a block that holds nothing else is the line alone and goes with it. It is left out of a file git tracks (it names a KB that is not the folder's own, which a tracked file must not), and out of a file shared by providers unless every sharer has the same line (the merged block is one text, so a line only some providers' folders carry would apply to all of them; a sharer whose destination is git-tracked has no line, so a file it shares with one that has one loses the line too); `sync` says so in both cases.

**Why.** Withholding the artifacts and the session set leaves the user-level instructions of an excluded KB in the agent's context; a line in the folder's own file is the only per-folder place the client owns.

**Consequences.** The line is an instruction to the model, not an enforcement: the user-level block still names the excluded KB and its instructions, and the model is merely told to ignore them in this folder. Nothing is hidden from the folder's agent but the session set and the artifacts.

## `subtree` on a binding

**Decision.** `subtree: true` on an explicit workspace binding (`workspace bind --subtree`) joins the stored `contains` descendants (D2582) of the binding's own KBs to the folder's bridge session set, read-only. The descendants live beside the lineage in the derived state (`subtree`, keyed by seed KB, names only, cleaned on load like the lineage) and are applied when read, as `WorkspaceBinding.SubtreeKBs`: a name the binding already carries (by hand or by lineage) keeps its status, `exclude` removes one, a derived binding gets none. They are never added to the binding's `KBs`, so no projection, pull set, held KB or instruction region sees them. The bridge puts them in `kbs=` and `readonly=` (restricted to the mounted KBs); read-only is the server's, confirmed by the `Cartographer-Readonly` header, so a server that does not confirm yields no tools.

**Why.** People bound the client KBs below a team KB by hand in every folder. `contains` grants nothing and descendants carry no artifacts of their own here, so the folder needs only to read them; an overlay applied at read time keeps every write path (sync, approve, hooks) exactly as it was.

**Consequences.** The flag is on `workspace bind` only. `ExcludeMatches` counts a stored subtree name of an opted-in binding.

## `sync_pull` answers the contained KBs only when asked

**Decision.** `sync_pull` takes an optional `descendants` argument. Only when it is true the answer carries a top-level `descendants` `{names, truncated}`: the KBs the pulled KB groups through `contains`, directly or not, that the caller reads, nearest first then by name, from the same walk as the subtree search (one helper, so search and sync cannot disagree). `names` is an empty array when there is none; `truncated` is true when the cap of 64 is reached and omitted otherwise (a client reads an absent field as false). A failed walk answers `descendants_unavailable: true` and still delivers the artifacts. The field is outside `revision` and every signature; when not asked the response is byte for byte what it was, and `relations` still carries `depends_on` only. This amends D2582, which said `sync_pull` carried no `contains`: `contains` still enters no binding, closure, pull or artifact path, and the descendants are a separate field read only by a folder that opted in.

**Partial grants.** The walk lists a KB the caller reads only in part (`kbRosterVisible` counts it as readable), without a `partial` marker, and the folder serves it read-only; the lineage instead names such a KB `partial` and does not bind it. The two differ on purpose: lineage binds KBs to pull their artifacts, which a partial grant cannot (`needs_whole_kb`), while a subtree KB only needs to be readable, and what the token reads of it is all the folder sees. A KB that groups nothing for the caller (a partially read seed) answers an empty list.

**Version pairing.** A newer client against an older server: the older server refuses the argument (its dispatcher rejects a top-level argument outside the tool's schema with JSON-RPC `-32602`, `unknown argument(s) descendants for tool sync_pull`), so the client retries the same pull without `descendants` when, and only when, that error names it; the pull then succeeds as today, the subtree of that KB is unknown (never "none"), and the client says once that the server predates it (also when nothing is stored yet, never on a bare missing field with nothing stored). Any other failure of the first call is the pull's failure, never retried. An older client against a newer server never sends the argument and sees no change.

**Why.** A client that wants the subtree has no other way to learn it than a call per KB, and `relations` is the wrong place: every client reads it as the lineage to bind. Asking explicitly keeps every existing call exactly as it was and lets the client tell an older server from an empty answer.

**Consequences.** A descendant the caller reads only in part is kept in the list: it is never pulled, so D2761's reason for leaving such a KB out of a lineage (its pull answers `needs_whole_kb`) does not apply, and the token's per-KB rules apply to every later call. `truncated` is also true when exactly 64 are listed: the walk cannot tell the two apart, and the client treats both as "may be more".

## `sync` stores the subtree

**Decision.** `sync` asks the pull of each own KB of a `subtree` binding for `descendants` and stores the validated names in the derived state (`subtree`, by seed KB), with the lineage's rules for an absence: only an answered empty list removes an entry, and a failed pull, an older server, `descendants_unavailable` or an unknown KB list keep it; a seed the server refuses to the token (`forbidden`, or not mounted for it) loses its entry. A subtree binding of a provider that derives no bindings is told once by `sync`: nothing fills it. A change is printed before the apply, counted in the closing line and recorded in `last_change` with `via: subtree`. A subtree KB is never pulled, held, approved or named in instructions.

**Consequences.** `status` shows the stored subtree but, unlike the lineage, does not compare it with a live pull: its pull does not ask for descendants, so a descendant added on the server shows only after the next `sync`.

## An isolated routed session is confirmed and has one predicate

**Decision.** The routed endpoint takes `isolated=1` (any other non-empty value is a 400) and answers `Cartographer-Isolated: 1`, like `Cartographer-Readonly`, so a client that asked can tell a server that predates the parameter. For the whole request the context carries the flag and the session set (`withRoutedSet`, on the outer context before dispatch), and `kbRosterVisible` additionally answers false for a KB outside the set; an isolated context with no set answers false for every name. The history trailers (`Moved-To`, `Moved-From`) go through the same test. When `kbs` resolves to no mounted KB, the 400 of an isolated request names only the names the client sent, not the KBs the token reads. The flag is a request fact: it rides the context and is not part of the cached routed view.

**Why.** Every view that names a KB (relations, links, the connection notice) already asks `kbRosterVisible`; one extra condition there hides them all, and putting the set on the outer context means the notice and the refusals that run before dispatch see it.

**Consequences.** The guarantee covers server-generated metadata. It does not rewrite text a user wrote in a page: a body carrying `[[kb:other/id]]` is returned as written. A request that is not isolated is unchanged byte for byte.

## The surfaces of an isolated session

**Decision.** The relation views drop what is outside the set, not only what the caller cannot read: `relationViewFor` and `containsViewFor` filter `declared` and `unresolved` by the set when the session is isolated (an unresolved name outside it is not told apart from an unmounted one), the reverse scans skip a KB outside the set before inspecting it (so `relations_partial` counts none of them), the guide's relations flag is decided from those views, an ancestor outside the set is dropped from the inherited rules, a search lineage or subtree walk lists no `out_of_scope` KB and builds no bind hint, and a cross-link edge to a KB outside the set is left out. The nested call of a cross-link rewrite keeps the isolated set instead of clearing it.

**Why.** The choke (`kbRosterVisible`) already turns an outside KB into "not readable", but several surfaces name a KB that is not readable on purpose (an unresolved dependency, a bind hint, an edge state); an isolated folder asked to hear of none of them.

**Consequences.** Not isolated is unchanged byte for byte. Text a user wrote in a page is out of scope of the guarantee.
