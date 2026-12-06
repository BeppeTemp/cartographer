---
topic: sync-provisioning
---

# D2592 — A KB held only by lineage brings its marked skills, and their names share one cap per block

**Decision.** A KB a projection holds only by lineage (the keys of `syncProjection.LineageHints`; a KB bound by hand is never inherited) brings the skills marked `inherit: true` in `SKILL.md` and no other: the unmarked ones are dropped from what the projection receives, for `sync`, `status`, `approve`, `doctor` and `client bind` alike (`dropUnmarkedInherited`, in `forProjection`). After verification the `Skills:` line of each inherited KB's region lists the names of the skills that stayed, and the regions of the inherited KBs of one block share `InheritedSkillNamesMax` (40) names between them, in the order of the lineage: what does not fit is counted on the region that ran out as `+N more (kb_guide)`, and a region with no skill loses the line (`WithInheritedSkillNames`, which rehashes like `WithoutSkillsLine`). A KB bound by hand keeps D1182's per-KB cap and every skill.

**Why.** The lineage binding (D2397-D2400) binds a KB's whole readable closure as if by hand, so a KB with five ancestors of 40 skills each put 200 names, and every skill, in each session: the block is paid on every model call (D1182). The mark is the ancestor's own statement of what it hands down, read from its files like `requires` (D1661); one cap per block keeps the cost bounded however deep the lineage.

**Alternatives rejected.**

- *Cap per inherited KB.* Five levels still cost five caps.
- *A client setting for the cap.* The cost is the same for every client, and a setting would give each its own block.
- *Drop the unmarked skills of a hand-bound KB too.* A KB the user bound by hand is the user's choice, not a consequence of a `depends_on` somebody else declared.

**Consequences.** It amends decision 1 of `lineage-binding` (skills only: the closure no longer brings every skill), D1182 (the cap of the block is shared by the inherited regions) and D2400 (nothing changes for the tracked file: the regions stay withheld). An ancestor whose skills are not marked brings its region and nothing to install. The cap stays at 40 until the scale measure fixes it.
