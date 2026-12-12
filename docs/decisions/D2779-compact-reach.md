---
topic: sync-provisioning
amends: D2685, D2731
---

# D2779 — the KBs a session only reaches read-only are one line, not a paragraph each

**Decision.** A KB a session reads read-only without it being bound (a reach KB) is not given a routing paragraph and a map: all of them are stood for by one sentence, `contract.ReachSentence`, shared by the renderings that carry it as D1097 shares the others. It reads `<N> KBs are readable here, read-only, with no routing paragraph: "a", "b" and <K> more.`, then says that `search` with `wide: true` reads them up to the cap of the KBs one search reads (`contract.SearchMaxKBs`, 16 now; the server's `lineageSearchMaxKBs` is that constant, so the sentence never claims more than the call does), that `kb_guide` with `kb: <name>` returns one KB's guide, and that a tool called without `kb` is refused with the names of all the KBs it serves. Names are sorted and deduplicated, at most 8 and at most 300 bytes of names, whichever comes first, the rest counted; a name that alone passes the 300 bytes is counted, never cut. The whole line is at most 700 bytes (`MaxReachSentenceBytes`) whatever the number or the length of the names. The text is fixed, a function of the set only, with no setting (like D2685), so every provider that writes the same file writes the same line. `RenderGuide` takes the reach names in `GuideOptions.Reach` and writes the line after the routing paragraphs and the sentence of D2685, before what the KBs inherit (D2731 keeps the rules at the front of the guide); with no `Reach`, or with no KB of its own to anchor it, the guide is byte for byte what it was.

**Why.** D2685 bounds the slope of the guide at 50 KBs but a KB that is only reachable still costs a routing paragraph and its maps, about 230 bytes with short names and more with real ones. A session that reaches read-only the descendants of its binding, the trade KB and the transversal KBs would pay that for every one of them. One line costs the same however many there are, and it says what the agent needs: that they exist, how to search them and how to read one's guide. The line needs an anchor: it is written only with a KB of the session's own, so a session made only of reach KBs is rendered as before and bounded by D2685.

**Alternatives rejected.**
- Repeating the number 16 in the sentence: it would drift from the server's cap; the constant lives in `contract`, which the server cannot be imported from, and the server aliases it.
- Cutting a long name to fit: a cut name is not a name an agent can pass as `kb`.
- A setting for the number of names: the line is a fixed cost like D2685's.

**Consequences.** This change adds the renderer and the option; the guide and the managed block that fill it come with their own changes. `lineageSearchMaxKBs` is now `contract.SearchMaxKBs` (same value, 16).
