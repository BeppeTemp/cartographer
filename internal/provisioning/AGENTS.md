# AGENTS.md — provisioning and the client side

The manifest builder and its readers (`kblinks.go`, `kbtracked.go`), the destination matrix, the capability table, the projection resolver and the MCP descriptor schema live in `contract/`, which writes nothing and which the server links; this package imports it and writes. `internal/boundaries` pins that the server side never imports this package.

This package writes into **other people's home directories**. That is the whole
reason it has its own rules: a defect here does not fail a test, it silently
modifies files a user did not ask about.

## What you must not get wrong

- **A reach KB is never named in a tracked file's block.** The reach line (`ApplyOptions.ReachKBs`) lists KBs the person did not bind; `reachKBs()` in `cmd/cartographer/workspace.go` is the one decision for sync and status and is empty when `withholdLocalPaths` is true, and `reachKBsOf` is the belt here.
- **Never write to a path without `Lstat`ing every component first.**
  `os.WriteFile` on a symlinked path opens the *target* with `O_WRONLY|O_TRUNC`:
  it does not replace the link, so a symlinked client directory diverts the write
  into an unrelated git checkout, stamped with a provenance footer naming
  Cartographer as its source (D148). The guard is `internal/safewrite`
  (`safepath.go` here keeps `ensureSafeDir` and `writeFileNoFollow` as wrappers):
  a client-side write, mkdir or remove goes through it with the client base dir,
  as do the ones in `internal/configurator` and `internal/blocktext`.
  Following a link the user listed (`providers.<provider>.allow_symlinks`) happens only
  inside safewrite: a raw `os.Remove`/`os.Rename` after `CheckPath` would replace or
  delete a followed link (use `safewrite.Remove`, and on `ErrLinkedLeaf` rewrite the file
  through the link; an empty-directory cleanup uses `safewrite.RemoveEmptyDir`, which never
  removes a link), and `TrustCodexProject` uses the strict `CheckPathStrict`. The leaf is opened `O_NOFOLLOW` and checked on the open file, not looked up twice.
- **A hand-curated user file is never rewritten, only its managed block is.**
  `internal/blocktext` does marker-delimited substring replacement and nothing
  format-aware, on purpose: comments, ordering and every other byte survive
  (D58). If you find yourself parsing the user's TOML or JSON to edit it, stop.
