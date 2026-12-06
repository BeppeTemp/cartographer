# KB inheritance: `descent`

A KB that depends on others (`depends_on`, `docs/kb-relations.md`) is bound together with the KBs it can read. A reader of a descendant who cannot read an ancestor does not see it: the ancestor is absent for that caller. The ancestor decides whether that stays so, by `descent` in its own `settings.yaml` (the key is listed in `docs/data-plane.md` §The KB's own settings).

## `descent`

`descent` takes one of two values, `full` (the default, also when the key is absent) and `projected`. For now the key only declares the ancestor's consent: nothing reads it yet to hand anything to a reader who cannot read the ancestor.

The consent belongs to the ancestor and is never implied: whoever declares `depends_on` on a KB must not, by that alone, show its rules to people who cannot read it. A value that is neither `full` nor `projected` is one `settings_findings` entry, the key is left out and reads as `full`.

Like `depends_on` and `branch`, `descent` is read **only from the `settings.yaml` committed on the remote's default branch** (`KB.Descent`): `projected` on a working branch changes nothing until it reaches the default branch. The read is the same memoized read as `KB.Relations` (same commit, same bound on its age), a git failure is an error and never `full`, and the working copy's value is parsed and shown only (`Settings.Descent`). `KB.DescentAt` reads a given ref.

## What `sync_pull` carries

`sync_pull` answers with the KB's ancestors in `inheritance` (`kb.AncestorChain`, `docs/control-plane.md` §MCP API): each entry is `full` when the caller reads it, `projected` when the caller does not and the ancestor consented (`descent: projected`) or it is reached only through a projected one. A KB the caller cannot read and that does not project is absent, byte for byte as if it were not mounted; a git failure of such a KB only leaves it out. A projected entry carries the ancestor's `instructions` artifact in the brief rendering, with the skills it marks as inheritable (`inherit: true` at the top level of their `SKILL.md`), signed by the ancestor, and nothing else.

## Precedence along a lineage

A KB and an ancestor of it no longer collide (D171 held for any two KBs): when both declare a skill of the same name, the nearer one wins, and the other is **shadowed**. X wins over Y only if Y is an ancestor of X, read from the `parents` of the `inheritance` field each pulled KB reports (`provisioning.Chain.Dominates`; the KB itself wins over every entry). The smaller depth does not decide: two KBs neither of which depends on the other, siblings of a diamond for one, still collide and the projection is refused as before. A server that sends no `inheritance` gives no precedence: D171 holds as it did.

`provisioning.ResolveInheritance` runs on the artifacts one projection receives, after `knowledge_bases.<kb>.artifacts: false` has dropped an opted-out KB's (a KB that installs nothing shadows nothing) and before the merge, in `sync`, `status`, `client bind` and `doctor` alike. Only skills are shadowed: an agent, a hook or an MCP descriptor that two KBs of a lineage both declare stays a collision and the projection is refused, because nothing that runs code is replaced silently. Bundle and plugin artifacts are never dropped by it. `sync` and `status` name each shadowed artifact and the KB that shadowed it among the issues of the run.

A projected ancestor's marked skills (`docs/control-plane.md`, `sync_pull`) join the projections of the KB whose pull carried them, with source `kb:<ancestor>` and the ancestor's signature: they are verified against the pins of that KB and installed, or held for `approve --kb <ancestor>` when they need an approval, like any KB's. The ancestor is unreadable to this server's caller and in no binding, so its operator never pinned its key here: a signed projected skill whose key is not pinned fails closed, with the `--pin-key <ancestor>=<public key>` hint of any unpinned KB, and nothing installs from it. What a carrier with `artifacts: false` carries is not installed either, and the same ancestor artifact reached through two carriers must have one signature and one content hash, or the pull fails. `approve --kb <ancestor>` finds a held projected skill although the ancestor is in no binding. A projected artifact is accepted only inside a chain entry that is projected, with source `kb:<entry name>` and kind `skill` or `instructions`; another one fails the pull of that KB. A pull answered with `inheritance_unavailable` is a failed pull of that KB: the projections that hold it keep their state, and nothing is written from a partial chain.

