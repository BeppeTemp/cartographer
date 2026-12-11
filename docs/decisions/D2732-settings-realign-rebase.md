---
topic: data-plane
---

# D2732 — A pending settings realign yields to a remote edit of settings.yaml

**Decision.** When a pull conflicts on `settings.yaml` alone and every unpushed commit touching it is the server's own realign commit (subject `settings: realign settings.yaml`), the pull takes the remote's file with the reserved-file merge (D311) and runs the realign again on top, as a fresh commit pushed with the rest. A local commit on the file that is not a realign keeps the artifact conflict (D1563), whose refusal now says `theirs` keeps the remote file and the server realigns it at the next write. Amends D1563.

**Why.** The realign commit is derived from the file, so the remote's version is the better input and nothing of the local side is lost. Left alone, a realign the server could not push blocked every later write until an operator ran `git_conflict_resolve settings.yaml theirs`, and nothing realigned again before the next start.

**Alternatives rejected.**
- Only name `theirs` in the refusal: still blocks writes until someone acts.
- Recognize a realign by its content: a hand edit that happens to equal a realignment would be dropped; the subject marks what the server wrote.

**Consequences.** The realign commit's subject is a contract: `pullRebase` matches it. A person who edits `settings.yaml` by hand and leaves it unpushed next to a realign still gets the conflict. The re-realign needs the server's realign function (`KB.SettingsRealign`, set when serve realigns), so a KB without it keeps today's behaviour.
