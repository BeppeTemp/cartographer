# KB inheritance: `descent`

A KB that depends on others (`depends_on`, `docs/kb-relations.md`) is bound together with the KBs it can read. A reader of a descendant who cannot read an ancestor does not see it: the ancestor is absent for that caller. The ancestor decides whether that stays so, by `descent` in its own `settings.yaml` (the key is listed in `docs/data-plane.md` §The KB's own settings).

## `descent`

`descent` takes one of two values, `full` (the default, also when the key is absent) and `projected`.

The consent belongs to the ancestor and is never implied: whoever declares `depends_on` on a KB must not, by that alone, show its rules to people who cannot read it. A value that is neither `full` nor `projected` is one `settings_findings` entry, the key is left out and reads as `full`.

Like `depends_on` and `branch`, `descent` is read **only from the `settings.yaml` committed on the remote's default branch** (`KB.Descent`): `projected` on a working branch changes nothing until it reaches the default branch. The read is the same memoized read as `KB.Relations` (same commit, same bound on its age), a git failure is an error and never `full`, and the working copy's value is parsed and shown only (`Settings.Descent`). `KB.DescentAt` reads a given ref.

## What `sync_pull` carries

`sync_pull` answers with the KB's ancestors in `inheritance` (`kb.AncestorChain`, `docs/control-plane.md` §MCP API): each entry is `full` when the caller reads it, `projected` when the caller does not and the ancestor consented (`descent: projected`) or it is reached only through a projected one. A KB the caller cannot read and that does not project is absent, byte for byte as if it were not mounted; a git failure of such a KB only leaves it out. A projected entry carries the ancestor's `instructions` artifact in the brief rendering, with the skills it marks as inheritable (`inherit: true` at the top level of their `SKILL.md`), signed by the ancestor, and nothing else.

## Precedence along a lineage

A KB and an ancestor of it no longer collide (D171 held for any two KBs): when both declare a skill of the same name, the nearer one wins, and the other is **shadowed**. X wins over Y only if Y is an ancestor of X, read from the `parents` of the `inheritance` field each pulled KB reports (`provisioning.Chain.Dominates`; the KB itself wins over every entry). The smaller depth does not decide: two KBs neither of which depends on the other, siblings of a diamond for one, still collide and the projection is refused as before. A server that sends no `inheritance` gives no precedence: D171 holds as it did.

`provisioning.ResolveInheritance` runs on the artifacts one projection receives, after `knowledge_bases.<kb>.artifacts: false` has dropped an opted-out KB's (a KB that installs nothing shadows nothing) and before the merge, in `sync`, `status`, `client bind` and `doctor` alike. Only skills are shadowed: an agent, a hook or an MCP descriptor that two KBs of a lineage both declare stays a collision and the projection is refused, because nothing that runs code is replaced silently. Bundle and plugin artifacts are never dropped by it. `sync` and `status` name each shadowed artifact and the KB that shadowed it among the issues of the run.

A projected ancestor's marked skills (`docs/control-plane.md`, `sync_pull`) join the projections of the KB whose pull carried them, with source `kb:<ancestor>` and the ancestor's signature: they are verified against the pins of that KB and installed, or held for `approve --kb <ancestor>` when they need an approval, like any KB's. The ancestor is unreadable to this server's caller and in no binding, so its operator never pinned its key here: a signed projected skill whose key is not pinned fails closed, with the `--pin-key <ancestor>=<public key>` hint of any unpinned KB, and nothing installs from it. What a carrier with `artifacts: false` carries is not installed either, and the same ancestor artifact reached through two carriers must have one signature and one content hash, or the pull fails. `approve --kb <ancestor>` finds a held projected skill although the ancestor is in no binding. A projected artifact is accepted only inside a chain entry that is projected, with source `kb:<entry name>` and kind `skill` or `instructions`; another one fails the pull of that KB. A pull answered with `inheritance_unavailable` is a failed pull of that KB: the projections that hold it keep their state, and nothing is written from a partial chain. `doctor` does not report such a skill as `unbound-residue` although its source is in no binding; offline, when the candidates cannot be pulled, it still does.

## Directives, locks and the order of the block

The same rule settles a session-global directive (D183). A key two KBs declare with different values no longer refuses the projection when one KB depends on the other: the nearer value stays, and the client removes the ancestor's line from its instructions after the signature check (`provisioning.MergeArtifactsPrecedence`, `WithoutDirectiveLines`; the artifact is rehashed, as `WithoutSkillsLine` does). Two KBs neither of which depends on the other still collide, as does a key a locked KB declared (below). `MergeArtifactsStrict` stays as D171 and D183 wrote it.

A KB opts in to a **lock** with `<!-- cartographer: rules: locked -->` on the leading lines of its `instructions.md`, with the other opt-ins (`preamble: none`, `block: full`). Its curated text then goes in the block like a `block: full` KB's, behind a scope sentence saying it holds over every KB that depends on it, and none of its keyed directives can be overridden: a descendant that declares another value for one is a refusal naming both KBs and the key. The marker is also the second leading comment line of the generated section, so the client can tell without the curated text. Prose is not compared; only a keyed directive can be.

The region of a KB comes after the regions of the KBs it depends on, whatever order the binding gives, so the later, nearer text reads as the more specific. One function (`provisioning.OrderSections`) decides it, for the block one provider writes and for the block several providers sharing one file merge into (`MergeInstructionsParts`, D2457): a sharer's own order never decides it. A block that holds a region beside one of an ancestor's gains one bullet in the shared operational section saying so, part of the hash that decides whether the block is rewritten, so every sharer writes the same text and a second sync writes nothing.

An instructions file git tracks (D2400) takes no region of a lineage KB, locked or not: its rules reach the session through `kb_guide`. A locked KB's directives still take part in the merge, so a locked key a descendant contradicts is refused there too. A KB the server held back (`skipped_kbs`) keeps its region in the block as it was, in place, and counts in the order. Its directives are not in the merge while it is held, so a locked key a descendant contradicts is refused only once the KB is served again (a limit).

A line is removed only where the winner's value stays: when a lineage KB wins a key against a hand-bound KB and its region is withheld from a tracked file, the hand-bound KB's line stays unless another winner's region is in the file (one drop is recorded per loser and winner).

A directive of a brief KB (no `block: full`) is not compared: its curated text is not in the brief artifact, so nothing of it can be dropped or locked. The rules of a projected KB reach a session only through `kb_guide`, never the managed block. A locked KB's region comes first in the block, ahead of unrelated bound KBs, then each bound KB follows its ancestors'.

## The guide

`initialize` and `kb_guide` carry what a KB inherits to a connection that has no managed block (`GuideKB` reads `chainFor`, the one chain every surface uses). Right after the routing paragraphs, before the operational section and the KBs' own rules (a host cuts the text at 4096 characters, D2731), an ancestor the caller reads is one line, once however many KBs depend on it, naming its dependents (with `kb_guide` `kb: <name>` on a routed connection), and an ancestor it cannot read but that projects is its curated `instructions.md` behind a sentence naming it, the KBs that depend on it and that the caller cannot read it, locked ones first. An unreadable ancestor that does not project is not in the chain, so the guide is byte-identical to its absence; a chain that cannot be read adds nothing and never fails a handshake.

## The budget

A KB the projection holds only by lineage brings the skills marked `inherit: true` and no other; one bound by hand is never inherited and brings all of them. After verification the `Skills:` line of each inherited region lists the names that stayed, and the inherited regions of one block share the names `provisioning.InheritedSkillNamesMax` allows, the rest counted as `+N more (kb_guide)` on the region that ran out. However many levels there are, the cost is that one cap.

## The trade axis

`knowledge_bases.<kb>.trade: true` (`cartographer client kb <kb> --trade=true`) declares a KB the person's trade, exclusive with `transversal`. In workspace scope its instructions reach the user-level block, it is read-only in every session, and a server that cannot mount it holds it, all as for a transversal KB (D2410). Its other artifacts also reach every folder a sync projects into (a bound workspace or one of its worktrees; an unbound folder gets its instructions and read access, not its artifacts), below the folder's own KBs: a skill name or a directive it shares with a KB of the place is the place's, and it is never refused for it.
