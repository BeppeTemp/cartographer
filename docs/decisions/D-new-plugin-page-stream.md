---
topic: architecture
amends: D100000
---

# D-new-plugin-page-stream — The script chooses what a page receives in pieces

**Decision.** A server script decides what its plugin's page gets while a tool runs: `http.request` hands a successful response to the script's `on_line` function one whole line at a time, and a builtin `emit(text)` sends partial text to the page. A caller over MCP receives only the final result, where `emit` does nothing and is not an error. The relay answers as newline-delimited JSON, on the same POST route, only when the Atlas asks for it and only after the first `emit`. The partials of one call total at most 1 MiB, counted apart from the result, and `emit` never waits for the page: a reader that does not keep up cancels the call.

**Why.** A page that waits for a long model answer shows nothing until it is whole. Only the script knows the format of what it reads and which parts the page may see. Lines, not byte pieces, because model endpoints answer in lines and Starlark has no cheap way to reassemble them. The cost is that every plugin that streams parses its model's format itself, and that a response with no line breaks cannot be read this way.

**Alternatives rejected.**
- Forwarding the raw bytes to the page: it would have to know every model's format and could see parts the script would have removed.
- An event stream or a WebSocket for the relay: the route is a POST with a body, and newline-delimited JSON needs no framing parser.
- Byte pieces for `on_line`: every script would have to buffer and split them.
- Counting the partials with the result: a script that emits the answer and then returns it would be counted twice.
- `emit` blocking until the page reads: a slow or absent reader would hold the script.

**Consequences.** `on_line` is part of the shared `http.request`, so it works on every host and changes no permission: the caps and the address rules are those of a whole read. `emit`, the relay's stream and the page's messages build on it, which amends D100000's exclusion of streams.
