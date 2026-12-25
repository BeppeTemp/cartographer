# AGENTS.md — control plane

The MCP protocol and the tool registry. Every invariant below is enforced by a
test or a decision record: none of them is a preference.

## Adding a tool

1. `func toolName(k *kb.KB) Tool` in the `tools_<domain>.go` that owns the domain.
2. Handler: deserialize args → call `kb`/`okf` → `textResult`/`errorResult`.
3. Register it in `RegisterKBTools` (`tools.go`). A new tool is core or advanced: add it to the agent list of `TestServer_ToolsProfile` or to `advancedToolNames`, and give it a resource class in `policy.go` (`resourceClassForTool`), or registration panics.
4. Test in `server_test.go`. A new read route or read tool gets a row in the derived-view table (`derivedview_*_test.go`), or an exemption with a reason: `TestDerivedViews_Every*IsCovered` fails otherwise.
5. A new write tool is closed under a `writes: drafts` rule (`authorizeShaped` refuses it as `drafts_only`) unless you add it to `draftsWriteTools` (`policy.go`) with a test; `TestDraftsOnlyClosesEveryOtherWriteTool` walks the registry.
   A new helper that decides a write by rule uses `Policy.WriteMatch`: the `Allows*` family silently ignores a drafts-only rule for a write, so a helper built on it refuses every write under that rule and no test fails.
6. `make gate` green. A new tool grows the cells of `TestFixedCallCostBudget` and must fit their budgets.
   A tool that reveals or changes a secret goes in `secretTools` (`policy.go`) and in `TestSecretsNoneTools`, or a `secrets: none` token slips past it.
7. Update `docs/control-plane.md` §MCP API, and add a decision file if the choice
   is architectural or a contract (D672) (`make decisions-new`; the release PR regenerates the index (D328)).

## What you must not get wrong

- **A component route (what the Surveyor or Compass reports) goes through `internal/componentproto` and `handleComponent`**, never a path literal: `TestComponentRoutes_TableMatchesComponentproto` and the docs test fail otherwise. The protocol rule (N-1, N, N+1 served, else `426`) is `checkProtocol`. **Each route admits an explicit list of token kinds** (`admittedKinds`, `requireKind`), the 0.28 aliases included: a kind not listed is `403 wrong_token_kind`, so a new kind is closed everywhere until admitted.
- **A text a connection can receive carries no `cartographer <command>` unless it
  is chosen by connection kind** (`addressesOperator`, D1101). Add the generic
  wording beside it; `TestGenericConnectionIsNeverToldToRunACLICommand` fails
  otherwise. Scenarios in `test/e2e/` grep these texts too, and `make gate`
  does not run them: a wording change runs `make e2e` before the push.
- **A path an artifact tool names has no hidden segment, and a tool that moves a whole folder
  checks what is inside it.** `classifyArtifactPath` refuses any segment that starts with a dot (a
  nested `.git` is no part of an artifact); `artifact_move` and `moveLegacySkill` carry a folder
  whole, so they walk it with `hiddenEntryUnder` first. The commit side holds the same line: `gitx.Commit` and
  `CommitPaths` refuse a gitlink (`gitx.ErrGitlink`). A new tool that writes under `skills/` or
  `hooks/` goes through the guard; one that renames or copies a directory checks its contents.
- **The plugin page relay (`POST /api/ui/v1/plugins/{plugin}/call`, `uiapi_pluginrelay.go`) is the one POST of the UI API and sits outside `apiRoutes`, as a branch of `handleUIAPI`.** It admits an explicit kind list (`relayKinds`), reaches a plugin tool only when `Tool.Plugin` is the plugin, `Tool.Atlas && Tool.ReadOnly`, and goes through `srv.callTool`, never around `authorize`; it requires its own `Origin` because `OriginGuard` lets a missing one through. It answers newline-delimited JSON (`uiapi_pluginstream.go`) only when `Accept` names it and only after the first `emit` (nothing is written before), clearing the read deadline; `emit` never blocks, and a page too slow to follow cancels the call.
- **A UI API read route is an entry of `apiRoutes` (`apiroutes.go`) with a tier and a summary**, never a `case` in a dispatcher: `TestAPIRoutes_TableIsComplete` fails otherwise.
- **A tool's `ReadOnly` field and `readOnlyToolNames` are two halves of one fact.**
  `client.ReadOnlyToolNames` (`internal/client/readonly.go`, where a tool author adds the name) is the source-of-truth list; `TestReadOnlyToolsGolden` builds
  a real registry and fails if they diverge. A new read-only tool that is not in
  the list is refused for a `kb:<name>:r` token; a mutating tool wrongly in it is
  a privilege escalation.
- **The `?access=read-min` listing (`readMinTools`, `readprofile.go`, D1184) stays inside
  `readOnlyToolNames`**: `TestReadMinToolsAreReadOnly` enforces it, and a write is refused
  at the routed authorizer with `read_only_profile`, never left to the target KB.
