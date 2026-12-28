package mcpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// importLogIDs bounds the ids the log entry and the commit message list.
const importLogIDs = 100

// importStaleListMax bounds the ids an import_stale refusal names.
const importStaleListMax = 20

// importCommitter is the commit action of import_session: the handler gitWrap
// runs under the KB lock and its AfterCommit. gitWrap runs both of one call
// under that lock, so the session the handler leaves for AfterCommit is never
// shared between two calls.
type importCommitter struct {
	k       *kb.KB
	facts   *factFinder
	session string // set by a handler that is about to be committed, cleared at the next call
}

// importCommitDryRun is Tool.Previews of import_session: a commit with dry_run.
func importCommitDryRun(args json.RawMessage) bool {
	var p struct {
		Action string `json:"action"`
		DryRun bool   `json:"dry_run"`
	}
	return json.Unmarshal(args, &p) == nil && p.Action == "commit" && p.DryRun
}

// importCommitTool is the tool gitWrap wraps for the commit action: sync-in,
// the handler below, index regeneration, the write gate once over the whole
// set, one commit and one push. AfterCommit removes the session.
func importCommitTool(k *kb.KB, facts *factFinder) Tool {
	c := &importCommitter{k: k, facts: facts}
	return Tool{
		Name:        "import_session",
		Previews:    importCommitDryRun,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler:     c.handler,
		AfterCommit: c.after,
	}
}

// after removes the committed session: a local directory removal only (it runs
// under the KB lock, so no KB call and no hook). A failure leaves the session
// to expire, as a second commit of it would be stale.
func (c *importCommitter) after(ToolResult) {
	id := c.session
	c.session = ""
	if id == "" {
		return
	}
	if err := importStoreFor(c.k).finish(id); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: import_session: removing the committed session failed: %v\n", err)
	}
}

// importLiveOp is one staged operation that still counts, with where its add put it.
type importLiveOp struct {
	id    string
	raw   json.RawMessage
	chunk int // number of the chunk (add) that carried it
	pos   int // 1-based position in that add
	of    int // operations in that add
}

// importLiveOps lists the operations the session still holds, in the order they
// were staged: those of an id a later chunk supersedes are dropped.
func importLiveOps(state *importState) ([]importLiveOp, error) {
	var all []importLiveOp
	var dead []bool
	byID := map[string][]int{}
	for _, c := range state.Chunks {
		for _, sid := range c.Supersedes {
			for _, i := range byID[sid] {
				dead[i] = true
			}
			delete(byID, sid)
		}
		var raws []json.RawMessage
		if err := json.Unmarshal(c.Ops, &raws); err != nil {
			return nil, fmt.Errorf("import_session_corrupt: chunk-%d.json", c.N)
		}
		for j, raw := range raws {
			var h importOpHead
			_ = json.Unmarshal(raw, &h)
			byID[h.ID] = append(byID[h.ID], len(all))
			all = append(all, importLiveOp{id: h.ID, raw: raw, chunk: c.N, pos: j + 1, of: len(raws)})
			dead = append(dead, false)
		}
	}
	live := all[:0]
	for i, op := range all {
		if !dead[i] {
			live = append(live, op)
		}
	}
	return live, nil
}

// reauthorizeStaged judges every staged operation again with the committing
// principal's current policy, through the helper `add` uses, so a token
// narrowed since (or a draft that stopped being one) is refused whole. An admin
// passes, as in reauthorizeUnderLock.
func reauthorizeStaged(ctx requestContext, k *kb.KB, ops []importLiveOp) error {
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return nil
	}
	raws := make([]json.RawMessage, len(ops))
	for i, op := range ops {
		raws[i] = op.raw
	}
	args, err := json.Marshal(map[string]interface{}{"action": "add", "operations": raws})
	if err != nil {
		return err
	}
	// Staged operations are judged by the same rule as the arguments of a call.
	if key, ok := unambiguousArguments(args); !ok {
		return denyAmbiguous(key)
	}
	return authorizeTool(p.Policy, k, kbName(k), "import_session", args)
}

