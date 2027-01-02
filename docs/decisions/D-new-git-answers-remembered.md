---
topic: concurrency-git
amends: D736, D258
---

# D-new-git-answers-remembered — Git is asked again only when the clone changed

**Decision.** For a folder opened as a KB, `gitx` remembers git's answers that
depend only on files of the clone (is it a repository, the remote's address, a
commit or ref, the counts ahead and behind, the current and default branch)
while those files hold the same bytes; a success and git's own "no" are
answers, any other failure is not. An answer is kept only if the files did not
move while git ran. At most four background syncs of reads run at once in the
process, and one that waits holds nothing of its KB. The push-health pass reads
the git status once and calls the push retry only when something may be waiting.

**Why.** With many KBs the server started hundreds of processes per call, and
more at rest, to be told what it already knew. The price is that git's
configuration outside the clone is not watched: a global `insteadOf`, a remote
defined globally or a changed owner shows after a restart or a change in the
clone's files. The maintainer accepts it. D736 rejected remembering the
remote's address for the global and included configuration; included files now
make git be asked, and the global case is the accepted one. The branch memory of
D736 is part of this one, which closes two of its gaps: a file that changed and
went back while git ran, and a git that failed to start kept as a detached HEAD.

**Alternatives rejected.**

- Comparing dates and sizes: a change within the clock's step is missed.
- Reading refs without git: a second implementation of git's rules.
- A longer sync window or a longer memory of the relations: older data, and the work at rest stays.
- Spreading the syncs over time: no timer starts them, a client that reads every KB does.
- A memory for every folder: temporary clones would pile up.

**Consequences.** A new remembered question lists every file its answer depends
on, or is not remembered. `CheckRepo`, `RemotePushURL` and the redaction's
`git remote -v` are always asked. Every git command of `gitx` is built by two
constructors that count it. Four remotes that never answer hold the four places
for the time a fetch may take, and the other KBs refresh that much later; their
reads and writes do not wait.
