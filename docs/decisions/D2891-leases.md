---
topic: control-plane
---

# D2891 — `lease`: named, expiring claims in the server's memory, a lost race being a result

**Decision.** A core tool `lease` (advanced, hidden from `tools/list`) keeps per KB a table of named claims with a
holder label, an expiry and a secret token, in the server's memory. `acquire` grants a free or expired name and
returns the token, renews it for the token's owner, and otherwise answers `acquired: false` with the current holder
and expiry; `release` frees it for the token's owner; `list` shows names, holders and expiries, never a token. It
needs a write grant on the KB, whatever its scope: a map-scoped writer (a forum agent) shares work with the others, so
the tool has its own resource class, `kb-write`, rather than the whole-KB one; a drafts-only rule stays closed, as for
every write tool outside `draftsWriteTools`. It writes nothing in the KB, so the write veto never sees it, and the audit
records the call with no argument (no name, holder or token). The table is shared by the KB's writers whatever
their scope: a writer of one map lists every lease of the KB and may take a name outside its map, so a name or a
holder carries no content that a writer of the KB may not see. TTL 300 s by default, at most
an hour; at most 1024 live leases per KB, shared by its writers (no quota per caller: a writer may already fill a KB
with pages, and a lease expires within the hour); names and holders carry no control character.

**Why.** Agents and plugin scripts that share work on a KB (a forum where one agent answers a thread, a job that must
run once) need a claim. The KB's own claim protocol (an ingest unit, `concept_patch` with `if_match`) costs a commit
and a push per claim and per release, and a lost race is a `stale_write:` error, which a Starlark script cannot catch:
the call ends the script. A lease is cheap, needs no git, and answers a lost race as data.

**Alternatives rejected.**
- Leases as KB pages: a commit per heartbeat, history full of claims, and the lost race still an error.
- A Starlark builtin of the plugin runtime: only scripts could claim, and an agent working beside a plugin could not
  see or take the same claim; a tool serves both (`kb.call("lease", …)`).
- Identity from the caller's token as the holder: two sessions of one token (two agents of one user) must be able to
  compete, so the holder is a label and the token returned by `acquire` is the proof.
- Persisting leases across a restart: they guard short work, and a restart that frees them is the safe direction; the
  TTL bounds how long a holder that died blocks the others.

**Consequences.** A restart or a reload of the KB frees every lease. Leases are per server process: two servers that
mount the same KB do not share them. A caller that must keep a claim past its TTL renews it with its token; a token
whose lease lapsed is answered `token_not_current` and never re-grants it, so a holder learns it lost the claim.
