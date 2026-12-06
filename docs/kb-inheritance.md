# KB inheritance: `descent`

A KB that depends on others (`depends_on`, `docs/kb-relations.md`) is bound together with the KBs it can read. A reader of a descendant who cannot read an ancestor does not see it: the ancestor is absent for that caller. The ancestor decides whether that stays so, by `descent` in its own `settings.yaml` (the key is listed in `docs/data-plane.md` §The KB's own settings).

## `descent`

`descent` takes one of two values, `full` (the default, also when the key is absent) and `projected`. For now the key only declares the ancestor's consent: nothing reads it yet to hand anything to a reader who cannot read the ancestor.

The consent belongs to the ancestor and is never implied: whoever declares `depends_on` on a KB must not, by that alone, show its rules to people who cannot read it. A value that is neither `full` nor `projected` is one `settings_findings` entry, the key is left out and reads as `full`.

Like `depends_on` and `branch`, `descent` is read **only from the `settings.yaml` committed on the remote's default branch** (`KB.Descent`): `projected` on a working branch changes nothing until it reaches the default branch. The read is the same memoized read as `KB.Relations` (same commit, same bound on its age), a git failure is an error and never `full`, and the working copy's value is parsed and shown only (`Settings.Descent`). `KB.DescentAt` reads a given ref.

## What `sync_pull` carries

`sync_pull` answers with the KB's ancestors in `inheritance` (`kb.AncestorChain`, `docs/control-plane.md` §MCP API): each entry is `full` when the caller reads it, `projected` when the caller does not and the ancestor consented (`descent: projected`) or it is reached only through a projected one. A KB the caller cannot read and that does not project is absent, byte for byte as if it were not mounted; a git failure of such a KB only leaves it out. A projected entry carries the ancestor's `instructions` artifact in the brief rendering, with the skills it marks as inheritable (`inherit: true` at the top level of their `SKILL.md`), signed by the ancestor, and nothing else.
