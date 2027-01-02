# KB relations: `depends_on`

A KB can declare, in its own `settings.yaml`, the KBs it depends on (the key is listed in `docs/data-plane.md` §The KB's own settings).

`depends_on`: the KBs this KB needs, a list of `{name, remote}` items. `name` is the mount name
of the other KB on the server; `remote` is its git remote, in the canonical `host/owner/name`
form or as a clone URL (ssh, https, `git://`; a `file://` URL is refused, a relation key needs a host), and is the **guard**: a mount name is not
identity (a rename, D772, or another server may map one name to another KB), so a KB mounted
under `name` whose origin differs is not the one meant. Remotes are compared through
`repoindex.NormalizeRemote`, the same normalization `paths.yaml` uses (`kb.NormalizeDeclaredRemote`):
case in owner and name is significant. Like `branch`, it is read **only from the `settings.yaml`
committed on the remote's default branch** (`KB.Relations`), so
a working branch cannot widen a binding. The default branch is the one the clone records in
`refs/remotes/origin/HEAD`, not the branch writes go to (which `branch` or `kbs[].branch` can set to a
working branch); a KB with a remote whose default branch is not known yet (a clone made by `git clone` of an existing remote before its first sync; one Cartographer creates, by `kb create --remote` or `kb attach`, sets `origin/HEAD` at once from the remote's own `HEAD`, D2735) has
no readable relations and the read is an error (`kb.ErrRelationsRefUnknown`; the findings stay out without a warning in the server log), never `HEAD`, which can be a working branch. A KB with
no remote reads `HEAD`, having no other branch; the working copy's value is parsed and shown only. The
read is memoized on the ref's commit and answered from memory for a few seconds, so a change on
the default branch is seen within that bound. A git failure while reading is an error, never
"no relations". The parser keeps the key with its well-formed items: a non-mapping item, a
missing or unknown field, a name that is not a KB name, a remote that is not a git remote or a
name declared twice leaves out that item alone, with one finding `depends_on[<i>]`; a value that
is not a list leaves out the key. `kb_status` `settings_findings` takes these findings from the same
memoized read (`KB.SettingsFindings`), so a malformed item committed on the default branch is reported
as soon as the relations see it, without a restart; while that read fails, the working copy's are shown. `KB.NormalizedOriginErr` gives the KB's own origin in the same form (memoized like `Relations`); a git failure reading it is an error and is not kept, never "no remote".

## Resolution

`kb.ResolveRelations` is the one function every surface uses. A declared `{name, remote}`
resolves when a KB is mounted under `name` or under an old name `kb_aliases` still maps (a
mounted name beats an alias, D772), the caller may read it, and its origin
(`KB.NormalizedOriginErr`) equals the declared remote; the remote guard applies to a target found
through an alias as to any other. The view has `declared` and `unresolved` as written, and
`resolved` (direct edges) and `closure` (transitive, depth-first discovery order, the KB itself
excluded) by **current** mount name. An unresolved item has one reason: `not_mounted`,
`remote_mismatch` (the target's actual remote is never shown), `no_remote` (the mounted target has no usable origin: a folder mount, a `file://` URL or a host-less scp address),
`self` (the declaration names the KB itself by mount name or by its own origin), `cycle` or
`too_deep` (a walk would pass 64 KBs). A direct edge to `T` is a `cycle` when the KB is reachable
from `T`: in `a` to `b` to `a` the edge is a cycle in the view of each, and both closures are
empty; a cycle that does not pass through the KB marks none of its edges.

`settings.yaml` is a whole-KB file, so the relations of a KB are read only when the caller reads that KB whole (`Expand` of `kb.RelationEnv`). A KB the caller reads only in part is the end of the walk: nothing it depends on enters `closure`, a cycle or the lineage of a search, and its origin is not compared (no `remote_mismatch` or `no_remote` for it). A caller who reads the KB itself in part sees it declare nothing. A KB the caller cannot
read is never entered and answers exactly like one that is not mounted (`not_mounted`), so its own
relations never reach the closure. A git failure reading any entered KB's `settings.yaml`, or its
origin, is an error and no view, never a reason.

## Seen by an agent

An **isolated** routed session (`?isolated=1`, D2769) names no related KB outside its set in anything the server generates: the guide's relations line and `sits under`/`contains` lines are decided from the restricted views, `kb_status` `relations` lists only in-set names (an unresolved name outside the set is dropped, not told apart from an unmounted one) and `relations_partial` counts none, cross-link edges to a KB outside the set are left out, and a history trailer naming one is redacted. The text of a page a user wrote is returned as written: a `[[kb:other/id]]` in a body is not rewritten.

`kb_status` carries `relations` for a caller who reads the KB whole: `depends_on` (`resolved`, and
`unresolved` with its reason, the same list the `/kbs` rows give) and `dependents`. Dependents have no
server-side edge to read, so they are found by a scan: each other mounted KB the caller reads whole is
resolved with `relationViewFor`, and its name is listed when its `resolved` holds this KB. A KB the
caller does not read whole is never inspected, so it answers like an unmounted one; a read failure of
this KB's own settings is `relations_unavailable` with a reason, never "no relations". A sibling that cannot be inspected is skipped, as `AncestorChain` does: the answer keeps the other relations and carries `relations_partial: true` with `relations_skipped` (a count, never a name), meaning `dependents` and `contained_by` may be short (D2743); the count is of distinct siblings across both scans. The guide's `sits under` lines are isolated the same way but carry no marker: they may be short, and `kb_status` is where partiality is reported. A KB with nothing to show still carries `relations`, with empty arrays (never an absent key, #2754). `contains` (`{resolved, unresolved}` like `depends_on`: the KBs this one groups, resolved like a dependency, and each declared item that does not resolve with its reason) and `contained_by` (the mounted KBs the caller reads whole whose resolved `contains` holds this KB, found by the same scan; a KB under two parents lists both) are in the same field; it lists a `contains` cycle as it is and judges nothing, and the grouping still changes no sync, binding, closure or inheritance. The field is built per request. The operating
guide (`initialize`, `kb_guide`) adds, on every connection kind (routed or per-KB, read-only or writable), one fixed line
naming `depends_on`, `dependents`, `contains` and `contained_by` when a served KB declares a `depends_on` or a `contains`
or sits under a KB the caller reads. It also says where each KB sits, in the front of the guide, after the rule
pointers and inherited rules: `"kb-a" sits under "root-kb"; it contains "kb-c"` (one line per KB with a readable parent or children,
at most 6 lines and 800 bytes for the block, a line that would pass the cap counted with the other KBs on the closing line, and 8 names a list). The relations line is decided by one rule on `initialize` and `kb_guide`: from the first 50 readable KBs of the routed set in name order (the ones `initialize` guides; a KB the session only reaches read-only and `initialize` names on one line is not gathered, so it is not among them), so a relation among KBs past them shows it on neither surface. The reverse `contains` scan behind the `sits under` lines runs once per request, not once per guided KB. Only KBs the caller can read are named, by the rule of `contained_by` and `contains`
above: a reader of one child sees no parent name.

## Contained KBs: `contains`

`contains` in the KB's own `settings.yaml` is the parent-declared counterpart: the KBs this KB
groups, as `{name, remote}` items with the shape, the validation, the remote guard and the findings
(`contains[<i>]`) of `depends_on`, read from the remote's default branch only (`KB.Contains`, the
same memoized read as `KB.Relations`). It is a grouping and nothing else: a contained KB is never
fetched, bound or added to a routed set because of it, and nothing descends along it
(inheritance, kinds, lineage and the closure above follow `depends_on` only; the server and sync never
act on `contains`, while a person can mount what it names with `cartographer kb clone --tree`
(`deployment.md` §Example: native local service), and a KB mounted under another name than the item's
does not resolve; the one reader of
`contains` is `search` with `subtree: true` (and `wide: true`, through the same walk), which walks the descendants (`kb.Descendants`, at most
64 KBs) and, for a descendant the caller reads whole, expands the query with its glossary, as
`lineage` does for an ancestor: docs/control-plane.md §Searching a lineage or a subtree); sync_pull's
`relations` and the provisioning contract do not carry it: `sync_pull` answers the descendants in a separate `descendants` field, only when the call asks for it, and a workspace binding that opts in with `subtree` serves them read-only (sync.md §Workspace scope); `contains` still binds nothing. A KB contained by two parents is
allowed, and a child cannot refuse being contained.

`kb.ResolveContains` gives a caller the direct children, by the rules of an edge above:
`declared` and `unresolved` as written, `resolved` by current mount name (sorted, a target reached by
two declared names once). The reasons are `not_mounted`, `remote_mismatch`, `no_remote`,
`self` and `read_failed`; there is no closure, no `cycle` and no `too_deep`. A KB the caller cannot read answers
exactly like one that is not mounted, and its own settings are never read. A git failure reading
the parent's `settings.yaml` is an error and no view, never "contains
nothing"; one that reads a target's origin is isolated to that item (`read_failed`, #2754): the others resolve, the parent is not skipped by the reverse scan of `contained_by`, and `kb.ContainsReach` (lint) and `kb.Descendants` follow the same rule (the lint says the item could not be read; a subtree search skips a contained KB that cannot be read and what is under it, and keeps its siblings). A target the caller reads only in part is a leaf whose origin is not read, so it never yields `read_failed`.

A `contains` entry that does not resolve because of another remote (`remote_mismatch`, `no_remote`) is the
lint finding `kb_contains_unresolved`, with the text of `depends_on`'s (a contained KB that is not mounted is no finding: a parent may group KBs this server does not mount); so is one whose walk meets
the 64-KB node cap (the cap of `kb.Descendants` as well). A `contains` entry that names the KB itself, or whose chain of contained KBs leads back to it, is
the lint finding `kb_contains_cycle` (listed in `docs/lint.md` with the other checks no write can avoid), appended and shown like the relation findings:
never at write, never in the history, and only to a caller who reads every KB on the path. It
stops nothing. The message names the step: remove
the entry from `contains` in the `settings.yaml` of the KB the lint runs on (or the entry that names
it in a KB on the path).
