package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// importSessionHint ends concept_batch's over-cap refusals.
const importSessionHint = "; for an import larger than one call use import_session (begin, add, commit)"

// importStatusStaleMax bounds the stale ids a status lists.
const importStatusStaleMax = 100

// toolImportSession is the staged import: operations arrive in chunks that each
// obey the per-call limits of concept_batch, are validated on arrival and are
// parked in the store (importstore.go). The stage actions touch local state
// only: no KB lock, no commit, no sync. `commit` goes through gitWrap, so the
// tool is OwnsCommit for the write veto, WritesNothing for the actions that
// stage, and Previews for a commit with dry_run (never WritesNothing).
func toolImportSession(k *kb.KB, facts *factFinder) Tool {
	// The commit action is the one that writes: it runs through gitWrap (sync,
	// one gate, one commit, one push); the stage actions never reach it.
	commit := gitWrap(k, importCommitTool(k, facts))
	t := Tool{
		Name: "import_session",
		Description: "Stage an import over one concept_batch call. One session per KB, one hour. " +
			"action: begin; add (session, operations: as concept_batch, checked on arrival; a staged id again: no-op if identical, else its staged operations are replaced); " +
			"status; abort; commit (dry_run, plan_hash): one gate, one commit.",
		OwnsCommit:    true,
		WritesNothing: importStagesOnly,
		Previews:      importCommitDryRun,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["action"],
			"properties": {
				"action": {"type": "string", "enum": ["begin", "add", "status", "abort", "commit"]},
				"session": {"type": "string"},
				"operations": {"type": "array", "items": {"type": "object"}},
				"dry_run": {"type": "boolean"},
				"plan_hash": {"type": "string"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Action     string            `json:"action"`
				Session    string            `json:"session"`
				Operations []json.RawMessage `json:"operations"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			p := auth.PrincipalFromContext(ctx)
			owner := importOwner{ID: p.ID, Via: p.Via}
			st := importStoreFor(k)
			st.sweep()
			var res ToolResult
			var err error
			switch params.Action {
			case "begin":
				res, err = importBegin(st, owner)
			case "add":
				res, err = importAdd(ctx, k, st, owner, params.Session, params.Operations)
			case "status":
				res, err = importStatus(k, st, owner, params.Session)
			case "abort":
				res, err = importAbort(st, owner, params.Session, p.Policy.Admin)
			case "commit":
				return commit.Handler(ctx, args)
			default:
				return errorResult("'action' must be begin, add, status, abort or commit"), nil
			}
			if err != nil {
				return errorResult(err.Error()), nil
			}
			return res, nil
		},
	}
	t.InputSchema = withReasonProperty(t.Name, t.InputSchema)
	t.GitWrapped = true // accepts `reason`, which the commit carries
	return t
}

// importStagesOnly is WritesNothing: the actions that stage write local state,
// never the tree, so the write veto does not judge them.
func importStagesOnly(args json.RawMessage) bool {
	var p struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(args, &p) != nil {
		return false
	}
	switch p.Action {
	case "begin", "add", "status", "abort":
		return true
	}
	return false
}

func importBegin(st *importStore, owner importOwner) (ToolResult, error) {
	meta, err := st.begin(owner)
	if err != nil {
		return ToolResult{}, err
	}
	return jsonResult(map[string]interface{}{
		"session":    meta.Session,
		"expires_at": meta.ExpiresAt,
		"limits": map[string]int{
			"operations":          importSessionMaxOps,
			"bytes":               importSessionMaxBytes,
			"chunks":              importSessionMaxChunks,
			"operations_per_add":  conceptBatchMaxOps,
			"bytes_per_add":       conceptBatchMaxTotalBytes,
			"lifetime_in_seconds": int(importSessionTTL.Seconds()),
		},
	}), nil
}

// importLiveHash is the content hash of the live page, or "absent".
func importLiveHash(k *kb.KB, id string) string {
	if _, bad := reservedIDRefusal(k, "", id); bad {
		return "absent" // a reserved file is no page: its hash is not told
	}
	c, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		return "absent"
	}
	return c.ContentHash
}

// importOpHead is the part of an operation the staging reads.
type importOpHead struct {
	Op string `json:"op"`
	ID string `json:"id"`
}

func importAdd(ctx requestContext, k *kb.KB, st *importStore, owner importOwner, session string, raws []json.RawMessage) (ToolResult, error) {
	state, err := st.load(owner, session)
	if err != nil {
		return ToolResult{}, err
	}
	caps := batchCaps{maxOps: conceptBatchMaxOps, maxBytes: conceptBatchMaxTotalBytes}
	if ref := caps.checkCount(len(raws)); ref != nil {
		return ToolResult{}, ref
	}
	heads := make([]importOpHead, len(raws))
	for i, raw := range raws {
		_ = json.Unmarshal(raw, &heads[i]) // a malformed one is the preflight's to word
	}
	// An id whose operations are exactly those already staged, on a live page
	// that did not move, is staged: drop it and say so.
	var already []string
	raws, heads, already = dropStagedIdentical(k, state, raws, heads)
	if len(raws) == 0 {
		return jsonResult(map[string]interface{}{
			"session":        session,
			"accepted":       0,
			"already_staged": already,
			"note":           "already staged, unchanged: nothing to do",
			"staged_ops":     state.Ops,
			"staged_bytes":   state.Bytes,
			"remaining_ops":  max(importSessionMaxOps-state.Ops, 0),
			"restaged":       []string{},
		}), nil
	}
	// What the earlier chunks staged and still holds: an id whose live page
	// moved since is stale and the new operations replace it.
	staged := stagedIDs{}
	var supersedes, replaced []string
	merged := map[string]importStaged{} // an expand of a page an earlier chunk creates joins that entry
	for i, h := range heads {
		e, ok := state.Staged[h.ID]
		if !ok || h.ID == "" {
			continue
		}
		if containsString(supersedes, h.ID) {
			continue // an earlier operation of this call already replaces it
		}
		if e.Hash != importLiveHash(k, h.ID) {
			supersedes = append(supersedes, h.ID)
			continue
		}
		if h.Op == "expand" {
			if e.Created && !e.Expanded && !seenBefore(heads, i, h.ID) {
				staged[h.ID] = stagedCreated
				merged[h.ID] = e
				continue
			}
			// An expand alone would drop a staged write it follows; over a staged
			// expand-only entry (or with a write in this call) it is a replacement.
			if expandOnlyIn(heads, h.ID) && slices.ContainsFunc(e.Kinds, func(kind string) bool { return kind != "expand" }) {
				return ToolResult{}, refusal(fmt.Sprintf("operation %d of %d: duplicate id in import session: %s is already staged and expanded; add its write with the expand to replace the staged operations, or drop this operation", i+1, len(raws), h.ID))
			}
		}
		// Other operations on a staged id whose page did not move: the caller
		// corrects a staged page (a refused commit writes nothing, so the page
		// never moves): they replace the staged ones (D100008).
		supersedes = append(supersedes, h.ID)
		replaced = append(replaced, h.ID)
	}
	if _, err := batchPreflight(ctx, k, raws, caps, staged); err != nil {
		return ToolResult{}, err
	}
	entries := stagedEntries(k, raws, heads, merged)
	sort.Strings(supersedes)
	ops, _ := json.Marshal(raws)
	after, err := st.addChunk(owner, session, ops, entries, supersedes)
	if err != nil {
		return ToolResult{}, err
	}
	res := map[string]interface{}{
		"session":       session,
		"accepted":      len(raws),
		"staged_ops":    after.Ops,
		"staged_bytes":  after.Bytes,
		"remaining_ops": max(importSessionMaxOps-after.Ops, 0),
		"restaged":      supersedes,
	}
	if len(already) > 0 {
		res["already_staged"] = already
	}
	if len(replaced) > 0 {
		res["note"] = "replaced the staged operations of " + strings.Join(replaced, ", ") + " with this add's"
	}
	return jsonResult(res), nil
}

// dropStagedIdentical removes from the add the ids whose operations equal, in
// order, the ones the session holds for them, on a live page still at the
// recorded hash; it returns what is left and the dropped ids.
func dropStagedIdentical(k *kb.KB, state *importState, raws []json.RawMessage, heads []importOpHead) ([]json.RawMessage, []importOpHead, []string) {
	held := map[string][]string{} // id -> compact operations since its last supersession
	for _, c := range state.Chunks {
		for _, id := range c.Supersedes {
			delete(held, id)
		}
		var ops []json.RawMessage
		if json.Unmarshal(c.Ops, &ops) != nil {
			continue
		}
		for _, op := range ops {
			var h importOpHead
			if json.Unmarshal(op, &h) != nil || h.ID == "" {
				continue
			}
			held[h.ID] = append(held[h.ID], compactJSON(op))
		}
	}
	mine := map[string][]string{}
	for i, h := range heads {
		mine[h.ID] = append(mine[h.ID], compactJSON(raws[i]))
	}
	same := map[string]bool{}
	var already []string
	for id, ops := range mine {
		e, ok := state.Staged[id]
		if !ok || id == "" || e.Hash != importLiveHash(k, id) || !slices.Equal(ops, held[id]) {
			continue
		}
		same[id] = true
		already = append(already, id)
	}
	sort.Strings(already)
	var outRaws []json.RawMessage
	var outHeads []importOpHead
	for i, h := range heads {
		if !same[h.ID] {
			outRaws = append(outRaws, raws[i])
			outHeads = append(outHeads, h)
		}
	}
	return outRaws, outHeads, already
}

// compactJSON is the canonical text of an operation: decoded and encoded
// again with sorted keys and no HTML escaping, so the stored (escaped) form and
// the received one compare equal.
func compactJSON(raw json.RawMessage) string {
	var v interface{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return string(raw)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return string(raw)
	}
	return b.String()
}

// seenBefore reports whether an earlier operation of the chunk has the id.
func seenBefore(heads []importOpHead, i int, id string) bool {
	for _, h := range heads[:i] {
		if h.ID == id {
			return true
		}
	}
	return false
}

// stagedEntries builds one importStaged per id of the chunk, in order of
// appearance; an expand joining an earlier chunk's creation extends that entry.
func stagedEntries(k *kb.KB, raws []json.RawMessage, heads []importOpHead, merged map[string]importStaged) []importStaged {
	var out []importStaged
	at := map[string]int{}
	for i, h := range heads {
		j, ok := at[h.ID]
		if !ok {
			e := importStaged{ID: h.ID, Hash: importLiveHash(k, h.ID)}
			if m, joined := merged[h.ID]; joined {
				e = m
			}
			j = len(out)
			at[h.ID] = j
			out = append(out, e)
		}
		e := &out[j]
		e.Kinds = append(e.Kinds, h.Op)
		e.Ops++
		e.Bytes += len(raws[i])
		switch h.Op {
		case "write":
			if e.Hash == "absent" {
				e.Created = true
			}
		case "expand":
			e.Expanded = true
		}
	}
	return out
}

func importStatus(k *kb.KB, st *importStore, owner importOwner, session string) (ToolResult, error) {
	state, err := st.load(owner, session)
	if err != nil {
		return ToolResult{}, err
	}
	byKind := map[string]int{}
	var stale []string
	for id, e := range state.Staged {
		for _, kind := range e.Kinds {
			byKind[kind]++
		}
		if e.Hash != importLiveHash(k, id) {
			stale = append(stale, id)
		}
	}
	sort.Strings(stale)
	listed := stale
	if len(listed) > importStatusStaleMax {
		listed = listed[:importStatusStaleMax]
	}
	return jsonResult(map[string]interface{}{
		"session":       session,
		"expires_at":    state.Meta.ExpiresAt,
		"chunks":        len(state.Chunks),
		"staged_ids":    len(state.Staged),
		"staged_ops":    state.Ops,
		"staged_bytes":  state.Bytes,
		"remaining_ops": max(importSessionMaxOps-state.Ops, 0),
		"by_kind":       byKind,
		"stale":         listed,
		"stale_count":   len(stale),
	}), nil
}

func importAbort(st *importStore, owner importOwner, session string, admin bool) (ToolResult, error) {
	if session == "" && !admin {
		return ToolResult{}, errors.New("'session' is required")
	}
	removed, err := st.abort(owner, session, admin)
	if err != nil {
		return ToolResult{}, err
	}
	return jsonResult(map[string]interface{}{"aborted": removed}), nil
}

// expandOnlyIn reports whether every operation of the add on id is an expand.
func expandOnlyIn(heads []importOpHead, id string) bool {
	for _, h := range heads {
		if h.ID == id && h.Op != "expand" {
			return false
		}
	}
	return true
}
