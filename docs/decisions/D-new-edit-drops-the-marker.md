---
topic: concurrency-git
amends: D33
---

# D-new-edit-drops-the-marker — An edit resolution drops the server's degraded marker

**Decision.** When the body of an `edit` resolution of a page says `status: degraded` and neither committed version of the page does, the server commits the page with the local version's status, else the remote's, else none. Any other status in the body is the agent's choice.

**Why.** The server writes that marker in the working copy of a page in conflict, so an agent that reads the file, merges the text and sends it back sends the marker too, and the page's real status was lost. The cost: an agent that means to mark a page degraded while resolving its conflict, when neither version was, has to do it with a later write.

**Alternatives rejected.**

- Refusing a body with the marker: it costs the agent a call for a value the server itself wrote.
- Only asking for a body without the marker in the conflict skill: nothing enforces it.

**Consequences.** The committed versions, not the working copy, say whether `degraded` is the author's value. A frontmatter whose status is replaced is serialized again.
