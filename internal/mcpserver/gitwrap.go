package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// pushFlushTimeout bounds how long a sync-sensitive tool handler (D76/WP4:
// sync_check/sync_pull, git_conflict_resolve) waits for a pending
// async push to complete via k.FlushPush before proceeding anyway — a flush
// failure/timeout is logged and non-fatal, consistent with push errors
// elsewhere in this file.
const pushFlushTimeout = 5 * time.Second

// gitWrap wraps a write Tool so that a successful execution is followed by a git
// commit via k.CommitOp. The entire call (original handler + commit) runs under
// k.WithGitLock to serialise concurrent write operations on the same KB.
//
// Semantics:
//   - If the original handler returns a Go error or an application error
//     (res.IsError), no commit is attempted, and when the working tree was clean
//     before the handler ran, it is restored to HEAD (discardFailedWrite, D1549).
//   - If the commit itself fails, the call fails (#2190): never a success
//     without a commit. When the tree was clean before the handler it is
//     restored to HEAD, and the error carries git's own words (a lock file is
//     named, with the remedy).
//   - A KB that is a git repository always commits: there is no setting that
//     turns the commit off (D903). CommitOp is a no-op only outside a repository.
//
// Step 3 — agentic conflict handling:
//   - If SyncIn returns a *gitx.RebaseConflictError, each conflicting file is
//     registered in the KB conflict registry and marked as degraded; the write
//     is aborted with an informative errorResult.
//   - If SyncOut returns a *gitx.RebaseConflictError, conflicts are registered
//     and logged to stderr; the write result is not changed (already reported
//     as success).
func gitWrap(k *kb.KB, t Tool) Tool {
	orig := t
	t.InputSchema = withReasonProperty(t.Name, t.InputSchema)
	gated := gatedTool(t.Name)
	t.GitWrapped = true
	t.Handler = func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		// The unattended auto-repair has no writer of its own and keeps the
		// fallback identity (D950); every write by a client, a kb_repair call
		// included, is refused.
		if msg := identityRefusal(ctx, k); msg != "" && !isUnattended(ctx) {
			return errorResult(msg), nil
		}
		// Staged import content that expired goes before any write, one ReadDir.
		sweepImports(k)
		var res ToolResult
		var handlerErr error
		var syncInDur, handlerDur, commitDur, pushDur time.Duration
		var pushAsync bool
		start := time.Now()
		lock := k.WithGitLock
		if isUnattended(ctx) {
			// An unmount cancels the background repair and waits for it: the
			// repair must not sit behind a client's write meanwhile.
			lock = func(fn func() error) error { return k.WithGitLockContext(ctx, fn) }
		}
		if err := lock(func() error {
			// A preview (Tool.Previews) judges the clone as it is and restores
			// it: it neither syncs nor commits external changes.
			preview := orig.Previews != nil && orig.Previews(args)
			if !preview {
				// Step 2: fetch + pull --rebase before every write operation.
				// If the KB has no remote, SyncIn is a no-op.
				syncInStart := time.Now()
				refused, syncRefused := syncInForWrite(ctx, k)
				syncInDur = time.Since(syncInStart)
				if syncRefused {
					res = refused
					return nil
				}
			}
			// A KB with open conflicts refuses the write whatever the sync
			// freshness window says: inside it SyncIn is skipped and finds
			// nothing, and the commit's "git add -A" would sweep the degraded
			// markers of the conflicted pages into the caller's commit, losing
			// their original status. The registry is the truth, not SyncIn.
			if msg := openConflictsRefusal(ctx, k); msg != "" {
				res = errorResult(msg)
				return nil
			}
			// Unmerged paths in the clone (an autostash re-apply that could not
			// be undone, gitx.ErrUnmergedLeft) are no registered conflict, and
			// a sync that failed to fetch never looks: the commit's "git add -A"
			// would commit their markers.
			if msg := unmergedRefusal(ctx, k); msg != "" {
				res = errorResult(msg)
				return nil
			}
			// SyncIn may have changed maps, journals, or concept frontmatter.
			// Recheck only after that refreshed state is installed, immediately
			// before the handler can mutate content.
			if authErr := reauthorizeUnderLock(ctx, k, orig.Name, args); authErr != nil {
				res = errorResult(authErr.Error())
				return nil
			}
			if preview {
				// The one part of commitExternalChanges that is no commit.
				k.DiscardLeftovers()
			} else {
				commitExternalChanges(k, orig.Name)
			}
			// A failure on a tree that still holds the files of an earlier failed
			// write would go unrecorded and the commit would sweep them in (#2254).
			if k.LeftoversPending() {
				res = errorResult(leftoversRefusal(orig.Name))
				return nil
			}
			// Only a tree that is verifiably at HEAD here may be restored to it
			// if the handler fails: otherwise the diff would hold unsaved work
			// of someone else (an open conflict, a failed pre-commit).
			cleanBefore := k.TreeClean()
			// A settings.yaml edited in place (D746) takes effect for this
			// write, as one that arrived by pull does.
			k.RefreshSettings()
			gateOn := gated && writeGateActive(k) && gatePrecheck(k)
			if preview && !(cleanBefore && gateOn) {
				res = errorResult("dry_run: needs a git KB with a committed, clean working tree: " + previewRefusalReason(k, cleanBefore))
				return nil
			}
			// A panic in the handler, the index regeneration or the gate is
			// recovered upstream and releases the lock: without this the
			// previewed pages would stay in the tree for the next write's
			// external-changes commit. Disarmed wherever the tree is already
			// restored.
			previewArmed := preview
			defer func() {
				if previewArmed {
					if err := k.DiscardUncommitted(); err != nil {
						fmt.Fprintf(os.Stderr, "cartographer: restore after a panicking dry run of %s failed: %v\n", orig.Name, err)
					}
				}
			}()
			handlerStart := time.Now()
			res, handlerErr = orig.Handler(ctx, args)
			handlerDur = time.Since(handlerStart)
			if handlerErr != nil || res.IsError {
				previewArmed = false // the branch below restores a clean tree
			}
			if (handlerErr != nil || res.IsError) && cleanBefore {
				if discardFailedWrite(k, orig.Name, &res) && handlerErr != nil {
					handlerErr = fmt.Errorf("%w; "+discardedNote, handlerErr)
				}
			}
			if handlerErr == nil && !res.IsError {
				// Generated map indexes (D301) follow the write in the same
				// commit. A failure is logged, never fatal: lint reports a
				// stale block and the next write retries.
				if _, regenErr := k.RegenerateIndexes(); regenErr != nil {
					fmt.Fprintf(os.Stderr, "cartographer: generated index (%s): %v\n", orig.Name, regenErr)
				}
				// Write gate (D350, D907): after the regeneration above and
				// the handler's own repair-on-write (D349), before anything
				// is committed. A refusal has already rolled the tree back.
				if gateOn {
					if refusal := judgeWrite(k, orig.Name, args, newCallerView(ctx, k)); refusal != nil {
						previewArmed = false
						res = *refusal
						return nil
					}
				}
				if preview {
					// No message, commit, AfterCommit, push or author warning:
					// the tree goes back to HEAD and the result stays as is.
					previewArmed = false
					if err := k.DiscardUncommitted(); err != nil {
						fmt.Fprintf(os.Stderr, "cartographer: restore after a dry run of %s failed: %v\n", orig.Name, err)
						res = errorResult(fmt.Sprintf("dry_run: could not restore the working tree: %s; %s", callerGitText(ctx, k, err.Error()), leftNote(k)))
						// The audit pair says read_only for a dry run: mark the one
						// that left files behind so a write filter finds it.
						res.AuditResources = map[string]string{"dry_run_restore_failed": "true"}
					}
					return nil
				}
				msg := commitMessage(orig.Name, args)
				if res.CommitSubject != "" {
					msg = res.CommitSubject
				}
				// One trailer paragraph, in order: Reason, Agent, then
				// Cartographer-Token (git only parses the last contiguous
				// block). The subject comes from tool arguments: no copy of
				// the token trailer survives it.
				msg = stripTokenTrailers(msg)
				if block := commitTrailerBlock(ctx, args); block != "" {
					msg += "\n\n" + block
				}
				commitStart := time.Now()
				authorName, authorEmail := writerAuthor(ctx, k)
				sha, commitErr := k.CommitOpAs(msg, authorName, authorEmail)
				commitDur = time.Since(commitStart)
				if commitErr == nil {
					res.CommitSHA = sha
					if orig.AfterCommit != nil {
						orig.AfterCommit(res)
					}
				}
				if commitErr != nil {
					fmt.Fprintf(os.Stderr, "cartographer: git commit failed (%s): %v\n", orig.Name, commitErr)
					res = commitFailureResult(ctx, k, orig.Name, commitErr, cleanBefore)
					return nil
				}
				// Step 2 / D76-WP4: push after the commit. If SyncOutDebounce
				// is set, take the push off the critical path entirely by
				// scheduling it on the per-KB async worker instead of
				// calling SyncOut inline; the worker runs under the same
				// WithGitLock (see pushworker.go) and surfaces conflicts via
				// k.OnPushConflict (wired in RegisterKBTools). Push failure —
				// sync or async — is non-fatal; Step 3 surfaces rebase
				// conflicts as degraded concepts.
				pushDur, pushAsync = pushAfterCommit(ctx, k, orig.Name, &res)
				appendAuthorWarning(ctx, k, &res)
			}
			return nil
		}); err != nil { // fn returns nil: only the wait was cancelled
			return ToolResult{}, err
		}
		total := time.Since(start)
		log.Print(formatTiming(commitMessage(orig.Name, args), syncInDur, handlerDur, commitDur, pushDur, pushAsync, total))
		return res, handlerErr
	}
	return t
}

