---
topic: architecture
amends: D1739, D1746
---

# D2698 — a plugin exports functions, and `depends` bounds the calls a dependent makes under the callee's own permissions

**Decision.**
- **Registration.** `export(name, impl, description, params, writes)` is a third registration kind beside tool and command, by the rule of a tool. It is never a command, an event or a served tool.
- **Call.** `plugins.call(dep, export, ...)` is a call-time module. The runtime checks the rules (dep in the caller's `depends`, no self call, no cycle, at most 4 deep, at most 50 per top-level call (one counter through the whole chain), JSON in and out); the host resolves the callee.
- **Permissions.** The callee runs its approved tree with its own manifest permissions, settings and KB access, never the caller's and never their union. Read-only narrowing (a read-only session, a `writes=False` tool or export) is passed on and never cleared.
- **State.** The callee must be active under the same `core.State` as a command (enabled, approved at its digest, tree intact) and meet the range. The caller's state is never touched by the callee's.
- **Consent.** The caller's preview lists each installed dependency's exports and permissions and says they run with the dependency's own approved permissions.

**Why.** Plugins that depend on each other could only be checked at install; the dependency gave nothing at run time, so shared code meant copying or a second approval path. Running the callee under its own approval means a consent is never borrowed: what a plugin can do is what its own preview showed, however it is reached. A cycle and a depth cap keep a chain bounded without a scheduler, and a chain never holds a plugin twice, which is stricter than refusing a repeated export.

**Alternatives rejected.**
- *The callee running with the caller's permissions.* The caller would hold powers it was never shown for that code, and the approval of the callee would mean nothing.
- *The union of both.* It widens the caller's consent by the callee's.
- *`load()` across plugins.* Two trees would share one digest and one approval.
- *Cascading approvals on update.* A dependency's update would then change the caller's state; it changes nothing (D1739's lifecycle is unchanged: `depends` still checks at install, enable and update, and now also bounds the calls).

**Consequences.**
- **`depends` is no longer only a check.** It is the list of plugins `plugins.call` may reach; the lifecycle commands are unchanged.
- **One more call-time module** and one more registration kind in the runtime (D1746). The step cap, the wall clock and the heap watch of a nested call are its own, taken at each call, sequentially under the caller's.
- **What any later change must preserve.** The callee's permissions are its own; a call never clears a narrowing.
