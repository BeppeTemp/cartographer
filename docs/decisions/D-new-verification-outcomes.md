---
topic: data-plane
amends: D1263
---

# D-new-verification-outcomes — Checking a gap has four outcomes: confirmed, rejected, partial, unverifiable

**Decision.** `resolution_outcome` takes `confirmed`, `rejected`, `partial` or
`unverifiable`. The first three close the item (`resolution_status: resolved`); `partial`
also opens a new gap for what is left. `unverifiable` leaves the gap open, with
`status: blocked`, `waiting_on`, a `review_after` date and the reason in the body. The key
stays free text for the server: this is a convention, carried by the docs and the
`cartographer-kb-doctor` skill.

**Why.** A check can confirm one half only, or be impossible for now, and two values made
closers improvise. A synthesis id is deterministic and a closed one is never proposed again,
so the unconfirmed part would be lost without a new gap. The cost is that nothing enforces
the values or the rules: a closer can ignore them.

**Alternatives rejected.**

- A server-side enum or lint rule: D1263 keeps the key free-form, and no code reads it.
- Leaving the leftover of a `partial` in the prose only: nobody asks it again.
- Reopening the same id for the leftover: it loses the record of what was confirmed.
- Closing an `unverifiable` gap: the question was not answered. `wontfix` remains the way
  to give up for good.

**Consequences.** `review_after` does not hide an unverifiable gap from `work_list`, which
lists every open gap. A map whose contract lists `status` values has to allow `blocked`, or
the closer uses the map's own blocked word.
