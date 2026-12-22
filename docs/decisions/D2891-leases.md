---
topic: control-plane
---

# D2891 — `lease`: named, expiring claims in the server's memory, a lost race being a result

**Decision.** A core tool `lease` (advanced, hidden from `tools/list`) keeps per KB a table of named claims with a
holder label, an expiry and a secret token, in the server's memory. `acquire` grants a free or expired name and
returns the token, renews it for the token's owner, and otherwise answers `acquired: false` with the current holder
and expiry; `release` frees it for the token's owner; `list` shows names, holders and expiries, never a token. It
needs a whole-KB write grant, under its own resource class `kb-write`: the table is shared by every scope of the KB, so
a map-scoped writer would list the claims of other scopes, learn their holders and take or block their names, and a
writer's free text is not shown outside its scope; a drafts-only rule stays closed, as for every write tool outside
`draftsWriteTools`. It writes nothing in the KB, so the write veto never sees it, and the audit
records the call with no argument (no name, holder or token). TTL 300 s by default, at most an hour; at most 1024 live leases per KB, and
at most 256 held by one principal (the token's identity, whatever `holder` says), so one caller renewing its leases
forever cannot deny the table to the others; names and holders carry no control character, a token is at most 64
bytes and a prefix at most 256.

**Why.** Agents and plugin scripts that share work on a KB (a forum where one agent answers a thread, a job that must
run once) need a claim. The KB's own claim protocol (an ingest unit, `concept_patch` with `if_match`) costs a commit
and a push per claim and per release, and a lost race is a `stale_write:` error, which a Starlark script cannot catch:
the call ends the script. A lease is cheap, needs no git, and answers a lost race as data.

**Alternatives rejected.**
- Leases as KB pages: a commit per heartbeat, history full of claims, and the lost race still an error.
- A Starlark builtin of the plugin runtime: only scripts could claim, and an agent working beside a plugin could not
  see or take the same claim; a tool serves both the script (`kb.call("lease", …)`) and an agent that reaches it with
  `cartographer call` or a client that calls a tool by name. Being advanced, it is out of reach of an agent which only
  calls listed tools.
- Identity from the caller's token as the holder: two sessions of one token (two agents of one user) must be able to
  compete, so the holder is a label and the token returned by `acquire` is the proof.
- Any write grant, a map-scoped one included: a forum agent scoped to one map could then read and block every claim
  of the KB (review of #2891). A plugin script calls `lease` with its caller's grant, so a map-scoped caller gets
  `needs_whole_kb`.
- No quota per caller: one writer could fill the table with hour-long leases and renew them forever, and no one could
  free them.
- Persisting leases across a restart: they guard short work, and a restart that frees them is the safe direction; the
  TTL bounds how long a holder that died blocks the others.

**Consequences.** A restart or a reload of the KB frees every lease. Leases are per server process: two servers that
mount the same KB do not share them. A caller that must keep a claim past its TTL renews it with its token; a token
whose lease lapsed is answered `token_not_current` and never re-grants it, so a holder learns it lost the claim.
