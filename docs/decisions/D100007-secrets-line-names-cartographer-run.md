---
topic: control-plane
amends: D1101
---

# D100007 — The secrets line names `cartographer run` for every caller, conditional on the client

**Decision.** The guide's secrets line for a caller with authority, the `secret_resolve` description, its `reveal` property and `service_get` name one way to use a value without printing it: run an approved skill script that declares it in `run_env` with `cartographer run` (with the Cartographer client installed), `reveal: true` being the last resort. The operator split of `secretsSentence` is dropped. This amends D1101 and the guide's "naming no CLI command" clause: a CLI command may appear in generic wording when it is stated as conditional on the client.

**Why.** #2825 steered only the operator branch; the generic one, which the server serves whenever it cannot tell a client is present, kept the old text, and in a headless test 4 of 5 agents on such a connection called `secret_resolve` with `reveal: true`. The cost: a generic connection may read a command it cannot run, which the condition on the client states.

**Alternatives rejected.** Keeping the split and widening `addressesOperator`: it would send the command to connections that are not a client's. A tools-only generic wording without the command: it is the text that failed.

**Consequences.** `addressesOperator` stays for every other text, and `TestGenericConnectionIsNeverToldToRunACLICommand` still bans any other command; it allows only the conditional `cartographer run` phrase of the secrets steer. `GuideOptions.Operator` is removed.