- **The docs runner (`internal/docskb/runner.go`) runs the routed read-min mount in-process** (no socket): a change to `readMinTools` changes what it exposes.
- **A JSON tool result is built with `jsonResult` (`protocol.go`), compact.** `MarshalIndent` in
  a non-test file is refused by `TestNoIndentedMarshalInToolResults`, and `TestToolResultGolden`
  proves a result is its `testdata/results` golden up to whitespace (D1185).
- **A handler never takes the lock, never commits, never syncs.** `gitwrap.go`
  wraps every write with the per-KB lock, the commit and the git sync. Doing any
  of it inside a handler double-commits or deadlocks. The only exceptions are
  `concept_transfer` (D760) and `artifact_move` (D782), which span two KBs and so own both
  locks and both commits, through the shared `twoKBMove` (`twokbmove.go`); a tool that needs
  that has to say why in its decision. `git_conflict_resolve` is the third: it takes the KB
  lock itself and finalizes merge, commit and push of the conflicts it settles
  (`kb.FinalizeConflicts`, and `kb.FinalizeConflictsKeeping` which also reports the uncommitted paths it left in the tree), because `gitWrap` refuses a
  write while conflicts are open; the tool syncs by itself, only before it merges the last resolution. A client of `twoKBMove` must supply
  `TargetFiles`: `git add -A` skips a file an ignore rule matches without an error, and the
  skeleton checks the target commit's listing against it before the source is touched (#845).
- **`import_session` commits only through `gitWrap`, on its `commit` action** (`importCommitTool`); a `commit` with `dry_run` is a preview (`Tool.Previews`), never `WritesNothing`. The stage actions touch local state only (`importstore.go`) and take no KB lock; the session is removed from `AfterCommit` (a local removal, no KB call, no hook), never from the handler.
- **A hook call never happens inside `gitWrap`, `reauthorizeUnderLock` or anything under `k.WithGitLock`.** The write veto (`vetoWrite`, `writeveto.go`) runs in `callToolChecked` for a call `callWrites` accepts (a tool that commits: `GitWrapped` or `OwnsCommit`, and not `WritesNothing`, such as `kb_repair` in dry run: a new tool that commits without `gitWrap` sets `OwnsCommit`), after the core authorization and before the handler; a slow hook then delays only its own request. `TestNoHookUnderTheLock` and `TestWriteVeto_SlowHookIsNotHeldUnderTheKBLock` enforce it.
- **A preview writes the tree and `gitWrap` restores it** (`Tool.Previews`, `concept_batch` `dry_run`): the previewed pages are on disk, visible to lock-free readers, until the restore (the window a refused write has today). A tool that previews sets `Tool.Previews`, never `WritesNothing` (it hides the call from the write veto); the restore stays in `gitWrap`, under the lock, never in the handler.
- **A write in another KB is that KB's own tool call through `Deps.CallKB`, made after the origin's lock is released, with a fixed `reason` carrying no text of the origin** (`withCrossRewrite`, `crossrewrite.go`); never `WriteConcept` or a commit of a second KB from a handler, and never from `AfterCommit` (it runs under the lock).
- **Do not `os.WriteFile` a path you have not `Lstat`ed.** The KB side refuses to
  traverse a symlink for a reason: writing through one truncates the target
  instead of replacing the link, which is how a single sync modified 23 files in
  an unrelated checkout (D148).
- **A fact about the request (`unknown`, `renamed`, `provisioned`, `readonly`) rides the
  context, never the cached routed view.** The view is shared by every URL that
  resolves to the same set, and the target KB's server (where the doctor nudge
  runs) is not the view. For the same reason `initialize` instructions are set
  per handshake by `guideMiddleware`, not at build time: the SDK server is
  memoised (D1097).
- **Tool names are part of the public contract.** `TestDocsToolNamesExist` fails when a
  doc, a bundled skill, `.claude/` or an area `AGENTS.md` cites a tool that is not
  registered; `TestToolTableMatchesRegistry` and `TestToolTableParametersMatchSchemas`
  fail when a tool has no row in `docs/control-plane.md`, a marker or a parameter
  disagrees with the registry (D101, D1125). Renaming one is a breaking change,
  not a cleanup.