// previewRefusalReason words why a preview cannot run: the KB is no git
// repository, has no commit yet, or holds uncommitted changes (a real write
// would commit them first, a preview must not).
func previewRefusalReason(k *kb.KB, cleanBefore bool) string {
	switch {
	case !gitx.IsRepo(k.Root):
		return "not a git repository"
	case gitx.HeadUnborn(k.Root):
		return "no commit yet"
	case !cleanBefore:
		return "uncommitted changes in the working tree (a real write would commit them first)"
	}
	return "the write gate is not active for this KB"
}

// discardFailedWrite restores the tree to HEAD after a handler failed, so the
// half-done state (applied moves, rewritten concepts, a status edit) is not left
// for the next write to commit as "external changes", outside the write gate and
// under the server's name. The caller holds the git lock and has checked the tree
// was clean before the handler; ignored files are kept. A handler that succeeded
// and whose commit failed is not discarded: the work is valid and the next
// commit retries. A rollback failure is logged and the result is unchanged.
//
// Known window: "clean before" is proven at the start of the call, so an edit
// an outside process writes to the KB while the handler runs is discarded too.
// The lock does not stop an editor; the window is the handler's duration.
// It reports whether the tree was restored.
func discardFailedWrite(k *kb.KB, tool string, res *ToolResult) bool {
	if k.TreeClean() {
		return false // the handler failed before touching the disk
	}
	if err := k.DiscardUncommitted(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: rollback of a failed %s failed: %v\n", tool, err)
		return false
	}
	fmt.Fprintf(os.Stderr, "cartographer: %s failed after writing: the tree was restored to the last commit\n", tool)
	if !res.IsError || len(res.Content) == 0 {
		return true
	}
	// The handler worded its error for a tree that keeps the partial state.
	last := &res.Content[len(res.Content)-1]
	last.Text = strings.ReplaceAll(last.Text, "; "+recoveryHint, "")
	last.Text += "; " + discardedNote
	return true
}

