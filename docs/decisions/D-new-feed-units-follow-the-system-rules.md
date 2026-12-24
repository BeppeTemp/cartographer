---
topic: architecture
amends: D1262, D2182
---

# D-new-feed-units-follow-the-system-rules — A feed unit follows the rules of a system unit, and a unit is done only when its source was read

**Decision.**

1. Nothing is written before the source was read: the loop's write tools are refused until `source_fetch` or a
   connector tool has answered without an error. It counts as read from the start when the prompt carries it (inline
   content, a system's snapshot, a Source with no locator and no connector).
2. Feed units carry `observed_group` (the entry's key), `observed_revision` and `observed_at`.
3. Only a revisit of an earlier revision gets a counter in its ID.
4. A unit without `observed_group` is left alone.
5. Eight consecutive failed runs block a unit, whatever each one says; the third empty run still does. Errors of the
   model or of the KB, a stopped Surveyor and orphaned claims are neither counted nor end the count. A cut by budget
   is counted.
6. A claimed unit is left to its executor when a newer one appears.

**Why.** A feed unit lacked the rules a system unit has: a page could be written with no source behind it, a document
going back to an earlier text was lost, an older revision could overwrite a newer one, a unit that kept failing was
retried for ever, and a new revision started with the old one's run notes. A unit that is too large for its grant is
the dearest to repeat, so it counts; an outage of the model must not block the whole queue, so it does not.

**Alternatives rejected.**

- Checking the read only at the end of the run: the page would already be there.
- A counter in every ID: each known document would be ingested again after the upgrade.
- Counting errors of the model: an outage would block every unit.
- Superseding units without `observed_group`: a planner may split one Source into several units that are all current.
- Reading the units' history to find a revert between two revisions polled before this change: not worth its cost.

**Consequences.** Such an old revert stays unseen until the document changes again. A unit may end `blocked` after
about two days of failed runs, for a person to close or reopen. A blocked note must never contain `): released: `,
or a reopened unit would not start a new count.
