# Search gold

`internal/mcpserver/searchgold_test.go` asks the real `search` and `graph_context` tools (through
`callJSON`, never a search function) about a KB generated in code, and fails when ranking drops
under floors. It runs in `go test ./...` with no flag, in seconds. The docs retrieval eval
(`testing.md` §Documentation gates) is a different gate: there every question must pass, and the corpus is the product's pages.

- The corpus (`searchgold_corpus_test.go`) is a pure function of a fixed seed: 60 pages of invented
  words, in clusters of five that share words and link each other, and 360 cases, six per page.
  `TestSearchGold_CorpusIsDeterministic` and `TestSearchGold_CasesAreWellFormed` pin it.
- The six phrasing types are lexical, search being keyword-only: `title` (the title words),
  `body` (two words found only in the body), `alias` (a word that is only an `aliases` entry),
  `fold` (a title word with its diacritics and case changed), `partial` (one title word and a word
  no page has: found only by the OR fallback, D343), `natural` (the `partial` words padded with
  function words that every page body holds, as a question: the OR fallback drops them, D100026).
  `natural` measured 1.00 without that filter too, the common words weighing next to nothing on
  this corpus: it guards the fallback on natural phrasing, it does not measure the filter's gain.
- It scores recall@10 (`graph_context`: the seeds, then its first five results) and MRR per
  `tool/backend/type`, on the in-memory index and on SQLite, and compares each to `goldFloors`.
  A failure names the key, the measured value and the floor, and lists up to five cases that did
  not rank first, with the ids returned.
- A failing case is a ranking regression to look at, never removed or given an exception.
- `SEARCHGOLD_REPORT=1` gates nothing and prints the measured table, seen with
  `go test -v -run TestSearchGold ./internal/mcpserver`. To add a type or a case,
  change the generator, rerun in report mode, and edit `goldFloors` in the same review: a floor
  moves only by that edit (D2591).

## Trees of KBs

`searchgold_tree_test.go` spreads the same corpus over three KBs, a cluster of pages to a KB, and
asks `search` from one end of the tree: `ancestor` cases from `kb-c`, which depends on `kb-b`, which
depends on `kb-a`, with `lineage: true`; `subtree` cases from `kb-a`, which contains `kb-b`, which
contains `kb-c`, with `subtree: true`. A case is the title or the body words of a page of another
KB of the tree and wants it as `<kb>/<id>`: the right page of the wrong KB is a miss. The floors are
`search/<backend>/ancestor` and `search/<backend>/subtree` of `goldFloors`, recall@10 and MRR as above.
`TestSearchGold_TreeIsDeterministic` pins the generator. A cluster is never split between KBs: a
neighbour in a nearer KB that also matches in full ties the wanted page at the first place of its own
KB and wins the merge (the interleave compares no score across KBs, D135), which is the merge's rule,
not a drift for the gold to flag.
