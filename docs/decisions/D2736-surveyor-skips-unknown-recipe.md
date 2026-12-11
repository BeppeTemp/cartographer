---
topic: architecture
amends: D1956
---

# D2736 — a Surveyor leaves alone a Source whose recipe it does not know

**Decision.** A poll skips a Source whose `recipe` this Surveyor does not know, and writes nothing for it: no `feed_error`, no `feed_checked_at`, no commit. The recipe is read from the Source's own field before the feed is parsed, so a Source with an unknown recipe and a bad `feed_interval` is left alone too. The operator's signal is one log line per Source and per change of the recipe name (the name quoted, so an escape sequence in it stays inert; the memory is one entry per Source). A Source with no recipe is valid: its feed is kept by an agent. `cartographer surveyor source test` still reports `recipe_unknown` for the name.

**Why.** Two Surveyors with different perimeters can serve one KB. The one that does not know a recipe belongs to the other; a `recipe_unknown` written by it, and a `feed_checked_at` stamped by it, delay the owner's poll and make a healthy Source look broken (#2722).

**Alternatives rejected.** Keep `recipe_unknown` on poll (D1956): the owner is delayed by a Surveyor that does not own the Source. Skip only when the feed parses: a bad interval would still let a foreign Surveyor write `bad_field`.

**Consequences.** This amends D1956, whose "an unknown name is `recipe_unknown` (poll)" now holds for `source test` only. A misspelled recipe is no longer a visible `feed_error` on the Source: it shows in the Surveyor's log and in `source test`.
