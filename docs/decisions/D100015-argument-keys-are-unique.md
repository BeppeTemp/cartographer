---
topic: control-plane
---

# D100015 — The keys of a tool call's arguments are unique

**Decision.** A tool call whose arguments give a key twice in one object, at any depth, is refused for every caller
and transport with `forbidden: bad_arguments`, before any other check. Two keys that differ only in case count as
the same key outside free-form data (`frontmatter` and the other maps of the caller's own keys), and an argument
name, in the argument object and in the objects of its top-level lists, is written in lower case.

**Why.** JSON leaves the meaning of a repeated name to the reader. One stated meaning per call, the same for every
part of the server and for the client that wrote it, is possible only when no name is given twice.

**Alternatives rejected.** Keeping the last value, or the first: the caller is not told that part of what it sent
was dropped. Refusing only for callers with limited access: the same call would mean different things by token.
Folding case inside free-form data: `Title` and `title` are two frontmatter fields.

**Consequences.** A client that repeated a key is told to send it once. A new argument that is a map of the
caller's own keys is added to `freeFormArguments`; until then keys in it differing only in case are refused.
