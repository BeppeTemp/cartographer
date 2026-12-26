---
topic: deployment-release
---

# D-new-registry-skip-reasons — a refused KB keeps `retrying: true` and its reason says a retry is not enough

**Decision.** When `skipped_kbs` reports a refusal (of a remote, or of a scaffold push for a cause a retry does not change), `retrying` stays `true`, the server keeps retrying, and the reason ends with `; a retry succeeds only once this is fixed`. A refused push of the entry's `branch` after the default branch was published has no such clause: the next attempt clones the KB with the remote unchanged. It completes D1972 and D100042.

**Why.** The fix is made on the remote, which sends the server no signal: only the retry notices it, and mounts the KB with no edit of the entry. The cost is a client that may wait on a KB nobody is going to fix, so the sentence says so.

**Alternatives rejected.**

- `retrying: false` while the server retries: false, and a client would stop waiting for a KB that will come.
- No retry on a refusal: a repaired remote would need an edit of the entry or a restart.
- A new key beside `retrying`: more wire surface for what a sentence says.

**Consequences.** A reason stays a fixed sentence of this repository plus at most the KB's name: no URL, path, author or word of the remote.
