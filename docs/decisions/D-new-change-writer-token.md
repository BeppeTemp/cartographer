---
topic: control-plane
---

# D-new-change-writer-token — changes_since names the token behind each change

**Decision.** Each concept of `changes_since` carries `last_token`, the `Cartographer-Token`
trailer (D904) of the commit `last_author` belongs to (D368), and `tokens`, the distinct
trailers of the window, newest first, at most 8. Both are omitted when empty, and `authors`
and `last_author` are unchanged.

**Why.** With one configured identity every commit has the same author, and the token is
what says who wrote. Choices inside it:

- `last_token` never comes from a commit other than `last_author`'s, so it is empty when that
  commit has no trailer.
- The cap is the one of `surveyor_runs`, the neighbouring list of ids.
- `tokens` is not filtered: it keeps `local-admin` and the Surveyor's token. The API returns
  what the trailers say.
- A commit whose text is cut still gives its token, as in `concept_history`: the caller reads
  a page that commit changed.
- Deleted and archived pages keep their tokens when every commit lay inside the caller's
  perimeter: "who deleted this page" is a question the field exists for.
- There is no count per token beside `commits_by_agent`: it would be a whole-KB figure about
  people.

What the Atlas does with the fields: the token is shown beside the author, never in its place,
and not at all when it says nothing (absent, equal to the author, `local-admin`, or on a
Surveyor's row, whose label already names it).

**Alternatives rejected.**

- Putting the token in `authors`: it changes a stable field.
- Replacing the author by the token in the Atlas: it hides the person on a personal install.
- The token of every commit the row counts: it names writers `concept_history` hides.
- Dropping the tokens of deleted pages: it hides who deleted.

**Consequences.** The other fields of a row skip a commit made outside the caller's perimeter
and go on; the tokens stop there, as `historyGuard.revisions` does. A change to either rule
has to keep the tokens a subset of what `concept_history` gives the same caller. The token is
attribution, never authorization.
