---
topic: transport-auth
---

# D-new-model-headers — A model profile sends extra headers read from the environment

**Decision.** `models[].headers` maps a header name to the name of the variable holding its value. The
values are read at load, scrubbed from every error text whatever their length, longest first, sent
before the provider's own headers, and dropped, with `x-api-key` and `Authorization`, once a redirect
chain leaves the first host and port. At most 16 headers per model, a name at most 64 bytes, a value at
most 1024 bytes with no control character but a tab. Names the client or the HTTP transport own are
refused. Relates to D1258, D1259 and D1262.

**Why.** A gateway in front of a model can require a tenant, a cost centre or a gateway key, and the
only way to add one was a second local proxy. A value may be a secret, so it is handled like the model
key: never in the file, a log, an error, a report or a printed type. A rotated variable needs a restart,
as for `api_key_env`. A one-character value blanks every occurrence of that character in an error text:
a poor message, never a leak. An unset variable is a start error, unless the load asks for no model keys.

**Alternatives rejected.**
- A second local proxy in front of the model: one more process to run only to add a header.
- Literal values: a secret would sit in the file; non-secret literals would take a key of their own.
- A second `static_headers` key now: nobody needs it, and adding it later is compatible.
- A minimum length for scrubbing: it would let a short secret out.
- Resolving at each call: a failure would come in the middle of a run.
- Judging a redirect by the current host against the first: Go copies the headers of the initial
  request again at every hop, so A to B to A would carry them back.
- Comparing the scheme too: it would break a gateway that upgrades to TLS by a redirect.

**Consequences.** A new name in the refused list breaks configurations that use it, while lifting a
refusal does not. A new place that prints a `Profile` or a model client prints header names at most.
`models[]` stays out of the settings report.
