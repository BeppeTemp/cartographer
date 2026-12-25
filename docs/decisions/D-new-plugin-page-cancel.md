---
topic: architecture
amends: D100000
---

# D-new-plugin-page-cancel — A plugin's page cancels a call with `{id, cancel: true}`

**Decision.** A page stops one of its calls by posting `{id, cancel: true}` over its port. The Atlas aborts that request
and answers `{id, error: {message: "cancelled"}}` once. The server takes no new route or field: the abort of the request
ends the tool's context.

**Why.** The only abort was the page's unmount, which loses the page's state, while an unwanted call held the plugin's one
slot until it ended or timed out. The rules:

- an unknown or finished `id` is ignored without an answer, because a cancel that crosses the answer is a normal race;
  any other key, or `cancel` other than `true`, is `bad request`;
- a cancelled request leaves the count of requests in flight at once, before the server has noticed: the user stopped
  waiting, and the plugin's slot still bounds the server;
- the Atlas keeps a table of ids, matched as sent, and a cancel reaches every request in flight with that id, since pages
  may already reuse ids;
- the handshake stays `version: 2`: an older Atlas answers `bad request` and keeps the call running, and a new one never
  answers that to a valid cancel, so a page can tell them apart;
- the audit records a cancelled call as `application_error`, like any tool result that is an error.

**Alternatives rejected.**
- A shorter `call_timeout`: it also cuts the calls the user wants.
- Leaving the page: it loses the page's state.
- Refusing a second request with a live `id`: it changes what pages do today, and the refusal would read as the live call
  failing.
- A version bump: the init message would change for pages that never cancel.
- The `cancelled` audit outcome: the cause would have to be threaded through the tool call, for no change of behaviour.

**Consequences.** Each request is answered at most once. A call cancelled while it waits for a slot fails `cancelled`, not
`busy`. A script inside a `kb.call` stops only when that core tool returns.