// commitFailureResult is the answer of a write whose handler succeeded and whose
// commit failed (#2190): an error, never a success without a commit. Under a tree
// that was clean before the call the files this call wrote are restored (D1549's
// rollback); otherwise they stay uncommitted, as the error says, because the tree
// also holds work that is not this call's. The error holds git's own text, which
// names the lock file and says to remove it when no git runs in the clone.
func commitFailureResult(ctx context.Context, k *kb.KB, tool string, commitErr error, cleanBefore bool) ToolResult {
	fmt.Fprintf(os.Stderr, "cartographer: git commit failed (%s): %v\n", tool, commitErr)
	note := "the changes are left uncommitted in the working tree"
	if cleanBefore {
		if err := k.DiscardUncommitted(); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: rollback of %s after a failed commit failed: %v\n", tool, err)
			note = leftNote(k)
		} else {
			note = discardedNote
		}
	}
	if note != discardedNote {
		k.SetGitStatus("failed", fmt.Errorf("%s: %w", kb.CommitFailed, commitErr))
	}
	return errorResult(fmt.Sprintf("%s: not saved, the commit failed: %s; %s", tool, callerGitText(ctx, k, commitErr.Error()), note))
}

// leftNote words the answer of a failed restore from the tree as it is (#2265):
// git can refuse the reset (a foreign HEAD.lock) after the files are already
// gone, and then nothing is left. Files that are left are named KB-relative.
func leftNote(k *kb.KB) string {
	if k.TreeClean() {
		k.DiscardLeftovers() // a record of files that are no longer there
		return discardedNote
	}
	note := "the changes could not be restored and are left uncommitted in the working tree"
	if paths, err := gitx.DirtyPaths(k.Root); err == nil && len(paths) > 0 {
		note += " (" + strings.Join(paths, ", ") + ")"
	}
	return note
}

// replaceKBRoot replaces the KB's absolute root in text a caller will read
// (#2262): git's errors name the lock file by its full path, which is a server
// path. The server log keeps the full text. The root is matched as given,
// slash-normalised and symlink-resolved, longest first. A tool words its error
// through callerGitText, which decides who reads the folder.
func replaceKBRoot(k *kb.KB, text, with string) string {
	roots := []string{k.Root, filepath.ToSlash(k.Root)}
	if r, err := filepath.EvalSymlinks(k.Root); err == nil {
		roots = append(roots, r, filepath.ToSlash(r))
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i]) > len(roots[j]) })
	for _, r := range roots {
		if r != "" && r != "." && r != string(filepath.Separator) {
			text = strings.ReplaceAll(text, r, with)
		}
	}
	return text
}

// discardedNote ends the error of a write gitWrap rolled back.
const discardedNote = "the changes this call had already written were discarded, the KB is back at its last commit"

// syncInForWrite is gitWrap's step 2/3: fetch + pull --rebase before a write.
// It returns a refusal result (and true) when the write must not go on: a
// rebase conflict is registered and its concepts marked degraded, any other
// failure is worded by syncFailureMessage. No remote: a no-op.
func syncInForWrite(ctx requestContext, k *kb.KB) (ToolResult, bool) {
	_, syncErr := k.SyncIn()
	if syncErr == nil {
		return ToolResult{}, false
	}
	var rce *gitx.RebaseConflictError
	if errors.As(syncErr, &rce) {
		n, reserved, other := handleConflictError(k, rce)
		return errorResult(callerConflictMessage(ctx, k, n, reserved, other) + openConflictCount(k)), true
	}
	res := errorResult(syncFailureMessage(ctx, k, syncErr))
	res.gitWorded = true
	return res, true
}

// commitTrailerBlock builds the one trailer paragraph of a write's commit, in
// order: Reason, Agent, extra (the transfer's Moved-* lines), then
// Cartographer-Host (D950) and Cartographer-Token (D904). Git only parses the
// last contiguous block. The host and token trailers are last and any copy in
// extra is dropped, so the ones gitx reads are the server's. Empty when there
// is nothing to say.
func commitTrailerBlock(ctx context.Context, args json.RawMessage, extra ...string) string {
	var block []string
	if reason := commitReason(args); reason != "" {
		block = append(block, commitReasonKey+": "+reason)
	}
	if agent := commitAgent(ctx); agent != "" {
		block = append(block, commitAgentKey+": "+agent)
	}
	for _, line := range extra {
		if line = stripTokenTrailers(line); line != "" {
			block = append(block, line)
		}
	}
	if id := callerSurveyor(ctx); id != "" {
		block = append(block, commitSurveyorKey+": "+id)
	}
	if run := callerSurveyorRun(ctx); run != "" {
		block = append(block, commitSurveyorRunKey+": "+run)
	}
	if token := commitToken(ctx); token != "" {
		if host := kb.ServerHost(); host != "" {
			block = append(block, commitHostKey+": "+host)
		}
		block = append(block, commitTokenKey+": "+token)
	}
	return strings.Join(block, "\n")
}

// pushAfterCommit is gitWrap's step 2 / D76-WP4 after a commit: with
// SyncOutDebounce set the push is scheduled on the per-KB async worker (which
// runs under the same WithGitLock and surfaces conflicts via k.OnPushConflict);
// otherwise it is done inline. A push failure, sync or async, is non-fatal;
// Step 3 surfaces rebase conflicts as degraded concepts. It returns the inline
// push duration and whether the push was left to the worker. A KB without a
// remote has nothing to defer: SyncOut records no_remote without a network
// call, so the write never reports a push pending that cannot happen.
func pushAfterCommit(ctx context.Context, k *kb.KB, tool string, res *ToolResult) (dur time.Duration, async bool) {
	if _, hasRemote := k.HasRemote(); k.SyncOutDebounce > 0 && hasRemote {
		k.SchedulePush()
		k.MarkPushPending()
		appendSyncWarning(ctx, res, k, true)
		return 0, true
	}
	start := time.Now()
	syncErr := k.SyncOut()
	dur = time.Since(start)
	if syncErr != nil {
		var rce *gitx.RebaseConflictError
		if errors.As(syncErr, &rce) {
			n, _, _ := handleConflictError(k, rce)
			fmt.Fprintf(os.Stderr,
				"cartographer: git conflict during push (%s): registered %d concept(s) as degraded\n",
				tool, n)
		} else {
			fmt.Fprintf(os.Stderr, "cartographer: git push failed (%s): %v\n", tool, syncErr)
		}
	}
	// The caller holds the git lock; without a worker this is where the
	// clone's maintenance runs.
	k.Maintain()
	appendSyncWarning(ctx, res, k, false)
	return dur, false
}