// importPlanHash is batchPlanHash over the staged ids (the state the commit
// starts from) bound to the live staged operations, in order: an add after the
// dry run changes what a commit does and so the hash.
func importPlanHash(k *kb.KB, ids []string, ops []importLiveOp) (string, error) {
	base, err := batchPlanHash(k, ids)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(base))
	for _, op := range ops {
		sum := sha256.Sum256(op.raw)
		fmt.Fprintf(h, "\n%s\x00%x", op.id, sum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// importStaleRefusal words the refusal for the staged ids whose live page
// changed since their operation was added; "" when none did.
func importStaleRefusal(k *kb.KB, state *importState) string {
	var stale []string
	for id, e := range state.Staged {
		if e.Hash != importLiveHash(k, id) {
			stale = append(stale, id)
		}
	}
	if len(stale) == 0 {
		return ""
	}
	sort.Strings(stale)
	listed := stale
	if len(listed) > importStaleListMax {
		listed = listed[:importStaleListMax]
	}
	return fmt.Sprintf("import_stale: %d page(s) changed since they were staged: %s; add the operations for them again (an add replaces a stale one) or abort",
		len(stale), strings.Join(listed, ", "))
}

// handler is the commit, under the KB lock: lookup, authorization, stale check,
// plan_hash, the preflight of the whole set, one batchApply. A refusal at any
// step writes nothing and keeps the session. gitWrap follows with the index
// regeneration, the write gate over the whole set and the one commit.
func (c *importCommitter) handler(ctx requestContext, args json.RawMessage) (ToolResult, error) {
	c.session = ""
	var params struct {
		Session  string `json:"session"`
		DryRun   bool   `json:"dry_run"`
		PlanHash string `json:"plan_hash"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return errorResult("invalid params: " + err.Error()), nil
	}
	p := auth.PrincipalFromContext(ctx)
	state, err := importStoreFor(c.k).load(importOwner{ID: p.ID, Via: p.Via}, params.Session)
	if err != nil {
		return errorResult(err.Error()), nil
	}
	if len(state.Staged) == 0 {
		return errorResult("nothing staged"), nil
	}
	ops, err := importLiveOps(state)
	if err != nil {
		return errorResult(err.Error()), nil
	}
	if err := reauthorizeStaged(ctx, c.k, ops); err != nil {
		return errorResult(err.Error()), nil
	}
	if msg := importStaleRefusal(c.k, state); msg != "" {
		return errorResult(msg), nil
	}

	ids := make([]string, 0, len(state.Staged))
	for id := range state.Staged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var planHash string
	if params.DryRun || params.PlanHash != "" {
		if params.DryRun {
			if msg := previewIgnoredPaths(ctx, c.k, ids); msg != "" {
				return errorResult(msg), nil
			}
		}
		h, err := importPlanHash(c.k, ids, ops)
		if err != nil {
			return errorResult(fmt.Sprintf("plan_hash: %v", relPathErr(err, c.k.Root))), nil
		}
		if params.PlanHash != "" && params.PlanHash != h {
			return errorResult("stale_plan: a page this import touches changed since the dry run (plan_hash does not match); run the dry run again and use its new plan_hash"), nil
		}
		planHash = h
	}

	// Each chunk was judged against the KB of its own moment: the whole set is
	// judged once more, with the limits of the session.
	raws := make([]json.RawMessage, len(ops))
	for i, op := range ops {
		raws[i] = op.raw
	}
	caps := batchCaps{maxOps: importSessionMaxOps, maxBytes: importSessionMaxBytes,
		opLabel: func(i int) string {
			return fmt.Sprintf("chunk %d, operation %d of %d", ops[i].chunk, ops[i].pos, ops[i].of)
		}}
	prep, err := batchPreflight(ctx, c.k, raws, caps, nil)
	if err != nil {
		return errorResult(err.Error()), nil
	}
	lines := importLogLines(prep)
	response, err := batchApply(ctx, c.k, c.facts, prep,
		fmt.Sprintf("import_session (%d operation(s)):\n%s", len(prep.ops), strings.Join(lines, "\n")))
	if err != nil {
		return errorResult(err.Error()), nil
	}
	summary := importSummary(len(raws), prep, response)
	if params.DryRun {
		summary["dry_run"] = true
		summary["plan_hash"] = planHash
		summary["committed"] = false
		return jsonResult(summary), nil
	}
	res := jsonResult(summary)
	res.CommitSubject = fmt.Sprintf("import_session: %d operations\n\n%s", len(prep.ops), strings.Join(lines, "\n"))
	c.session = params.Session
	return res, nil
}

// importLogLines is the id list of the log entry and of the commit message: at
// most importLogIDs lines, then how many more.
func importLogLines(p *preparedBatch) []string {
	indexed := map[string]bool{}
	for _, ip := range p.indexPending {
		if ip.add {
			indexed[ip.id] = true
		}
	}
	lines := batchLogLines(p.ops, indexed)
	if len(lines) > importLogIDs {
		more := len(lines) - importLogIDs
		lines = append(lines[:importLogIDs], fmt.Sprintf("… and %d more", more))
	}
	return lines
}

// importSummary is the answer of a commit: the counts, and an entry (as
// concept_batch's) only for the pages that have findings or repairs, so the
// answer for a session at its limits stays small.
func importSummary(operations int, prep *preparedBatch, response map[string]interface{}) map[string]interface{} {
	deleted := 0
	for _, op := range prep.ops {
		if op.Delete {
			deleted++
		}
	}
	entries, _ := response["results"].([]batchResultEntry)
	findings := 0
	results := []batchResultEntry{}
	for _, e := range entries {
		findings += len(e.Findings)
		if len(e.Findings) > 0 || len(e.Repaired) > 0 {
			results = append(results, e)
		}
	}
	out := map[string]interface{}{
		"committed":      true,
		"operations":     operations,
		"written":        len(prep.ops) - deleted,
		"deleted":        deleted,
		"expanded":       len(prep.expanded),
		"findings_total": findings,
		"results":        results,
	}
	for _, key := range []string{"curated_indexes", "cross_kb", "repaired"} {
		if v, ok := response[key]; ok {
			out[key] = v
		}
	}
	return out
}

// onceFindings is what lintWrittenOnce found for a whole batch: the findings
// of each written page by id, the repairs made (counted for the call, not per
// page), the new hash of a repaired page, and the findings that belong to no
// written page (an index, say) as entries named by their path.
type onceFindings struct {
	byID     map[string][]findingOut
	repaired []repairedOut
	hashes   map[string]string
	extra    []batchResultEntry
}

// lintWrittenOnce is repairWritten over every written page in one pass, its
// findings sorted back to the page they name.
func lintWrittenOnce(ctx requestContext, k *kb.KB, results []kb.BatchWriteResult, deleting map[string]bool) *onceFindings {
	var ids []string
	pathID := map[string]string{}
	for _, r := range results {
		if deleting[r.ID] {
			continue
		}
		ids = append(ids, r.ID)
		pathID[r.ID+".md"] = r.ID
		pathID[r.ID+"/index.md"] = r.ID
	}
	findings, repaired, hashes := repairWritten(k, ids, nil, newCallerView(ctx, k))
	out := &onceFindings{byID: map[string][]findingOut{}, repaired: repaired, hashes: hashes}
	for _, f := range findings {
		if id, ok := pathID[f.Path]; ok {
			out.byID[id] = append(out.byID[id], f)
			continue
		}
		out.extra = append(out.extra, batchResultEntry{ID: f.Path, Findings: []findingOut{f}})
	}
	return out
}
