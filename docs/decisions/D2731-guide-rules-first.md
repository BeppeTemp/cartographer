---
topic: control-plane
amends: D1097, D2685
amended_by: D2779
---

# D2731 — The guide puts rule pointers and inherited rules before the shared text

**Decision.** `contract.RenderGuide` writes, after the routing paragraphs, one deduplicated line per ancestor that has rules of its own (the dependents folded into the line), then the projected ancestors' rules (once each, attributed to every dependent), then the operational section, and the KBs' own curated bodies last. `kb_guide` returns the same whole text; the cap of 50 KBs and the closing "whole guide" line are unchanged. Amends D1097 (the order of the guide) and D2685 (the cap is unchanged; what comes first is).

**Why.** Claude Code loads `initialize.instructions` up to 4096 characters. With three KBs the cut fell inside the second KB's curated body, so the pointers and the inherited rules, written last, were lost: a reader of a projected ancestor cannot recover its rules through `kb_guide`, and the pointer is how the agent learns a KB has rules to read at all. What `kb_guide` returns for a KB the agent can read is what may be cut.

**Alternatives rejected.** Raising the cut by shortening the operational section: it is shared text of about 2 KiB that every handshake pays, and the slope with the number of KBs stays. Moving only the pointers: the projected rules are the part nothing else returns.

**Consequences.** The own curated body of a KB moves later in the guide, so a host that cuts it still has `kb_guide` for it. With no inherited KB the text is byte for byte what it was. The managed block is another generator and is unchanged.
