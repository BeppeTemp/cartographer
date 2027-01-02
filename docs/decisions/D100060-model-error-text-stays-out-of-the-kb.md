---
topic: skills-services-secrets
---

# D100060 — A failed model call puts its status in the KB and its text in the log

**Decision.** The error of a model call that the endpoint answered with a non-2xx status says the status and nothing the
endpoint wrote: `model API answered HTTP <status>; the Surveyor's log has its text`, and for 401 and 403 it still says
that the credential is refused. That error is what the unit's note, a Source's `feed_error` and the run report to the
server quote. The endpoint's own text, cut at 512 bytes and scrubbed of the model key and of every configured header
value, is written only to the Surveyor's log. A call that got no answer, or no whole one, follows the same rule: its error
says the class (failed, timed out, connection refused) and that the log has the text.

**Why.** The KB is a Git history that more people read than read the Surveyor's log, and what it holds is kept after
an edit. The text of an error is chosen by the endpoint, often a gateway that repeats what it received, and a scrubber
recognises only the spellings of a secret it lists: base64 and any encoding added later get through. Not writing the
text removes the whole class; scrubbing for the log keeps the odds low where the text is needed and is short-lived.

**Alternatives rejected.**

- Scrub more spellings and keep quoting: closes the ones listed, never base64 or the next one. The spellings are
  recognised anyway, for the log.
- Quote only the status line or the first word of the answer: an endpoint decides those words as well.
- Write the text to the KB for a 4xx only: the key can come back in a 400 as well as in a 500.

**Consequences.** A reader of the KB who looked at the provider's own words ("prompt is too long") now sees the status
and opens the log for them. No caller may add the endpoint's text, or Go's text of a transport error, to a text that goes to the KB or to the
server; a later change that types these errors keeps the text for the log apart from `Error()`. The log's line is scrubbed by the same
function as before, which recognises JSON escapes, percent-encoding and HTML entities in any nesting.