- **Age and recency are computed on the server's clock, from the time the server received the datum**, never from a time a client or a Surveyor declares: a skewed or hostile clock would make a stale report look fresh (the surveyor and component routes: `uiapi_surveyors.go`, `uiapi_surveyorruns.go`, `uiapi_components.go`).
- **A free-text field that reaches the server unchecked is not shown to a principal that sees other KBs**: check its scope first, because what one KB's writer typed would otherwise read as another's.
- **A finding, API field or view that names another KB goes through `Finding.OtherKBs`/`Finding.ClearedBy` and `crossFindingVisible` (findings; an orphan a cross edge would clear is hidden from a reader of that KB, never suppressed in the shared lint), `crossStateFor` (links; a page's edges and backlinks: `crossEdgesOf`, a backlink only when the caller reads the linking page) or `kbRosterVisible` (the relation view); no cross state goes into a cached UI body; a cached whole-KB body whose content depends on the caller's rights on other KBs carries them in its key via `crossFingerprint`.**
- **A surface exposed outside (a route, a tier, a method set) is admitted by an explicit list**, never by "everything except": a new member is then closed until someone opens it on purpose.
- **A KB can be unmounted under a running server, and `kb.Mounts` still holds it**: a cross-KB lookup made for a request goes through `mountsSeenBy`, one through `Deps.KBByName` asks `unmountedSeenBy` (`searchstate.go`). A call that writes into or searches the index of another KB holds it with `kb.KB.Use`, or the unmount closes it underneath. Its folder may be gone: a `kb` walk of the mounts that fails on one unreadable KB leaves a detached one out (`inbounds`, `RelationEnv.edge`).
- Registration is per-KB: a tool added outside `RegisterKBTools` is invisible in
  multi-KB mounts.
- **A test that gives a KB a remote makes it sync with that remote** (D903: a KB syncs
  exactly when it has one, and no setting turns it off). Use a bare repository in
  `t.TempDir()`, or an address that refuses at once such as `127.0.0.1:1`; never a real
  host, which a read or a write would then contact.
- **`kb_guide {}` stays the whole guide**, whatever `initialize` carries (D1100, D1316): it
  is the only route for a host that drops `initialize.instructions`. Tell the agent it
  already holds the text; never empty the fallback. It may carry more than `initialize` (the Map
  descriptions), never less.
- **A request is one unit of work**: a read handler that runs several passes (search's
  glossary variants and archived fallback) shares one `searchPass` — one reconcile, one
  ranking view, one archived set. A helper that validates the graph or asks
  `ConceptFacets` per pass or per candidate shows in `search_pass_test.go`, which counts
  `k.GraphValidations()` and `k.GraphFacetLookups()`.
- **Anything read out of git for a caller is filtered by `historyGuard`
  (`history_visibility.go`).** A revision list, a file at a past `rev`, a commit
  subject or reason: the policy gate checked only the page's current id, but
  history follows renames and a commit touches several files. A new tool or hint
  that returns commit data builds `newHistoryGuard(ctx, k)` and uses
  `revisions`, `pathVisible` and `redact`; a nil guard is a whole-KB caller.
- **An error that can hold a filesystem path goes through `relPathErr(err, k.Root)`** before
  it enters a tool result (`errpaths.go`): an `*fs.PathError` or `*os.LinkError` printed
  with `%v` shows the directory the server keeps its data in, which a client of a shared
  server has no use for. `twoKBMove.run` scrubs both roots from its error results.
- **A tool that touches secrets calls `AllowsSecrets`/`WithholdsSecrets`** (D1894) and is added to the secrets-restriction table test; a principal named by a trusted proxy (`Principal.Via`) is clamped by the proxy token, so the check needs no special case.
- A route's `Response` is a Go type whose JSON the handler really writes (a struct, not a `map`): `docs/openapi.json` (`make openapi`) and the contract test in `api_contract_test.go` follow it, and a stable route without one fails.
- A new read route goes in the route table (`apiroutes.go`) with a tier, never by a `case`. `/api/v1` serves the explicit mask `apiPublicTiers` (stable|preview), never "all but internal", so a tier added later is closed there by default.
- **An event stream (`apistream.go`) clears the connection's read deadline**: the server's `ReadTimeout` stays armed during a handler and would cancel the request context after a minute.
- `preset_list` is data of the **server** (the presets of the plugins pinned in its config, `Deps.Presets`), not of a KB: it holds no KB data, is identical for every principal and writes nothing; the writer applies a preset through `artifact_write` and `map_create` under its own scopes.
- `secrets_init` is the only tool that writes `.sops.yaml`, and only for an admin or a local stdio principal: the recipients decide who decrypts the KB (D1191), so never take them from a non-admin caller, and never write a credential into `credentials_dir` from a tool (the CLI installs the key).
- **A route that answers for several KBs (`/kb-map`) is computed per request and never goes through `serveUICached`**: the per-KB cache key cannot express the caller's rights on the other KBs. Its node set is `visibleKBs`, shared with `/kbs`; a link is counted only through `crossStateFor`.
- **`Server.toolWrites` (`toolShape`) is the one place a dispatch gate asks whether a tool writes**: a plugin tool (`Tool.Plugin`) is not in `client.ReadOnlyToolNames`, so by name it reads as a write (fail-closed) and a `writes=False` tool would be refused on a read-only token. Only `readonly.go` calls `ToolRequiresWrite` (`TestNoStrayToolRequiresWriteInDispatch`). A plugin tool's `kb.call` is the caller's own `callTool` on its KB (`pluginKB`) and refuses a plugin tool, which also keeps a call from waiting on the one-call slot it holds.
