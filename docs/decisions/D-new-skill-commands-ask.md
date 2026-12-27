---
topic: sync-provisioning
amends: D1141, D2772
---

# D-new-skill-commands-ask — What a skill runs on load, and an agent's permission mode, ask for an approval

**Decision.** A KB skill whose `SKILL.md` holds commands the client runs, and a KB agent whose `permissionMode` lets
the client act without asking, are installed only after `cartographer approve`, like a hook:

1. A skill asks when a file named `SKILL.md`, at any depth and in any case, holds the dynamic-command token anywhere,
   fences included. It is the expression the approval hash uses.
2. A nested `SKILL.md` is judged like the top one, for `hooks` and MCP keys too.
3. Other Markdown files of a skill do not ask.
4. An agent asks when `permissionMode` is not `default`, `manual`, `plan` or `dontAsk`. Empty or null asks for nothing;
   an unknown word, another case, a list or a map asks.
5. `allowed-tools` or `tools` alone do not ask; they are shown when the artifact waits for another cause.
6. An agent's body does not ask.
7. No new approval scheme.
8. Installed copies are kept while they wait.
9. The one-time migration of D1166 is unchanged, and approves these too on a client that never ran it.

**Why.**

1. Sharing the expression means the gate cannot ask for what the hash does not cover. It is wider than what Claude
   Code runs (it wants a blank or a line start before the inline form), so `println!` in backticks costs one approval.
2. A client may load a nested one, and the hash already covers it whole for that reason.
3. The model reads them, the client does not run them; their edits stay free (D2772).
4. Two of the other modes still ask, one is read-only and one refuses what would have asked.
5. They start nothing by themselves and are common: a prompt for each would teach people to approve without reading.
6. It is a prompt, and the clients that get an agent as a skill (Crush, Pi) lack the command syntax.
7. `v1` already covers whole a `SKILL.md` with the token and a nested one, and an agent's frontmatter.
8. Removing them would break setups at an unattended sync.
9. It records what was already installed, whatever made it wait.

D1141's "runs nothing of its own" and D2772's skill body left out of the approval are read through this decision.

**Alternatives rejected.**

- Judge only what the client's own pattern runs: the gate and the hash could part.
- Ask for every `allowed-tools` or `tools`: approval without reading.
- Remove installed copies that begin to wait: setups break unattended.

**Consequences.** Like any artifact that waits, these resolve placeholders only through the person's `paths:` and their
own KB (`resolveFor`). Installed skills and agents of the two kinds stop updating until approved. A `SKILL.md` or agent
that gains a reason to ask only once its placeholders are expanded is not written: the gate read the source.
