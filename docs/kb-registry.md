# KB registry

A registry is a KB, named in Meridian's configuration, whose pages of type `kb-entry` each declare one served KB.
Meridian reads and checks the `registry` block at start, and `internal/kbregistry` can parse the entries. **Nothing is
mounted from them yet**: `kbs[]` and discovery alone decide what is served.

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
| `unknown_parent` | warning | no other entry has that name |
| `unknown_role` | warning | no such role in `auth.roles`; that grant is not applied |

## Live mount

`serve` over HTTP can mount a KB into, and unmount it from, the running server. No trigger calls it yet.

A KB mounted live goes through the same checks and setup as a KB of the start: tools, search index, signing seed,
repair timer, cross-KB lookups (`concept_transfer`, `[[kb:…]]` links) from and to every mounted KB, and the push flush at
shutdown. Two things differ:

- Its `serverInfo.name` is always `cartographer:<name>`; the KBs already mounted keep the name they had.
- The KBs mounted before it learn its folder for lint's `cross_kb_path` check at the next restart. The new KB has the
  whole set at once.

An unmount waits, at most 10 seconds, for the calls running on the KB, those of other KBs that write into it or
search it included, then pushes its pending commits and closes its search index.

With `registry` set, a `plugins.<name>.kbs` entry naming a KB the server does not have is a warning at start, not an
error: the registry may name it.
