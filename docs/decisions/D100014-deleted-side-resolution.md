---
topic: data-plane
amends: D1563
---

# D100014 — The side that deleted a file resolves its conflict by deleting it

**Decision.** When the side a conflict resolution chooses (`ours`, `theirs`) has deleted the file, the resolution is its deletion, for pages and artifacts alike. A side that lacks the path deleted it only when the merge base of the two sides has it, and so does a path both sides lack. Without the base, the strategy of the one side that lacks it is refused; when both lack it, git moved the file there during the merge (into a renamed folder) and either strategy keeps the version in the merge's index; if the merge has no unmerged entry for it, nothing is staged. A commit or merge base that cannot be read fails the resolution. `conflicts_list` carries `deleted_in: local|remote`, computed when asked, and the answer of the resolution names what it deleted. A reserved file that conflicted beside a concept and that the remote lacks keeps its local version; any other failure to resolve it still aborts the merge.

**Why.** A page renamed on one side and edited on both is registered under its new path, which the other side never had: read as a deletion, that side's strategy would remove both pages. Reading the chosen side of a deleted file failed, the merge was aborted, and the conflict stayed registered with every later write refused. The call that failed now deletes a page, so the agent is told before choosing and after. A reserved file outside the registry is resolved by the server, and nobody chose to delete it.

**Alternatives rejected.** A separate `delete` strategy: it repeats `ours` or `theirs`, and changes the tool's schema.

**Consequences.** A file both sides have deleted carries no `deleted_in`: every strategy that reads a side deletes it, and no version is left to keep. A file absent from both of two remote commits is unchanged between them, so its recorded resolution is kept.
