---
topic: concurrency-git
amends: D904, D950
---

# D-new-git-identities-only — A server with one service account commits every write as its configured identity

**Decision.** `git.identities_only` (boolean, default `false`, YAML only, needs a restart) makes every commit the
server makes, writes included, by the configured identity of its KB, as author and committer. The
`Cartographer-Author` of a request is ignored without a warning, and who wrote stays in the `Cartographer-Token`
trailer. With the key off the header wins, as before. The start is refused without a usable
`git.identities.default`, or with any empty or invalid entry.

**Why.** A forge with a membership push rule checks author and committer. A person with no account there made a
commit under their own name, the push was refused, and every later write of everybody on that KB was held back behind
it. The key is a boolean beside `git.identities`, not a mode: it says one thing, "use only these identities". The
start refuses rather than falls back, because an empty or invalid entry means the server identity or the default,
which contradicts the key, and the operator must hear it at start, not from a refused push. No warning, because every
normal client sends the header on every write and there is nothing for it to fix. The cost: `changes_since` and the
Atlas show the service account on every row.

**Alternatives rejected.**
- Stripping the header in a proxy: a client holding a token of the server does not pass through it.
- The configured identity always wins: every server that can publish the person would drop them from its history.
- Recording the ignored header as a trailer: a claim beside the trailer the server vouches for.
- A key per KB: the account belongs to the server, and KBs are mounted at runtime.

**Consequences.** A path that commits a write takes its identity from `writerAuthor`. A token reload is not refused by
the key. Commits already waiting under a person's name need `cartographer kb reauthor`. An older server ignores the
key with a warning and goes back to the header, so a rollback brings the defect back.
