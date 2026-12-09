---
topic: architecture
---

# D2675 — what a script hands to Go is bounded by the length or depth of its argument

**Decision.** The step cap and the cancellation of a Starlark thread are looked at between bytecodes, so a builtin that loops or recurses in Go is bounded by what it is given. The pure runtime (`pureModules`) therefore predeclares `range`, which refuses a length over `MaxRangeLen` (1<<24), and wraps `json.decode`, which refuses a text nested past `MaxJSONDepth` (512) before parsing it, and every builtin that renders a value, `str`, `repr`, `print`, `fail`, `json.encode` and `json.encode_indent` (and the encoder of a tool's `params` at load), which check each positional and keyword argument and refuse a value nested past the same depth or expanding to more than `MaxRenderNodes` nodes before rendering it (a cycle is not followed: `str` prints it as `[...]`). A refusal is an ordinary script error, so a load, a tool, a command and a recipe verb fail with a message and the process goes on. The first Ctrl-C of a command that runs a script in the client process (a plugin command, `cartographer call`, the MCP bridge, `surveyor source-test`) cancels its call and gives the default action back, so a second one ends the process.

**Why.** A Go stack overflow is a fatal error, not a panic: no `recover` catches it, so one script, or one feed answering with megabytes of `[`, killed the Surveyor, the bridge and the install preview that runs a script before any approval. `max(range(1<<62))` ran forever in one step, past the step cap, the timeouts and Ctrl-C. A cap on the argument is the one check that holds before the Go code starts.

**Alternatives rejected.** Raising or catching the Go stack limit: the overflow stays fatal. Running scripts in a child process: a large change to a runtime that is linked into the server, the Surveyor and the client. Patching the interpreter library: a fork to carry. Counting steps inside builtins: the library offers no hook.

**Consequences.** Not covered, and noted as a limit in `docs/plugins.md`: the string operator `%`, `str.format` and the hash of a very deeply nested tuple used as a dict key reach the same recursive code without a builtin to wrap, and arithmetic on very large integers (repeated squaring) is one step that can run long. A script that loops over a range above 1<<24 must page it. `json.indent` takes a text, not a value, and is not wrapped. A new builtin that iterates its argument, or recurses on it, in Go needs the same bound.
