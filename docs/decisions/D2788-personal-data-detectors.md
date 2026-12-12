---
topic: control-plane
---

# D2788 — personal data is found by validated patterns in a leaf package that never returns the value

**Decision.** `internal/personaldata` finds three kinds of personal data in a text: an email address, an IBAN and an Italian fiscal code. `Find` scans a markdown body line by line and skips fenced code blocks (the one fence rule, `okf.FenceKinds`); `FindRaw` scans a text that is not markdown. A `Match` carries a kind and a 1-based line and nothing else: no span, no offset, no text.

**Why.** The deterministic net has to run before the model and before a commit, where a regular expression that fires on every long number would be switched off by the first person it annoyed. So each kind is validated, not only shaped, and the type that leaves the package cannot hold the value: a caller that wants to log or echo it has nothing to log or echo, which a test pins on the struct's fields.

**Alternatives rejected.**

- Returning the byte span like `internal/secretscan` does: a secret has to be removable by its caller, personal data here is only reported, and a span is one slice away from the value.
- Scanning fenced code too, as `secretscan` does: a token is a token anywhere, but a fence holds logs, configuration and examples, the main source of synthetic and third-party addresses, and skipping it is the largest false-positive cut. A real value pasted into a fence is not found; the docs say so.
- Shape-only matching for IBAN and fiscal code: every sixteen-letter word and every long number would fire. An IBAN needs its country's length and a mod-97 remainder of 1; a fiscal code needs its structure (omocodia letters accepted in the seven numeric positions) and its check character.
- Case-insensitive matching of IBAN and fiscal code: a lowercase string is far more often an identifier than a value, so only upper case matches, on purpose.

**Consequences.**

- An email on a reserved domain (RFC 2606 and 6761: `example.com`, `.net`, `.org` and subdomains, `.example`, `.invalid`, `.test`, `.localhost`), a repository address (`git@host:org/repo.git`) and URL userinfo (`https://user@host/`) are not matches; a `noreply@` address is one.
- An IBAN is read with single spaces between groups of four and must not touch a longer alphanumeric run; a fiscal code is exactly sixteen characters between non-alphanumerics.
- A new kind is one row of the detector table. A `Match` never gains a field that holds, or can reconstruct, the value.
