---
topic: architecture
amends: D1746
---

# D2889 — One script slot per plugin, at most four at once, instead of one per process

**Decision.** A server script call takes its plugin's slot, then one of `maxConcurrentScripts` (4) process-wide slots,
always in that order (`internal/pluginserver/call.go`). Two top-level calls of one plugin never run together; calls
of different plugins do. A call that holds a slot and calls an export (its own plugin's or a dependency's) runs inside
it and waits on no slot, as before: a dependency's export may then run beside a top-level call of the dependency, as it
could not before, which is harmless to the script (each call has its own thread; only the `state` store of D2893 is shared, one operation at a time, so a `get` then a `set` can lose an update) and keeps a chain free of deadlock. Waiting counts in the call's timeout, and a call that cannot get both slots in
time fails `busy` and gives back what it took.

**Why.** With one slot per process, a call that waits on the network for minutes (a model generation of an LLM
plugin) made every other plugin's tool fail `busy`: a forum, a chat page and a deadlines page all stopped behind it.
The slot existed for the heap watchdog (D1746), which samples the whole process: two scripts at once each see the
other's allocations.

**Alternatives rejected.**
- Unbounded concurrency: the watchdog bounds growth per call against its own baseline; many scripts at once would each
  start from a baseline the others already raised.
- A per-script heap measure: Go offers no per-goroutine allocation counter cheap enough to sample every 5 ms.
- Releasing the slot while a script waits on HTTP or `kb.call`: the script's state stays live during the wait, and
  the watchdog's baseline would no longer be its own.

**Consequences.** The process still grows at most `MaxHeapGrowth` above the baseline of any running call, so the cap
only tightens: a script may be cancelled for its neighbour's memory, which the cancellation message now says
(it names the process's heap). Calls of one plugin stay serial, so a script never meets another call of its own
program. Four is a constant in code (`maxConcurrentScripts`), not a setting.