// externalChangesSubject is the subject of the commit that records changes the
// working tree held before a write began (D357).
const externalChangesSubject = "external changes"

// commitExternalChanges commits, as their own commit, whatever the working tree
// already holds when a write starts (D357). The write's commit stages
// everything (git add -A), so without this a call that changed nothing, or one
// file, would commit an editor's unrelated work under its own name, and history
// would credit a tool (or the unattended doctor) with changes it did not make.
// The commit is authored by the server identity, never the caller's,
// and says why in the Reason trailer. It runs under the git lock before the
// handler, after the pull; a KB with open conflicts is left alone (the write
// is refused as before, and a conflict marker must not be committed). A
// failure is logged and never fails the write. A clean tree or a
// non-repository make it a no-op (CommitOpAs).
func commitExternalChanges(k *kb.KB, tool string) {
	// What an earlier write answered "not saved" could not take back (a foreign
	// index.lock, #2241) goes first: it is no external change.
	k.DiscardLeftovers()
	// A log entry an interrupted resolution committed and did not write.
	if err := k.AbortInterruptedResolution(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: %v\n", err)
		return
	}
	if k.LeftoversPending() {
		return // still held: no commit may sweep them in (#2254)
	}
	if conflicts, err := k.ListConflicts(); err == nil && len(conflicts) > 0 {
		return
	}
	msg := externalChangesSubject + "\n\n" + commitReasonKey + ": uncommitted changes found before " + tool
	if _, err := k.CommitOpAs(msg, "", ""); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: commit of external changes before %s failed: %v\n", tool, err)
	}
}

// commitReasonKey is the git trailer key that carries the reason of a write
// (D272). gitx.LogNameStatus reads it back with the same key.
const commitReasonKey = "Reason"

// commitAgentKey is the git trailer key that carries the calling agent client
// (D718). gitx.LogNameStatus and gitx.FileHistory read it back with the same key.
const commitAgentKey = "Agent"

// commitAgent returns the MCP clientInfo name of the caller, normalised for a
// commit trailer: empty when the client did not identify itself. The name is
// self-declared, so it is an attribution hint, not an identity. TRAP: it is
// client-controlled text going into a commit message; every whitespace run,
// newlines included, collapses to one space, otherwise a name containing
// "\nReason: x" would forge a trailer.
func commitAgent(ctx context.Context) string {
	name := strings.Join(strings.Fields(callerClient(ctx)), " ")
	return truncateUTF8(name, maxClientFieldLen)
}

// maxCommitReasonBytes bounds the stored reason; longer text is cut at a rune
// boundary and ends with an ellipsis.
const maxCommitReasonBytes = 500

const reasonSchemaDescription = "Why (commit trailer)"

// withReasonProperty returns schema with an optional string `reason` property
// added, unless the tool already declares one (supersede, conflict_resolve keep
// their own entry). An empty schema is treated as a bare object. A schema that
// is not a JSON object panics: every wrapped tool has a literal schema, so this
// is a programmer error caught at registration.
func withReasonProperty(toolName string, schema json.RawMessage) json.RawMessage {
	top := map[string]json.RawMessage{}
	if len(schema) == 0 {
		top["type"] = json.RawMessage(`"object"`)
	} else if err := json.Unmarshal(schema, &top); err != nil || top == nil {
		panic(fmt.Sprintf("mcpserver: tool %q has an unparsable input schema: %v", toolName, err))
	}
	props := map[string]json.RawMessage{}
	if raw, ok := top["properties"]; ok {
		if err := json.Unmarshal(raw, &props); err != nil || props == nil {
			panic(fmt.Sprintf("mcpserver: tool %q has unparsable schema properties: %v", toolName, err))
		}
	}
	if _, ok := props["reason"]; ok {
		return schema
	}
	entry, _ := json.Marshal(map[string]string{"type": "string", "description": reasonSchemaDescription})
	props["reason"] = entry
	top["properties"], _ = json.Marshal(props)
	out, err := json.Marshal(top)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: tool %q: re-encode input schema: %v", toolName, err))
	}
	return out
}

