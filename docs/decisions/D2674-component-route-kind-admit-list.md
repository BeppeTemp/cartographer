---
topic: control-plane
amends: D1901
---

# D2674 — A component route admits an explicit list of token kinds

**Decision.** Every component route checks the caller's token kind against the list of kinds it admits, and a kind not
listed is `403` `wrong_token_kind`. A Surveyor route (heartbeat, runs, the Surveyor's settings report) admits `surveyor`
only; a Compass route (usage, the client settings report) admits `client` and `human`. The two 0.28 aliases are the
Compass routes at protocol 0 and take the same check. The auth-off local principal is not checked.

**Why.** The check used to refuse only "the other machine kind", so a kind that was neither (a person's token, or any
kind added later) was let through every route, and the aliases were not checked at all. A list makes a route closed to a
kind until someone admits it on purpose.

**Alternatives rejected.** Keeping `human` on the Surveyor routes so a Surveyor whose token never declared a kind keeps
working: a token with no kind is `human`, and the routes of a component take that component's token. Retiring the aliases:
they are released routes.

**Consequences.** A Surveyor's token must declare `kind: surveyor` (with `expires_at`, as `transport-auth.md` §Token kinds
and expiry requires); one that did not is refused on its next heartbeat until the operator declares it.
