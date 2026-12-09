# AGENTS.md — the Surveyor

The model client, the agent loop and the runner of `cartographer surveyor` (D1258). This package is named for the Surveyor: the command, the packages, the routes and the wire fields all say `surveyor` (D1856, which narrowed D1442), and a guard test in this package fails when the old name comes back. A defect here spends
money and writes to KBs when nobody is looking.

- **No secret anywhere**: the config names environment variables (`*_env`); a value never reaches a
  log line, a `log_append` entry or an error. Types with a key redact in `String`/`GoString`.
- **A KB never selects code**: the runner dispatches registered task kinds only; their instructions
  come from the config directory or the binary, never from what a KB contains.
- **The budget is rebuilt from the KBs' logs, never from local disk** (`budget.go`): a Surveyor has no
  volume. The closing entry's format is the contract the reader parses.
- **`serve` never links this package** (the binary does: `cartographer surveyor` is a subcommand of the same executable), and this package imports no `internal/mcpserver` or
  `internal/kb` (`imports_test.go` pins both).
- **Shutdown writes the closing entries through the short-timeout caller** (`RunnerOptions.CloseCallers`):
  client calls take no context and time out at 30 s, more than Kubernetes' grace period.
- **A `NoModel` kind never reaches a model client** (`repair.go`, `Kind.NoModel`): its entry has no profile, the runner skips the grant gate for it, and `Runtime.Profile`/`Model` are zero; a kind that needs a model must not set it.
- **Adding a task kind**: declare its options in `internal/surveyorconfig/schema.go`, write the kind
  (`Name`, `Options`, `Validate`, `Build` returning an `Instance`) and add one line to `DefaultKinds()`.
- **A synthesis write never targets an existing concept and never uses a blocking contradiction kind**
  (`synthesis/guard.go`, D1263): hypotheses are gap Contradictions created at a deterministic id; the guard,
  not the server, keeps D1263.
- **A prompt task's log lines and trailers come from the guard (`prompt_guard.go`), never from the model**: nothing under `surveyor/` in the log is written by a model, and its marker path stays apart from the budget's by the bracketed prefix.
- **A Surveyor never writes `kb-doctor`** (`doctor.go`, D1436): every entry it files passes `noMarker` and a model's write carrying the marker is refused, or a run would silence `doctor_suggested` with the debt still there.
- **An ingest write reaches only the claimed unit's `targets`, or creates a new `Contradiction`** (`ingest_fetch.go`, `mayWrite`): the prompt asks for it, the guard enforces it, and the unit, other units, any `IngestPlan` and any `Source` stay the Surveyor's. A new write tool of the ingest allowlist goes through `refuse`.
- **A doctor write reaches only what its item names** (`doctor.go`, D1436): the guard fences each tool to the item's pages or map, with the arguments and frontmatter keys it lists, and `doctor_allow` turns rules on; a rule needs a fence before it needs a tool, and a rule always on never edits a body. `doctorRepairs` is an allow-list: a repairable check stays out until it is named there. `map_update` replaces `field_values` whole, so `fenceMap` adds back what the map declares. A tool `tools/list` does not advertise (`concept_merge`, `concept_archive`) never reaches a model: the allowlist intersects the list.
- `synthesis/` defines its own `ToolCaller` and never imports this package: the kind (`synthesis.go`) imports it, so the other direction would be a cycle.
- **The beater never blocks the runner** (`beater.go`, D1259): `Beat` only copies a snapshot under a mutex, a
  separate goroutine sends it, and a failed beat, a `404` or a `426` (component protocol refused: logged once per distinct window, never an exit) is a log line that leaves the idle signal unknown.
- **The beater bounds its wait on the runner** (`beater.go`, D1259): `Beat` copies a snapshot under a mutex and a
  separate goroutine sends it; only the first and the closing beat are sent synchronously (each at most 5 s,
  queued behind `sendMu`), and a failed beat or a `404` is a log line that leaves the idle signal unknown.
  Server timestamps are compared with each other (`now` against `last_activity_at`), never with the surveyor's clock.
- **A connector's tools are allowlisted by the config, never by the server** (`connector/`): deny by
  default, enforced on the call too; the model sees a tool's schema without its prose (`stripSchemaText`, an allow-list of structural keywords), refused and never cut when over its bounds; they reach the unit-execution task only. No KB tool name contains
  `__` (a test in `internal/mcpserver` pins it). A child process gets only the variables the config lists
  (`connector.ChildEnv`), so the model key never reaches third-party code. A feed's cursor is written only
  with `if_match` (`feed/`).
  A Source can name only a recipe or connector in the binary or the config, never code, a command or a
  path (`recipe/`); the git reader refuses any host outside `git.allow_hosts` before a clone, and
  `recipe_test.go` pins the refusals (file, ssh, userinfo, local path, `..`, symlinks).
- **An exec recipe is argv, no shell, with a listed environment** (`recipe/exec.go`, D1262): its command, args and env names come from the config
  only; the redaction and process-group-kill tests in `recipe/exec_test.go` pin it. A feed poll is sent `list` only (`source test` also sends `spec` and `check`); a system recipe is sent `check`, then `list` only with the `recipe.Verified` it returned. A verb the script does not implement exits 64 (`recipe.ErrUnsupported`).
- **A Starlark recipe is an exec recipe whose child is a function** (`recipe/starlark.go`, `internal/plugin/starcore/recipes`): the dict it returns is written as the lines an exec script prints and read by the same parser, it shares `execSlot`, and `env.get` reaches only the manifest-declared names the config maps. The Surveyor links `starcore`, never `internal/plugin/star` (`internal/boundaries`).
- **A system lister's output is data** (`poll_system.go`, `system/`, D1372): the poll's model never reads a snapshot, a system unit has no tool on the observed system, and `ListSystem` is unreachable without a `Verified` (the comment next to it says why).
- **The poll's unit ID is its idempotency token** (`poll/`, `poll.go`, D1262): per entry the order is unit exists -> skip, register the Source, reset it to `pending`, create the unit; the cursor moves only after every entry. `TestPollCrashBetweenStepsConverges` pins it. Git commands run in a clone take `gitx.AnonymousReadEnv`.
- **A `repair` task is only half of the handover** (`repair.go`): Meridian pauses its timer for a KB only after it has served that token a successful `kb_repair check: auto` itself, so never fake the declaration or skip the call (D1892).
- **A new unexpected-server-answer path calls `CandidateLog.Note` (`feedback.go`, D1925) with a kind, a tool name, a code and the KB, and nothing else**: never the error text, the arguments or the result body (an error can quote page content, and the candidate leaves for a public bug report); a decode of a documented result calls `NoteContract(tools, tool)`. The Surveyor sends ages, Meridian dates them.
- **An error that can be temporary backs off and retries; it never switches a function off for the life of the process.** A 404 after a server restart or an expired claim is gone on the next call, and a Surveyor that gave up on it stays silent until someone restarts it.