// commitReason extracts the optional `reason` argument of a write and
// normalises it for a commit trailer: trimmed, newlines and whitespace runs
// collapsed to one space, cut to maxCommitReasonBytes at a rune boundary with
// an ellipsis. It returns "" when there is no usable reason.
func commitReason(args json.RawMessage) string {
	var p struct {
		Reason any `json:"reason"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return ""
	}
	raw, _ := p.Reason.(string)
	return normalizeReason(raw)
}

// normalizeReason is the shared normalisation of a free-text reason: whitespace
// collapsed, cut to maxCommitReasonBytes at a rune boundary with an ellipsis
// (the Reason trailer, D272).
func normalizeReason(raw string) string {
	reason := strings.Join(strings.Fields(raw), " ")
	if len(reason) > maxCommitReasonBytes {
		cut := maxCommitReasonBytes
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = strings.TrimRight(reason[:cut], " ") + "…"
	}
	return reason
}

// syncFailureMessage words a refused write: when local commits are waiting to
// be pushed (D311 refuses a write on a base it cannot verify), say plainly that
// nothing was written and why.
func syncFailureMessage(ctx context.Context, k *kb.KB, syncErr error) string {
	text := syncErr.Error()
	var rewritten *kb.RewrittenHistoryError
	if errors.As(syncErr, &rewritten) && !addressesOperator(ctx) {
		text = rewritten.NeutralText()
	}
	reason := callerGitText(ctx, k, text)
	if n := k.GitStatusSnapshot().UnpushedCommits; n != nil && *n > 0 {
		return fmt.Sprintf("nothing was written: %d local commit(s) are not yet pushed and syncing with the remote failed: %s; fix the cause, then retry", *n, reason)
	}
	return "git sync (fetch/pull) failed: " + reason
}

// statusError is the git status error a connection may be shown: the full text
// for one that addresses the operator, the neutral rendering (no cartographer
// command, D1101) for any other when the error offers one. callerGitText then
// words it: the clone's folder is read only by a token on the whole KB, and a
// remote that is a directory of the server by nobody (#2930).
func statusError(ctx context.Context, k *kb.KB, s kb.GitStatus) string {
	text := s.LastError
	if s.LastErrorNeutral != "" && !addressesOperator(ctx) {
		text = s.LastErrorNeutral
	}
	if text == "" {
		return ""
	}
	return callerGitText(ctx, k, text)
}

// callerGitText words a git error for the caller of a tool, never with "<kb>"
// in place of the folder (#3050): whoever holds the whole KB reads the folder.
// The others read the KB's name: for a rebase left open, that the operator has
// the command in the log (written here: not every path that reports the rebase
// logs it), and for any other error the same cause, and command, without the
// folder.
func callerGitText(ctx context.Context, k *kb.KB, text string) string {
	name := kbName(k)
	text = strings.ReplaceAll(text, "kb reauthor <kb>", "kb reauthor "+name)
	text = hideRemote(k, text)
	if auth.PrincipalFromContext(ctx).Policy.AllowsWholeKB(name, false) {
		return text
	}
	if head, _, found := strings.Cut(text, kb.RewrittenGitSaid); found && strings.HasPrefix(text, kb.ErrHistoryRewritten.Error()) {
		log.Printf("kb %q: %s", name, text)
		text = head + "Git's error is in the server's log"
	}
	if isOpenRebaseText(text) {
		log.Printf("kb %q: %s", name, text)
		return fmt.Sprintf("a git rebase was left in the clone of KB %q, which cannot sync until it is cleared: the server's operator has the command in the server log", name)
	}
	text = strings.ReplaceAll(text, "git -C "+gitx.ShellQuote(k.Root)+" ", "git ")
	return replaceKBRoot(k, text, fmt.Sprintf("the clone of KB %q", name))
}

// isOpenRebaseText reports the text of kb.ErrRebaseStatePresent, or of a gitx
// failure that says it left a rebase open.
func isOpenRebaseText(text string) bool {
	return strings.Contains(text, "a git rebase is in progress in ") ||
		strings.Contains(text, "holds no rebase (only an autostash)") ||
		strings.Contains(text, "a rebase is also left in progress in ")
}

// hideRemote redacts the credentials of origin's fetch and push URLs in text
// and, for one that is a directory of the server, replaces its path with
// "<remote>".
func hideRemote(k *kb.KB, text string) string {
	var forms, raws []string
	for _, remoteURL := range []func(string, string) (string, error){gitx.RemoteURL, gitx.RemotePushURL} {
		raw, err := remoteURL(k.Root, "origin")
		if raw = strings.TrimSpace(raw); err != nil || raw == "" {
			continue
		}
		raws = append(raws, raw)
		forms = append(forms, localRemoteForms(raw)...)
	}
	// One pass for both URLs: redacting the first would split the other.
	text = gitx.RedactRemotesText(text, raws...)
	// Longest first: one directory's path can begin the other's.
	sort.Slice(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	for _, f := range forms {
		if len(f) > 2 { // never "." or "..": they are in any text
			text = strings.ReplaceAll(text, f, "<remote>")
		}
	}
	return text
}

// localRemoteForms is the ways git can print the remote raw when it is a
// directory of the server; none for an address.
func localRemoteForms(raw string) []string {
	dir, isFile := strings.CutPrefix(raw, "file://")
	if !isFile && !filepath.IsAbs(raw) && !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, ".") {
		return nil
	}
	// "file:///C:/x" is the directory "C:/x".
	if len(dir) > 2 && dir[0] == '/' && dir[2] == ':' {
		dir = dir[1:]
	}
	forms := []string{raw, dir, filepath.ToSlash(dir), filepath.FromSlash(dir)}
	if r, err := filepath.EvalSymlinks(dir); err == nil && filepath.IsAbs(r) {
		forms = append(forms, r, filepath.ToSlash(r))
	}
	return forms
}

// appendSyncWarning adds the push state to the answer of a write. queued says
// this write's push has not run yet, so a failure shown is an earlier one's.
func appendSyncWarning(ctx context.Context, res *ToolResult, k *kb.KB, queued bool) {
	s := k.GitStatusSnapshot()
	if s.State != "failed" && s.State != "pending" && s.State != "degraded" {
		return
	}
	info := map[string]any{"sync_state": s.State, "last_error": statusError(ctx, k, s)}
	// The commit hint only when the push failed for a non-conflict reason:
	// pending is the normal debounced push, and with a conflict open or unmerged
	// paths the push is not retried by itself (RetryPush).
	pushFailed := false
	if s.State == "failed" || s.State == "degraded" {
		cs, err := k.ListConflicts()
		files, ferr := gitx.UnmergedFiles(k.Root)
		pushFailed = err == nil && len(cs) == 0 && ferr == nil && len(files) == 0 && !s.Rewritten()
	}
	// Not for "degraded": its error is the fetch of this very write (D311).
	previous := queued && s.State == "failed" && !s.FailedCommit()
	if previous && s.LastAttemptAt != nil {
		info["last_attempt_at"] = s.LastAttemptAt.Format(time.RFC3339)
	}
	if res.CommitSHA != "" && pushFailed {
		info["committed"] = true
		info["commit_sha"] = res.CommitSHA
		if s.UnpushedCommits != nil {
			info["unpushed_commits"] = *s.UnpushedCommits
		}
		info["hint"] = "the change is committed and safe in the local clone; the push is retried by itself"
		if previous {
			info["hint"] = "the change is committed and safe in the local clone, and its push is queued: last_error is of the previous push. kb_status says how this one ended"
		}
	}
	b, _ := json.Marshal(info)
	res.Content = append(res.Content, ContentBlock{Type: "text", Text: string(b)})
}

// readSyncWrap keeps a Git-synchronised KB fresh for its readers without
// making them wait (#361, D258). When the SyncIn freshness window has expired,
// the read is served at once from the local clone and a SyncIn is started in
// the background; the change it pulls is visible from the next call on. Sync
// failures stay non-fatal, as they always were for reads: a conflict is
// registered and its concepts degraded, any other error is logged. Writes do
// not come through here: gitWrap still syncs them first, since a write must
// not commit on a stale base (D237).
func readSyncWrap(k *kb.KB, t Tool) Tool {
	orig := t
	t.Handler = func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		// The checks are lock-free and can race another SyncIn; SyncIn repeats
		// them under the lock, which turns the race into a no-op.
		if k.SyncInDue() && !k.ReadFetchBackingOff() {
			startReadRefresh(k, orig.Name)
		}
		return orig.Handler(ctx, args)
	}
	return t
}

// readRefresh is one KB's background read-side SyncIn. running coalesces
// them: reads arriving while one is in flight do not queue another fetch
// behind the git lock, they are served from the clone that fetch will update.
type readRefresh struct {
	running atomic.Bool
	wg      sync.WaitGroup
}

// readRefreshes maps *kb.KB to its *readRefresh. An unmount removes the entry
// (UnmountKB).
var readRefreshes sync.Map

func readRefreshFor(k *kb.KB) *readRefresh {
	v, _ := readRefreshes.LoadOrStore(k, &readRefresh{})
	return v.(*readRefresh)
}

// maxReadRefreshes bounds the background syncs of reads running at once in the
// process, whatever the number of KBs: processes are what the KBs share.
const maxReadRefreshes = 4

// readRefreshLimit holds their places. A place is taken before the KB's git
// lock, never under it: a write must not wait for another KB's sync.
var readRefreshLimit = make(repairLimiter, maxReadRefreshes)

// startReadRefresh holds k with Use while its sync runs, so an unmount waits
// for it before it closes the index the sync reconciles; a sealed KB starts
// nothing. One that has to wait for a place holds nothing of the KB meanwhile,
// and takes it again at its turn, unless the KB was unmounted or sealed.
func startReadRefresh(k *kb.KB, op string) {
	done, ok := k.Use()
	if !ok {
		return
	}
	r := readRefreshFor(k)
	if !r.running.CompareAndSwap(false, true) {
		done()
		return
	}
	r.wg.Add(1)
	limit := readRefreshLimit
	queued := false
	select {
	case limit <- struct{}{}:
	default:
		queued = true
		done()
	}
	go func() {
		defer r.wg.Done()
		defer r.running.Store(false)
		if queued {
			limit.acquire(context.Background())
		}
		defer limit.release()
		if queued {
			if v, ok := readRefreshes.Load(k); !ok || v != r {
				return
			}
			if done, ok = k.Use(); !ok {
				return
			}
		}
		defer done()
		start := time.Now()
		var fetchRan bool
		_ = k.WithGitLock(func() error { // inner func always returns nil
			// A fetch that failed while this one waited for the lock starts
			// the backoff: do not stack a second bounded fetch on it (#348).
			if k.ReadFetchBackingOff() {
				return nil
			}
			var syncErr error
			fetchRan, syncErr = k.SyncIn()
			if syncErr != nil {
				var rce *gitx.RebaseConflictError
				if errors.As(syncErr, &rce) {
					n, _, _ := handleConflictError(k, rce)
					fmt.Fprintf(os.Stderr,
						"cartographer: git conflict during read sync (%s): registered %d concept(s) as degraded\n",
						op, n)
				} else {
					fmt.Fprintf(os.Stderr, "cartographer: git sync failed during read (%s): %v\n", op, syncErr)
				}
			}
			return nil
		})
		if fetchRan {
			d := time.Since(start)
			log.Print(formatTiming(op+" (background sync)", d, 0, 0, 0, false, d))
		}
	}()
}

// formatTiming renders a single greppable timing line for a write operation.
// Durations are rounded to whole milliseconds; phases that were skipped are
// passed in as 0. When pushAsync is true (D76/WP4, SyncOutDebounce > 0), the
// push field reads "async" instead of a duration: the push was scheduled on
// the per-KB worker rather than awaited inline, so there is no meaningful
// elapsed time to report here.
func formatTiming(op string, syncIn, handler, commit, push time.Duration, pushAsync bool, total time.Duration) string {
	pushField := fmt.Sprintf("%dms", push.Milliseconds())
	if pushAsync {
		pushField = "async"
	}
	return fmt.Sprintf(
		"cartographer: timing op=%q sync_in=%dms handler=%dms commit=%dms push=%s total=%dms",
		op, syncIn.Milliseconds(), handler.Milliseconds(), commit.Milliseconds(), pushField, total.Milliseconds(),
	)
}

// handleConflictError registers each conflicting file in the KB conflict
// registry and marks conflicting concepts as degraded. Best-effort: errors are
// logged to stderr. It returns the number of concepts identified, the reserved
// files (log.md, index.md, _map.md, _archive.md) in the conflict, and the other
// files (skills, templates, assets, instructions.md, settings.yaml...).
//
// Reserved files are not concepts (D311). Alongside a concept they stay out of
// the registry: FinalizeConflicts resolves them automatically with the
// concepts. Alone, they reach here only when the server's own reconciliation
// (kb.pullRebase) failed, and are registered with kind "reserved" and their
// path as concept_id so git_conflict_resolve can settle them. Every other file
// is registered with kind "artifact" whatever else conflicted: nothing
// reconciles it automatically, and an unregistered conflict blocked every
// write with no tool-level way out (D1563).
func handleConflictError(k *kb.KB, rce *gitx.RebaseConflictError) (int, []string, []string) {
	// git stops at the first local commit that conflicts: every file a merge of
	// the two sides would leave conflicted is registered now, so each can be
	// resolved. Without that merge (git before 2.38) the finalize step
	// registers the rest.
	files := rce.Files
	if rce.LocalSHA != "" && rce.RemoteSHA != "" {
		merged, err := gitx.MergeConflicts(k.Root, rce.LocalSHA, rce.RemoteSHA)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: conflict registry: %v\n", err)
		}
		files = slices.Clone(files)
		for _, f := range merged {
			if !slices.Contains(files, f) && k.CanRegisterConflict(f, rce.LocalSHA, rce.RemoteSHA) {
				files = append(files, f)
			}
		}
	}
	n, reserved, other := registerConflicts(k, rce, files)
	if err := k.RefreshConflicts(rce); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: refresh conflicts: %v\n", err)
	}
	return n, reserved, other
}

// registerConflicts is handleConflictError's registration of files, with the
// sides rce names.
func registerConflicts(k *kb.KB, rce *gitx.RebaseConflictError, files []string) (int, []string, []string) {
	now := time.Now().UTC().Format(time.RFC3339)
	n := 0
	var reserved, concepts, other []string
	conceptIDs := map[string]string{}
	for _, file := range files {
		if conceptID, ok := kb.GitPathToConceptID(file); ok || expandedID(file) != "" {
			if !ok {
				conceptID = expandedID(file)
			}
			concepts = append(concepts, file)
			conceptIDs[file] = conceptID
		} else if kb.IsReservedPath(file) {
			reserved = append(reserved, file)
		} else {
			other = append(other, file)
		}
	}
	register := append([]string{}, concepts...)
	if len(concepts) == 0 {
		register = append(register, reserved...)
	}
	register = append(register, other...)
	otherSet := map[string]bool{}
	for _, f := range other {
		otherSet[f] = true
	}
	for _, file := range register {
		conceptID, kind := conceptIDs[file], ""
		if conceptID == "" {
			conceptID, kind = file, kb.ConflictKindReserved
			if otherSet[file] {
				kind = kb.ConflictKindArtifact
			}
		}
		c := kb.Conflict{
			ConceptID:  conceptID,
			Path:       file,
			LocalSHA:   rce.LocalSHA,
			RemoteSHA:  rce.RemoteSHA,
			Branch:     rce.Branch,
			Files:      files,
			DetectedAt: now,
			Kind:       kind,
		}
		if err := k.RegisterConflict(c); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: register conflict %q: %v\n", conceptID, err)
		}
		if kind != "" {
			continue
		}
		if err := k.MarkDegraded(conceptID); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: mark degraded %q: %v\n", conceptID, err)
		}
		n++
	}
	return n, reserved, other
}

// expandedID is the concept an expanded concept's index.md holds, or "".
func expandedID(file string) string {
	id, _ := kb.GitPathToExpandedConceptID(file)
	return id
}

// unmergedRefusal is the answer of a write to a clone that holds unmerged
// paths, "" when it holds none (or the index cannot be read: the same failure
// then surfaces in the commit). Paths the caller cannot see are counted, not
// named. It hands out no git command: the operator resolves them in the clone.
func unmergedRefusal(ctx requestContext, k *kb.KB) string {
	files, err := gitx.UnmergedFiles(k.Root)
	if err != nil || len(files) == 0 {
		return ""
	}
	hidden := 0
	var shown []string
	guard := newHistoryGuard(ctx, k)
	for _, f := range files {
		if guard == nil || guard.pathVisible("HEAD", f, "M") {
			shown = append(shown, f)
		} else {
			hidden++
		}
	}
	msg := "nothing was written: the clone has unmerged paths with conflict markers left by an interrupted sync"
	if len(shown) > 0 {
		msg += " (" + strings.Join(shown, ", ") + ")"
	}
	if hidden > 0 {
		msg += fmt.Sprintf(" and %d file(s) outside what this caller can see", hidden)
	}
	return msg + "; the operator resolves them in the clone (an uncommitted edit may be kept in a git stash entry), then retry"
}

// openConflictsRefusal is the answer of a write to a KB whose conflict registry
// is not empty, "" when it is. Only git_conflict_resolve, which does not go
// through gitWrap, may write then. An unreadable registry refuses nothing here:
// the same failure surfaces where the registry is read for the write itself.
func openConflictsRefusal(ctx requestContext, k *kb.KB) string {
	cs, err := k.ListConflicts()
	if err != nil || len(cs) == 0 {
		return ""
	}
	n := 0
	var reserved, other []string
	for _, c := range cs {
		switch c.Kind {
		case kb.ConflictKindReserved:
			reserved = append(reserved, c.Path)
		case kb.ConflictKindArtifact:
			other = append(other, c.Path)
		default:
			n++
		}
	}
	return callerConflictMessage(ctx, k, n, reserved, other) + openConflictCount(k)
}

// openConflictCount ends a refused write's message with the registry's size.
func openConflictCount(k *kb.KB) string {
	cs, err := k.ListConflicts()
	if err != nil || len(cs) == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d open conflict(s) in this KB)", len(cs))
}

// conflictMessage is the error a write returns when its SyncIn hit a rebase
// conflict on n concepts, the given reserved files and the given other files.
// It never suggests a git command: every way out is a tool (D311), and it
// promises a tool only for what was registered (D1563).
func conflictMessage(n int, reserved, other []string) string {
	pathHint := "resolve with git_conflict_resolve (concept_id: the file path, strategy: ours|theirs)"
	for _, f := range other {
		if f == kb.SettingsFile {
			// The one safe answer when the local side is the server's own realign.
			pathHint += "; for " + kb.SettingsFile + ", theirs keeps the remote file and the server realigns it at the next write"
			break
		}
	}
	switch {
	case n == 0 && len(reserved) == 0 && len(other) == 0:
		return "git conflict detected but the conflicting files could not be identified, so nothing was registered; " +
			"retry the write, and report it to the operator if it persists"
	case n == 0 && len(reserved) > 0:
		msg := fmt.Sprintf("git conflict on reserved file(s) only (%s); auto-resolution failed — "+
			"resolve with git_conflict_resolve (concept_id: the file path, strategy: union|ours|theirs; union only for log.md and index.md)", strings.Join(reserved, ", "))
		if len(other) > 0 {
			msg += fmt.Sprintf("; non-concept file(s) also in conflict (%s) — %s", strings.Join(other, ", "), pathHint)
		}
		return msg
	case n == 0:
		return fmt.Sprintf("git conflict on non-concept file(s) (%s) registered; %s", strings.Join(other, ", "), pathHint)
	}
	msg := fmt.Sprintf("git conflict detected and registered on %d concept(s); ", n)
	if len(reserved) > 0 {
		msg += fmt.Sprintf("%d reserved file(s) also in conflict (%s) — these are auto-resolved when the concept conflicts are resolved; ", len(reserved), strings.Join(reserved, ", "))
	}
	if len(other) > 0 {
		msg += fmt.Sprintf("non-concept file(s) also registered (%s) — %s; ", strings.Join(other, ", "), pathHint)
	}
	return msg + "use the conflicts_list tool and kb_guide (procedure conflict-resolve) to resolve the concept conflicts"
}

// byteBudget renders a byte limit the way an operator reads it, so a tool
// description and the constant it documents can never disagree: the figures in
// every description are interpolated from the constants the handlers check
// (D161).
func byteBudget(n int) string {
	switch {
	case n%(1024*1024) == 0:
		return fmt.Sprintf("%d MiB", n/(1024*1024))
	case n%1024 == 0:
		return fmt.Sprintf("%d KiB", n/1024)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// commitSubjectFields names, per tool, the argument fields that identify the
// resource a write touched, in the order they appear in the commit subject
// (joined with "/"). It exists because the fallback list below is keyed on the
// concept tools' vocabulary: the artifact tools identify their target with
// "path" and the asset tools with "concept_id" plus "path", so without an entry
// here every one of those writes committed as the bare tool name and the git
// history could not distinguish them.
//
// Deliberately not shared with audit.go's auditResourceFields: that list is a
// leakage allow-list answering "which arguments may be recorded at all", and
// its artifact entries name fields those tools do not accept.
var commitSubjectFields = map[string][]string{
	"artifact_write":   {"path"},
	"artifact_delete":  {"path"},
	"dashboard_patch":  {"name"},
	"dashboard_delete": {"name"},
	"asset_write":      {"concept_id", "path"},
	"asset_delete":     {"concept_id", "path"},
}

// commitSubjectFallback is the priority order used for any tool with no
// commitSubjectFields entry: the first non-empty string field wins.
var commitSubjectFallback = []string{"id", "name", "map", "source_id", "contradiction_id"}

// commitMessage builds a human-readable commit message from the tool name and
// the arguments that identify what the write touched: the per-tool fields in
// commitSubjectFields when the tool has an entry, otherwise the first
// recognisable identifier in commitSubjectFallback.
// Falls back to the tool name alone when no identifying argument is present.
func commitMessage(toolName string, args json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return toolName
	}
	stringArg := func(key string) string {
		s, _ := m[key].(string)
		return s
	}
	if fields, ok := commitSubjectFields[toolName]; ok {
		var parts []string
		for _, key := range fields {
			if s := stringArg(key); s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return fmt.Sprintf("%s: %s", toolName, strings.Join(parts, "/"))
		}
		return toolName
	}
	for _, key := range commitSubjectFallback {
		if s := stringArg(key); s != "" {
			return fmt.Sprintf("%s: %s", toolName, s)
		}
	}
	return toolName
}

// callerConflictMessage is conflictMessage for a caller who may not see every
// conflicting file: the paths outside its perimeter are counted, never named.
func callerConflictMessage(ctx requestContext, k *kb.KB, n int, reserved, other []string) string {
	guard := newHistoryGuard(ctx, k)
	if guard == nil {
		return conflictMessage(n, reserved, other)
	}
	hidden := 0
	keep := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			if guard.pathVisible("HEAD", p, "M") {
				out = append(out, p)
			} else {
				hidden++
			}
		}
		return out
	}
	reserved, other = keep(reserved), keep(other)
	if hidden == 0 {
		return conflictMessage(n, reserved, other)
	}
	note := fmt.Sprintf("; %d conflicting file(s) are outside what this caller can see and are left to the operator", hidden)
	if len(reserved) == 0 && len(other) == 0 {
		return "git conflict detected; the conflicting files are outside what this caller can see (" + fmt.Sprint(hidden) + " file(s)), the operator resolves them"
	}
	return conflictMessage(n, reserved, other) + note
}

// leftoversRefusal is the answer of a write refused while files of an earlier
// failed write are still held by a foreign index.lock (#2254).
func leftoversRefusal(tool string) string {
	return tool + ": not saved, " + kb.ErrLeftoversPending.Error() + "; remove the lock file when no git runs in the clone, then retry"
}
