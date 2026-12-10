---
topic: architecture
amends: D1937, D1739
---

# D2699 — a server script calls its dependencies' exports on the same KB, each under its own pin

**Decision.**
- **Same rules.** A server script registers `export(...)` and calls `plugins.call(...)` by the rules of the client (D2698): `depends` bounds the calls, the chain, count and JSON limits are the runtime's.
- **The callee's pin.** The callee must be a pinned, enabled server plugin with the scripts family, pinned on the KB of the call, meeting the range and registering the export. It runs with its own manifest permissions, settings and pin (`allow_hosts`, `allow_private_hosts`, `allow_insecure_http`, `call_timeout` as a ceiling a caller's deadline can only shorten), never the caller's.
- **The caller's KB.** The callee's `kb.call` is the call's own adapter: the same KB and the same principal, so the write veto, authorization and audit are the caller's. A read-only narrowing is passed on and a `writes=False` export forces read-only.
- **The slot.** A nested call runs inside the slot the top-level call holds and never waits on it; a second top-level call waits as before (D2697).
- **Never served.** An export is not a tool and `plugin validate`, the preview and `plugin vendor` list it as an export.
- **Operator reading.** `plugin vendor` of a server side prints each dependency's server exports and permissions found in the `--to` store, with the digest, saying they run with the dependency's own pin.

**Why.** D1937 kept the server side to data so that a KB behaves the same everywhere; a script that reaches another script does not change that as long as nothing is borrowed: the operator approved each plugin's digest and pinned each on its KBs, so a call crosses only what both pins allow. Running the callee under its own pin means a host the caller's pin grants never becomes reachable through it.

**Alternatives rejected.**
- *The callee running with the caller's pin.* It would widen the caller's hosts by the callee's code.
- *A callee pinned on other KBs.* The call is on one KB; a plugin the operator did not put there must not run there.
- *A second slot for nested calls.* It would let two scripts run at once, which the slot exists to prevent (the heap watch samples the process).

**Consequences.**
- **`depends` bounds server calls too** (D1739's lifecycle on the client is unchanged; a server plugin's `depends` is not checked at start).
- **What any later change must preserve.** A callee never runs with a host, env or write right the callee's own manifest and pin did not give.
