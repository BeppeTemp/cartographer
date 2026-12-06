# Search gold

`internal/mcpserver/searchgold_test.go` asks the real `search` and `graph_context` tools (through
`callJSON`, never a search function) about a KB generated in code, and fails when ranking drops
under floors. It runs in `go test ./...` with no flag, in seconds. The docs retrieval eval
(`testing.md` §Documentation gates) is a different gate: there every question must pass, and the corpus is the product's pages.

- The corpus (`searchgold_corpus_test.go`) is a pure function of a fixed seed: 60 pages of invented
  words, in clusters of five that share words and link each other, and 300 cases, five per page.
  `TestSearchGold_CorpusIsDeterministic` and `TestSearchGold_CasesAreWellFormed` pin it.
- The five phrasing types are lexical, search being keyword-only: `title` (the title words),
  `body` (two words found only in the body), `alias` (a word that is only an `aliases` entry),
  `fold` (a title word with its diacritics and case changed), `partial` (one title word and a word
  no page has: found only by the OR fallback, D343).
- It scores recall@10 (`graph_context`: the seeds, then its first five results) and MRR per
  `tool/backend/type`, on the in-memory index and on SQLite, and compares each to `goldFloors`.
  A failure names the key, the measured value and the floor, and lists up to five cases that did
  not rank first, with the ids returned.
- A failing case is a ranking regression to look at, never removed or given an exception.
- `SEARCHGOLD_REPORT=1` prints the measured table and gates nothing. To add a type or a case,
  change the generator, rerun in report mode, and edit `goldFloors` in the same review: a floor
  moves only by that edit (D2591).
