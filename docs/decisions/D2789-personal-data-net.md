---
topic: control-plane
amends: D907
---

# D2789 — personal data is a per-KB policy: the one check a setting may lower

**Decision.** The `personal_data` lint check is reported on every write and by `lint`, and what it does is the KB's `settings.yaml` `personal_data` key: `warn` (the default) lets the write pass with the finding in its result, `block` makes the write gate refuse a write that introduces one, `off` evaluates nothing, in the write result, in `lint.Run` and in `CheckConcept`. Every other check stays fixed. The check is registered as not `AvoidableAtWrite`; the gate keeps it only when the KB says `block`.

**Why.** D907 says no setting switches a check off or hides a finding, and that is right for lint hygiene: a writer can always avoid a broken link. Personal data is different in kind: a KB that documents customers or staff legitimately holds an address or an IBAN, so no rule from outside can say "refuse it" for every KB. The policy belongs to the team that owns the KB, written in a file no MCP tool can write (`settings.yaml`, D746), so a writer cannot loosen it. This is the narrow exception to D907, and it is one check only. The detectors, the fence rule and the no-echo rule are in D2788; secrets stay fixed and scanned inside fences (D1202), because a token is a token anywhere.

**Alternatives rejected.**

- Registering the check as `AvoidableAtWrite` and giving the key only `off`: a KB could not choose between reporting and refusing, and `warn` would not exist.
- A per-map or per-page waiver: a page that carries the value is the case the policy is about, and a waiver written by the writer is what D907 removed.
- Keying the gate on the whole message, as for other checks: the message carries body line numbers, so an edit that shifts a value would read as a new finding. The gate keys on the kind and location (the message up to a fixed mark) and compares the count: editing a line is not a new finding, adding a value is.
- A `Key` field on `lint.Finding`: it is copied and serialized in many places; a message with a fixed head and a trimmable tail is the smaller change.

**Consequences.**

- The mode is read from the working copy's `settings.yaml` once per lint call and once per gate judgement; an absent key, an unreadable or unparseable file, or another value is `warn`, and another value is reported in `settings_findings`.
- In `block`, the refusal is the existing `write_gate: refused` result: the finding names the kind and the location and never the value, and nothing of the value reaches stderr, the audit log or a git object (the gate's quarantine keeps the refused blob out of the repository).
- A page that already held data and is edited without adding any, or moved, is not refused; one that adds a value of a kind or location it did not have, or raises the count, is. A KB that is not a git repository has no gate and reports the finding without refusing.
- Redacting personal data when it leaves the tools on read is a separate item; this decision covers the write path only.
