---
topic: control-plane
amended_by: D2757
---

# D2600 — kb_status tells an agent which KBs a KB depends on and which depend on it

**Decision.** `kb_status` carries `relations` (`depends_on` with `resolved` and `unresolved`, and `dependents`) for a caller who reads the KB whole, and the operating guide gains one fixed line pointing at it. A KB with no declared `depends_on` and no dependent has no `relations` key; a relations source that cannot be read gives `relations_unavailable: true` and a reason, never an empty field.

**Why.** An agent connected over MCP could not tell which KBs are worth a `[[kb:<name>/<id>]]` link: the data existed (`relationViewFor`) but only the Atlas showed it. The guide already says how to write the link, so the missing half is where to learn the candidates. A dependent is found by scanning the other mounted KBs the caller reads whole, because `settings.yaml` is a whole-KB file: a partial reader learns nothing from it, and an unreadable or unmounted KB is never inspected, so the answer is byte-identical to the one of a server where it is not mounted. The cost is one relations resolution per readable mounted KB per call, bounded by the memoized relations read; a failed read of any inspected KB makes the whole field unavailable rather than a partial list.

**Alternatives rejected.** `atlas_overview`: not per KB. The client-written instructions block and the 400-byte entry paragraph: signed or budgeted text that would name KBs. Naming the KBs in the guide: it would need per-caller filtering; the fixed line names none. Skipping an unreadable-source KB in the dependents scan: it would turn a failure into "no dependents". The names `depends_on` and `dependents` follow the settings key.

**Consequences.** The field is computed per request for the caller and must never enter a cached body (a test pins it). `initialize` and `kb_guide {}` decide the line from the same helper over the served KBs and must keep agreeing. The line is outside `GuideOperational`, so its byte budget is unchanged; its own length is pinned. The same field also carries `contains` and `contained_by`, read with the same rules (the reverse scan on mounted KBs read whole); a cycle is listed, not judged. This supersedes, for `kb_status`, decision 3 of `kb-contains` ("`kb_status` gains no contains view, only the malformed-item findings"): the key itself stays a grouping that changes no sync, binding, closure or inheritance. The guide line is rendered when a served KB declares either key.