- **A file the user shares with us is written atomically and only when it changed** (`safewrite.WriteFileAtomicNoFollow`: temp file, fsync, rename, mode kept, no write for identical bytes): the instructions block, `blocktext`, the lockfile and the client JSON configs. The instructions block, `blocktext`, the Codex `config.toml` helpers and the hook and MCP registrations write through `WriteFileAtomicNoFollowIfUnchanged`, which refuses to rename over bytes it did not merge from (#2639), and redo the edit once (`configurator.GuardedEdit`): a new writer of a shared file does the same, reading inside the retried function. `os.WriteFile` truncates first, and a sync runs inside a session-start hook with a timeout (#1502). A generated file a sync rewrites on every run (the OpenCode plugin, the Copilot and Pi hook files) is written atomically too, so an unchanged one keeps its mtime (#2587); a file we own whole and write once keeps `writeFileNoFollow`.
- **One sanctioned exception: `TrustCodexProject` (D1074).** It appends a
  `[projects."<dir>"]` / `trust_level = "trusted"` table to the user's Codex
  `config.toml`, outside any managed block, only for `workspace bind codex --trust`
  (an explicit flag), only when the file says nothing about the project and does
  not declare `projects` in another form, and never through a link. It is textual
  (the old bytes stay an exact prefix). Anything beyond that, another key, caller
  or provider, is a bug.
- **Merging into a client's MCP config is non-destructive**: entries belonging to
  other servers are preserved (D23). A full rewrite of the file is a bug even when
  the result looks right on your machine.
- **A provider's capabilities are declared, not inferred.**
  `internal/configurator/registry.go` holds one descriptor per provider, and in
  `DestinationMatrix` (`contract/provisioning.go`) the unsupported cells are explicit with a
  stated reason, so `Unsupported` means "no approval unblocks this" (D50). Do not
  make a destination up for a provider that does not document one.
- **A capability is declared in `contract/capabilities.go` and in the ledger together.** `absent` follows from the destination matrix and `HookEventReach`; `verified` needs a probe recorded in `docs/harnesses.md`. A PR that flips a destination or a hook reach changes the `capabilities` block of that provider there too, or `TestCapabilityTableMatchesLedger` fails.
- **This matrix is the repository's answer about a client, including in prose.**
  `DestinationMatrix` and `contract/workspacescope.go` (D193) are what `docs/sync.md` and
  `docs/interoperability.md` restate for a human, and a restatement drifts (D207):
  if you re-audit a client, change the matrix and those pages in the same PR.
- **A marker block that is not exactly one begin line then one end line is refused, never edited** (`blocktext.ReplaceBlock`, `Corrupted`): no append, no cut, a per-artifact refusal (`IsRefusal`) pointing to `doctor`. The one exception is a lone MCP marker line in Codex's `config.toml`, removed by `configurator.RepairCodexLoneMarker` alone (D2474). The instructions block and the `blocktext` writers follow it; the provenance stamp, `internal/kb/genindex.go` and the `info/exclude` writer do not yet. A new marker-block writer uses `blocktext`, not its own `strings.Index` (#1502).
- **A KB's tree is read through no symlink** (`contract/kblinks.go`): the manifest builder and `ReadArtifactFiles` refuse a link as the file, above it or as the kind's directory, and leave the artifact out with an issue; git stores links and the tree comes from a remote. A new reader of a KB's files does the same with `contract.FirstKBLink` or `d.Type()`. The client-side hash of what was materialized does not.
- **A Cline dispatcher is a file in the user's Documents folder, owned by a marker and never by a lock entry** (`clinehooks.go`, D1663). It is written, rewritten (mode kept: the exec bit is the user's per-hook toggle) or removed only while it carries `clineDispatcherMarker`; a file at that path without it is skipped and reported, never read past its head or merged. `clineDocumentsDir` (a call to `safewrite.DocumentsDir`, the one resolver the `{documents}` anchor of a plugin provider shares) is the only place that may leave the client base dir, and nothing else may be written there; no directory in it is ever removed (`Cline/Hooks` is the extension's), and a link refused by safewrite is a per-event warning, never an error. Every safewrite call for it takes the Documents folder as root (a linked Documents is exempt, a link below it is refused), never the base dir.
- **A path read from a KB is joined to a workspace only through `resolvePromptFile`** (`promptfile.go`). A `providers.<client>.prompt_file` is checked lexically in `contract` and by links here (a link out of the workspace holds the agent; `Lstat`/`EvalSymlinks`, read-only); never `filepath.Join(BaseDir, fromKB)` elsewhere.
- **A projected artifact enters only inside a chain entry of a pulled KB, and precedence never drops a bundle artifact** (`decodeInheritance`, `ResolveInheritance`). `sync_pull` carries the artifacts of an ancestor the caller cannot read in the `inheritance` field, never in `artifacts` (`pullTarget` refuses another source there); the entry must be projected, its source `kb:<entry>`, its kind skill or instructions. `ResolveInheritance` reads only the chains the server reported and drops `kb:` claimants alone: a bundle or plugin artifact is `DropPluginCollisions`'s.
- **Apply writes only over what the lock records** (`ownership.go`): a skill, agent or hook destination, or a client MCP entry, that exists and the lock (or `CoOwnedPaths`) does not name is the user's and the artifact is refused (`ErrForeignDestination`), never adopted, so prune can never delete it; Cartographer's own entry names and the token variable are refused in a descriptor (`checkMCPDescriptorNames`). A new writer into a shared place does the same check before it writes.
- **Prune is as dangerous as write.** It removes what the lockfile says we own;
  anything outside it is someone else's. The read keeps a skill, agent or hook entry only where Cartographer installs it (`lockedArtifact`: a new or moved destination keeps the old one accepted), and `Apply` copies a changed artifact before removing it (`keepBeforeRemoval`; `keepDropped` for the files an update drops; a `hook.json` it holds stays on disk, so `Apply` calls no registrar for that hook, `verifyArtifact` never calls it `unregistered`, which a prune reads as safe, and `KeepEditedCopies` copies every folder the rows name). Deleting an empty directory has
  boundaries for the same reason (D63). A directory goes only when the created-files ledger lists it (every component `mkdirAllNoFollow` and the configurator's MCP writer made, a root or a level below one: a user's own empty `.kiro/settings` stays, D2417; the one exception is an artifact's own empty `skills/<slug>` or `agents/<slug>`, or an empty level below it, under a provisioning root, `isArtifactSubtree`, which an older version made unrecorded), it is a real directory and empty (`pruneEmptyDirs`, which stops at the first existing level the ledger does not list); a new writer that makes a directory records it through `mkdirAllNoFollow`, or calls `safewrite` directly and records nothing on purpose (Cline's Documents, `.git/info`); the ledger is untrusted input, a directory it does not list is never removed, and the `Lstat` after `RemoveEmptyDir` is what proves a root is gone. A removed root is announced, never silent: `pruneEmptyDirs` returns it and every caller hands it up (`PrunedRoots`, `RemovedRoots`) to a `printPrunedRoots` line; a dry run predicts the roots by name with the read-only `RootPredictor` (same predicates as the climb, nothing copied or written, a root it cannot read reported as unknown), and the configurator never removes a root itself (`PruneConfigFileParents` does, announced).
  The lockfile is read as untrusted: paths are checked in `ReadLockFile` (an empty,
  absolute or non-local `managed[].path` is dropped and reported in `LockFile.Dropped`,
  #1824), so a new reader of managed paths gets the entries from it, never from raw JSON.
- **The usage scan (`usage.go`, D326) reads transcripts, so it reads tool calls only.**
  A user message, assistant text or reasoning item is never decoded into anything it
  keeps, and a skill's name in prose is not a use: only a tool call carrying a path the
  lockfile materialised, or an explicit activation event. `TestScanUsage_*IgnoresUserMessages`
  pin it. It is read-only on client directories, and a transcript shape it does not know
  is skipped, never fatal.
- **A synthetic hook is written by `ensureSyntheticHook` and nowhere else.**
  `cartographer-bootstrap` (D60) and `cartographer-write-findings` (D353) share
  the no-follow writers, registration and lock bookkeeping; a new one is a
  `syntheticHook` value plus its name in `reservedHookNames`, which keeps a KB
  hook of that name out and the entry out of `ComputeDiff`'s orphans. Its script
  never fails a session: a hook's non-zero exit is feedback or a block.
- **Client-owned text of the instructions block needs a rewrite trigger of its own.**
  The shared operational section (D1182) is in no artifact `ContentHash`, so editing it fires
  no `Added`/`Updated`; it is folded into the hash recorded as `PathsSectionHash`
  (`pathsSectionHash`). New client-written text in the block does the same, with a
  convergence test (`TestShared_Convergence`). Text that depends on what only a sync
  holds (the client environment section: approvals, resolver notes) cannot join that
  hash, because `status` recomputes it without them and would report drift forever: its
  trigger is the whole body compared with the block on disk (`blockBodyIs`, which also
  covers the `@AGENTS.md` import; `TestEnvironmentSection_ConvergesWhenSkippedChanges`).
- **An artifact rewritten client-side is rewritten after `VerifiedManifest` and rehashed**: a signature covers
  `ContentHash` and `Apply` trusts the `Signed` flag without re-verifying (`WithoutSkillsLine`, D1408). It recomputes `ApprovalHash` next to `ContentHash` (`contract.ApprovalHashFiles`): a rewritten artifact never keeps the server's value, and a new decode of the manifest recomputes it too, never trusting the server's.
- **A qualified KB name (`<server>/<kb>`) is an opaque KB name**: never a path component, and stamped on an artifact only after `VerifiedManifest` under the bare name, then rehashed (`verifiedManifest` in `cmd/cartographer/syncservers.go`).
- **Names and file paths from a server are validated before they are compared or joined**: `validArtifactName` (also behind `ownableName`) and `ValidArtifactFilePath`/`CheckArtifactFilePaths` (a refusal, `IsRefusal`: one artifact skipped). Anything keyed on a spelling (the `SKILL.md` approval and stamp checks) relies on the path being canonical; a new place that takes a name or path off the wire uses them.
- **A new `Artifact` of derived content must resolve approval and provenance to its origin** (`Artifact.Origin`, used by `ApprovalName`, `ArtifactRequiresApproval`, `artifactAuthorized` and `provenanceBlock`): the derived bytes carry none of the keys that gate the origin, so a derived skill judged on itself installs a gated agent ungated (`TestDegradedSkillInheritsAgentApproval`).
- **A `plugin:` source is gated by the active plugin set and never signed; a new `"kb:"` or `"bundle"` comparison in a non-test file fails `source_audit_test.go` (a pinned count per file) until it is classified and the count moved** (D1729). Plugin artifacts are read from memory, never from `KBRoots`. The store is a cache and the approved digest decides what installs, and a plugin that cannot be read retires nothing (its lock entries are held, `portabilityOptions.HeldPlugins`).
- **Read a destination cell through `contract.CellFor`, never the matrix map** (`contract/workspacescope.go`): it is the one read of a cell, so a destination that is not a static matrix entry is reachable through one place; a new loop over the matrices uses it too.
- **A plugin provider's hook directory is a Cline dispatcher root only while its plugin is active, and the roots come from the cell registry, never from the disk** (`pluginHookRoots`, `plugincells.go`): a directory found under `Documents/Cline` or a leftover of a retracted plugin must not run. No cell of a plugin provider may lie in the dispatcher folder, and the MCP file of one is expanded and written only by `configurator.Apply` (`Descriptor.MCPFiles` for a reader), never joined from `MCPConfigPath`, which is empty for a pattern.
- **The copy of a person's edited files** (`backup.go`) is written only through `safewrite`, outside the destination tree, owner-only, and replaced whole; never `os.RemoveAll` on it (a planted link is refused, not followed).
- The lockfile is the client-side record of applied state. Changing its shape is a
  migration, and an empty new field must keep meaning what the files written
  before it meant (see `base_dir`, empty for a global projection, D193).
- **A derived workspace binding (D1019) is applied with no command run in the
  repository, so it never edits a tracked file.** The instructions block goes
  through `ApplyOptions.InstructionsRel` (Claude Code's `CLAUDE.local.md`) or is
  dropped, Claude Code hooks register through `ApplyOptions.HookSettingsRel`
  (`settings.local.json`, D1198); anything new a projection writes into a shared
  file needs the same answer for a derived binding.
- **An instructions block that goes into a file git tracks carries none of this machine's paths** (#1897). `ApplyOptions.WithholdLocalPaths` (set by the client from `InstructionsDestTracked`, for `Apply` and the status diff alike) empties the "Local paths" table and leaves the KB's own placeholders unexpanded: the instructions text goes through `expandInstructionsText`, never `expandPlaceholders`, and a new client-written text in the block that names a path of this machine needs the same answer. A new environment line that names a KB or its artifacts skips `ApplyOptions.WithholdKBs` (`kbWithheld`): the lineage KBs of a tracked block are not named there. A git command here names its repository with `-C` and runs with `gitx.Env()` (a sync from a git hook inherits `GIT_DIR`).
- **A KB that is not hand-bound (derived, lineage) never adds to a block written into a file git tracks.** A derived binding redirects the block (`InstructionsRel`); a lineage KB is left out of the block's inputs while `syncProjection.LineageHints` names it and the destination is tracked (`lineageInstructionsWithheld`, the same test as `withholdLocalPaths`, so status agrees). A new per-KB input of the block needs the same answer.

- **One physical instructions file is written once per sync, with merged content** (#2449): providers whose destinations resolve to the same file through a link the allow set lists (`InstructionsRealPath`) get `ApplyOptions.InstructionsMerged`, built by `MergeInstructionsParts` from a dry Apply of each. A new part of the block goes into `InstructionsParts` and its merge, or the sharers overwrite each other on every sync.

- **A held KB's region of the instructions block is carried from the block on disk and never rebuilt** (`ApplyOptions.HeldKBs`, `heldKBSections`): the block is rebuilt from the manifest, and a KB the server could not mount is not in it, so its lock entry would stay while its region left. The bytes are the user's block as it stands (never expanded), counted as a section, and a name with none on disk carries nothing and loses its entry (`AppliedResult.HeldKBsWithoutSection`); `status` passes the same `HeldKBs` or the block reads as drift (`TestHeldKBSectionIsCarried`).

- **A secret or keychain reference never reaches `EmitServer`, and the launcher entry is not in the content hash.** A descriptor with `${secret:` or `${keychain:` (that is `MCPServerSpec.NeedsLauncher`; `HasSecretRef` is secret-only, and the keychain form binds through the hash), or with http headers for a client whose `SupportsMCPHeaders` is false, is replaced by `launcherSpec` (`mcp exec <kb>/<slug>`, an absolute path from `ApplyOptions.MCPLauncher`) before the emitter; without a launcher it is skipped, never emitted, and `validateServerSpec` refuses a reference as the last net. The entry form changes with the launcher path or the provider's header support, not with the hash: it is written at the next heal or descriptor change.

- **A path or name a plugin chose is compared with a denied or protected one only through `configurator.SameSegment` or `FoldSegment`**, never `strings.ToLower` or `EqualFold`: a file system may read one character as several letters.

## Scope note

The repository's own `.claude/skills` and `.claude/agents` are real directories (D2323). Because of D148 this package will refuse to materialize
into them, which is the correct outcome: those are repo-scoped skills, versioned
here, and not something a KB sync should own.
- **The order of the KB regions is decided once, in `OrderSections`** (called by `applyInstructionsGroup` and `MergeInstructionsParts`): a KB's region follows its ancestors', whatever `KBOrder` or the sharer's own order says. A new place that builds or merges a block calls it, never a sort of its own; a directive line a lineage settled is removed after `VerifiedManifest` (`WithoutDirectiveLines`), never before it.
