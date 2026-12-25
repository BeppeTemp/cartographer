---
topic: control-plane
amends: D89, D343, D154
---

# D-new-search-or-stopwords — The any-term pass of search drops the stopwords of English and of the KB's language

**Decision.** The any-term (OR) pass of `search` runs over the terms that are not stopwords, on the
in-memory and the SQLite backend alike. The lists are built in, one for each of en, it, es, fr, de and
pt, and a KB's searches use the English list plus the one of its `language` (a `settings.yaml` key,
absent means `en`). The all-terms (AND) pass keeps every term, and a query made only of stopwords is
searched as written.

**Why.** A natural-language question has no page holding all its words, so the any-term pass answers
it, and there the function words match almost every page; the trigram tokenizer also matches them as
substrings. The language is a property of the KB, so the KB declares it. This reverses D154's
rejection of a `language:` key: D154 refused it because the server would carry translations of its own
prose for ever, and this key translates and generates nothing, it only picks a frozen word list from a
closed set. The KB still owns its prose. The cost is six lists to hold and a ranking change on the
`partial` hits.

**Alternatives rejected.**
- All six lists for every KB: drops content words of another language ("come", "die").
- Detecting the language of the query: a guess on each query, and unstable.
- A server-level key: a KB's behaviour lives in the KB (D906).

**Consequences.** The AND pass stays exempt. The language is passed on each search and never stored
in a shared index, because the setting changes while an index lives. The `natural` type of the search
gold (`docs/search-gold.md`) holds the fallback on questions padded with stopwords.
