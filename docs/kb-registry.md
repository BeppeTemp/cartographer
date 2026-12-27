# KB registry

A registry is a KB, named in Meridian's configuration, whose pages of type `kb-entry` each declare one served KB.
Over HTTP, Meridian follows the registry KB and mounts and unmounts the KBs its entries declare, with no restart, next
to those of `kbs[]` and discovery. An entry's `grants` open its KB to the roles it names (§Access).

The keys of the block, their defaults and the start errors are in [deployment.md](deployment.md) §Configuration.

## Entry format

One concept per KB, `kbs/<name>`, where `<name>` is the mount name (letters, digits, `-`, `_`; not `routed`, not the
registry KB's own name). Concepts of other types, or outside `kbs/`, are ignored.

```markdown
---
type: kb-entry
remote: https://git.example.com/projects/kb-p1
grants: ["app:rw"]
---
```

| Key | Value |
|---|---|
| `type` | `kb-entry` |
| `remote` | the KB's git remote; required while `lifecycle` is `active` |
| `branch` | optional: the server's branch override (D1093) |
| `owner` | free text, at most 200 characters |
| `parent` | the mount name of another entry; metadata only |
| `visibility` | `private` (default), `internal`, `public`; metadata only |
| `project` | an opaque link, at most 200 characters, no control character |
| `lifecycle` | `active` (default), `archived`, `revoked`. Its own key: `status` is the page-validity convention |
| `grants` | list of `<role>:<r\|rw>` strings |

## What the operator allows

`registry.remotes` lists the remote prefixes an `active` entry may name; anything else is `remote_not_allowed`. An
`archived` or `revoked` entry needs no remote, and its remote is not checked.

```yaml
registry:
  kb: kb-a
  remotes:
    - https://git.example.com/projects   # a group
```

- A prefix is a git URL, or an absolute local path, down to a group or one repository; a host alone is not one. It has
  no password, query or fragment. The settings view shows it without its credentials.
- A remote is allowed when it equals a prefix or continues it after a `/`: `projects` covers `projects/kb-p1` and not
  `projects-old/kb-p1`.
- The host is compared without case, the path with it; a trailing `.git` is ignored on a URL. A port other than the
  scheme's default is part of the address.
- The https and ssh forms of one address are the same. An `http://` or `git://` remote needs a prefix written with that
  scheme.
- Never allowed: a path with an empty, `.` or `..` segment (also percent-encoded), a query, a fragment, a password, a
  non-ASCII host (write an internationalized name in punycode), a
  scheme other than `https`, `http`, `ssh`, `git` or `file`.
- Also never, because git would read another host from it: `@[` anywhere (also percent-encoded), a bracket before the
  path of the `host:path` form, a `%` in the user or host of an `ssh://` or `git://` remote.

## The project link

`project` is the link between a KB and its project, and `kb_status` is where it is read: an application that knows a
project id finds its KB as the one whose `registry.project` equals it, among the KBs it reads whole. No separate page exists.

| `kb_status` of | `registry` |
|---|---|
| a KB with an entry | `project`, `owner`, `parent`, `visibility`, `lifecycle`, `grants` (`<role>:<access>` as written, unknown roles included), `findings` (`code`, `detail`) |
| a KB whose entry is ignored or invalid | `findings` only |
| the registry KB | `role: "registry"`, `entries` (names with an entry), `mounted` (those served), `findings` (`entry`, `code`, `detail`), `last_pass`, `head` |
| a KB with no entry, or with no `registry:` | no `registry` key |

- The values are those of the last pass that reconciled; `last_pass` is the last pass that read the registry KB.
- `parent` and `visibility` are reported, not enforced.
- The registry KB's block is only for a caller who reads that KB whole.
- On another KB, `parent` is `""` for a caller who cannot read the KB it names.
- In either block, a finding that names another KB or entry has no `detail` for a caller who cannot read it.

## Findings

A finding reads `registry entry "<name>": <code>: <detail>`. An **error** ignores the entry; a **warning** keeps it.

| Code | Severity | Meaning |
|---|---|---|
| `unreadable` | error | the page cannot be read, for example a symlink stands in its path |
| `bad_frontmatter` | error | the frontmatter does not parse or is not closed |
| `bad_name` | error | the name is not a KB name |
| `reserved_name` | error | `routed`, or the registry KB's own name |
| `missing_field` | error | an active entry has no `remote` |
| `remote_not_allowed` | error | the remote is under no prefix of `registry.remotes` |
| `bad_lifecycle`, `bad_visibility` | error | not one of the values above |
| `bad_grant` | error | not `<role>:<r\|rw>` |
| `bad_owner`, `bad_project` | error | over 200 characters, or a control character |
| `bad_branch` | error | not a branch name |
| `duplicate_remote` | error | an earlier entry, by name, already serves that remote (the second is ignored) |
| `shadowed_by_config` | error | `kbs[]`, `--kb`, an alias or the registry KB already has that name, in any case |
| `remote_mismatch` | error | the KB or folder of that name has another origin |
| `not_registry_kb` | error | `archived` or `revoked` on a KB the registry did not create or adopt; a name that differs only by case from a folder under `data` or an earlier entry |
| `unknown_parent` | warning | no other entry has that name |
| `unknown_role` | warning | no such role in `auth.roles`; that grant is not applied |

## Following the registry

The registry KB must be one the server serves (`kbs[]`, `--kb` or a folder under `data`), or a `kbs[]` remote whose
clone is still being retried: then a warning is logged and the registry starts with the restart that mounts it.
Otherwise the start stops with `registry: KB "<name>" is not one of the KBs this server serves`.

A **pass** syncs the registry KB with its remote, reads the entries and, when its HEAD moved or a failed entry is due,
brings the mounted set in line. The first pass runs before `/ready` answers 200, so after a restart a KB found under
`data` whose entry, as checked out, is valid and `archived` or `revoked` is not served. Then one pass runs every
`registry.interval`: a commit pushed from another clone, or an entry written through the server, is followed within one
interval. A failed sync is logged and the pass reads what is checked out. A shutdown kills the git still talking to a
remote: the sync, a clone, a scaffold or a branch change.

| Entry | Effect |
|---|---|
| `active`, KB not mounted | cloned or scaffolded (§Creating a KB) and mounted |
| `active`, mounted, same origin | nothing, but for an edited `branch` (below) |
| `active`, another origin | `remote_mismatch`; the KB is not touched. Moving a KB is the operator's act |
| `archived`, `revoked` | unmounted after its pending push; the clone stays under `data`; listed in `skipped_kbs` as `archived by its registry entry` or `revoked by its registry entry`. `active` mounts it again from that clone |
| deleted | one `entry_removed` log line; a mounted KB stays mounted until a restart, which serves it only as far as discovery does |
| with an error finding | nothing changes for that name |
| naming a `kbs[]` or `--kb` KB, a renamed KB's old name, or the registry KB | `shadowed_by_config`; the entry is ignored |

The clones of a pass run beside each other, 16 at most, and the pass waits 10 s for them: a slower one goes on, holds neither the
start nor another entry, and its KB is mounted by a later pass.

An edited `branch` of a mounted KB is applied with no restart: what the old branch holds is pushed, then the clone
switches (also off a `branch` the remote lacks that holds no commit of its own, so a mistyped one can be corrected). A
clone already on the named branch does not move: nothing is pushed first, and its commits go out under the new `branch`. While that cannot be done (the remote does not answer, unpushed or uncommitted work), the KB stays on the branch
it is on, still takes writes, and the change is retried with the back-off of a failed clone.

The clone keeps the last `branch` and `archived`/`revoked` judged for it. A restart applies them as discovery finds the
folder: a withdrawn KB stays unmounted, also with an invalid or deleted entry or a registry that cannot be read, until a
valid `active` entry. A withdrawal the server never read is not known to it.

Those marks count only while `registry.kb` names the same registry: with the `registry:` block removed, with another
`registry.kb`, or on a 0.33 server, archived and revoked clones under `data` are mounted again, so move them out of
`data` first.

A mount that fails lists the KB in `skipped_kbs` with `retrying` and is tried again after 30 s, doubling up to 15 min,
or at once when the entry's `remote` or `branch` changes. `retrying` says the server tries again, not that a retry is
enough: the reason of a refusal ends with `; a retry succeeds only once this is fixed`. It does not delay the other entries. A finding is logged
once each time the findings of its entry change.

## Which KBs the registry acts on

Only those it **created or adopted**: their clone has the mark `cartographer.registry=<registry KB name>` in its local
git config. A folder or mounted KB without it is **adopted** by an `active` entry whose remote is allowed and equals
its origin (logged as `registry: adopted KB "<name>"`). An `archived` or `revoked` entry on it is `not_registry_kb`:
it stays as it is. A KB to keep out of the registry goes in `kbs[]`.

## Access

`grants` is a list of `<role>:<r|rw>`. For each one, the server adds to that role of `auth.roles` the rule
`{kb: <entry name>, access: <r|rw>, secrets: none}`, with no map, journal or type selector. No config edit and no
restart: the follower forces an auth reload ([transport-auth.md](transport-auth.md) §Reloading tokens and roles without
a restart) after a pass that changed the grants.

- A token holds a grant only through a role the operator already gave it. Tokens are never changed and roles are never
  created.
- `secrets: none`: a grant never gives `secret_resolve` or `secret_set`.
- A role that is not in `auth.roles` is the `unknown_role` warning and that grant is not applied. Adding the role later
  applies it, and removing a role removes its grants, at the next pass after the reload.
- Only a mounted KB the registry created or adopted gets grants. An entry that is `not_registry_kb`,
  `shadowed_by_config`, `remote_mismatch` or `remote_not_allowed` adds no rule.
- Archiving, revoking or deleting the entry withdraws its grants. An entry that becomes invalid or ignored keeps the
  grants it had. They are held in memory: after a restart, such an entry gives none until it is fixed.
- A reload that does not load the configuration keeps the previous set, and is tried again at the next pass.
- With authentication off there is nothing to apply: `registry: grants are not applied: authentication is off` is
  logged once.
- The audit trail is the log lines `registry: granted role "<role>" <r|rw> on KB "<name>"` and
  `registry: withdrew role …`, and the git history of the registry KB.

## Creating a KB

The repository of a KB is created outside, on the forge. The server has the code that clones it to `<data>/<name>`
with the KB's credentials and fills it, when an `active` entry names a KB that is neither mounted nor under `data`
(§Following the registry). `branch` is the entry's.

| Remote | Result |
|---|---|
| holds a KB (on the branch the clone checks out) | cloned; nothing is scaffolded |
| empty | the scaffold of `kb create` is pushed, plus the entry's `branch` when it names another one |
| only a forge's initial commit, on its only branch | the same, on top of that commit: its files are kept and a boilerplate README is replaced |
| other content, no `branch` | refused: `the remote holds content that is not a KB: it is not scaffolded` |
| other content, `branch` set | refused: `the remote has commits that are not a KB: the registry does not create KBs on a branch of a repository with history` |

- The two refusal texts above start the `skipped_kbs` reason, followed by the retry clause.
- A refused push gives `the scaffold was not pushed: `, the kind of refusal and the action that settles it, with no
  word of the remote. When the default branch was pushed and only the entry's `branch` was refused, the reason says
  so and has no retry clause: the next attempt clones the KB.
- A refusal pushes nothing and leaves no folder. A remote outside `registry.remotes` is refused before git runs.
- `data/` and `data/index.md` count only as the repository's own folder and file: a link there is not a KB.
- A new folder is built in `<data>/.<name>.registry` and renamed into place when it is whole, so a stopped server
  leaves nothing at `<data>/<name>` that a later attempt would take or refuse.
- The author is the KB's `git.identities` entry, else the server identity. An identity set in the configuration counts
  after a restart.
- The registry never makes the orphan branch of `kb create --branch`: that mode writes the server file, and puts a KB
  in a repository that is in use for something else.
- A refused or failed push keeps nothing: the next attempt makes the scaffold again, or clones what the remote holds
  by then.
- A folder already at `<data>/<name>` is taken only when its origin is the entry's remote (scheme form and trailing
  `.git` aside); otherwise `remote_mismatch`. So is a folder without `.git` that is not empty. A folder that is not a
  KB is left as it is.
- A clone made, scaffolded or taken this way has `cartographer.registry=<registry KB name>` in its local git config,
  which is never committed or pushed.

## Live mount

`serve` over HTTP can mount a KB into, and unmount it from, the running server; the registry is what asks for it.

A KB mounted live goes through the same checks and setup as a KB of the start: tools, search index, signing seed,
repair timer, cross-KB lookups (`concept_transfer`, `[[kb:…]]` links) from and to every mounted KB, and the push flush at
shutdown. Two things differ:

- Its `serverInfo.name` is always `cartographer:<name>`; the KBs already mounted keep the name they had.
- The KBs mounted before it learn its folder for lint's `cross_kb_path` check at the next restart. The new KB has the
  whole set at once.

An unmount waits, at most 10 seconds, for the calls running on the KB, those of other KBs that write into it or
search it included, and for a background sync a read started, then pushes its pending commits and closes its search
index; commits the push could not deliver stay in the clone, are named in a warning with their count, and go out when
the KB is mounted again. What still runs after the 10 seconds goes on alone, and the KB is dropped from memory once it ends.

With `registry` set, a `plugins.<name>.kbs` entry naming a KB the server does not have is a warning at start, not an
error: the registry may name it.
