package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

const genericNotFound = "not found"

// Denial codes (D343). A denial reads "forbidden: <code>: <hint>": the
// "forbidden" prefix is what existing clients match on, the code is what an
// agent branches on. Non-disclosure rule: the reason describes the caller's own
// token and its own arguments, never hidden content, and the exact-concept
// sites that answer genericNotFound must keep answering it (a reason there
// would confirm that the id exists). A batch denial never names an operation
// for being out of scope; a malformed one is named (namedArgumentError).
const (
	denyUnclassifiedTool = "unclassified_tool"
	denyBadArguments     = "bad_arguments"
	denyReadOnlyToken    = "read_only_token"
	denyNeedsWholeKB     = "needs_whole_kb"
	denyOutsideScope     = "outside_scope"
	denyTemplateUnusable = "template_unusable"
	denyMissingID        = "missing_id"
	denyNoKBAccess       = "no_kb_access"
	denyNoPrincipal      = "no_principal"
	denyUnboundFolder    = "unbound_folder"
	denyReadOnlyProfile  = "read_only_profile"
	denyArtifactsRO      = "artifacts_read_only"
	denyReadOnlyKB       = "read_only_kb"
	denySecretsRestr     = "secrets_restricted"
	denyDeniedByHook     = "denied_by_hook"
	denyHookUnavailable  = "hook_unavailable"
	denyDraftsOnly       = "drafts_only"
)

var denyHints = map[string]string{
	denyUnclassifiedTool: "the tool has no policy class",
	denyBadArguments:     "the arguments are not valid JSON for this tool",
	denyReadOnlyToken:    "the token has no write grant on this KB",
	denyNeedsWholeKB:     "the token is scoped to maps, journals or types and this call needs an unscoped grant",
	denyOutsideScope:     "the target is outside the maps, journals or types the token grants",
	denyTemplateUnusable: "template missing, unreadable or without a literal type",
	denyMissingID:        "this call needs a non-empty id",
	denyNoKBAccess:       "the token has no access to this KB",
	denyNoPrincipal:      "no principal resolved for this connection",
	denyArtifactsRO:      "the token's rule for this KB carries artifacts: r, which withholds the tools that change skills, agents and hooks",
	denySecretsRestr:     "the token holds no authority over this KB's secrets (a rule with secrets: none; for a kind: client token, a rule that does not say secrets: allow, which is the fix: add secrets: allow to the role rule, giving a token with only scopes: a role in their place first, and changing the proxy token's rule for a person behind a kind: client token with proxy: true; or write rules scoped to maps, journals or types only), which refuses the secret tools (they stay listed, the call is refused), secret resolution and the concept fields that point at a secret",
	denyDeniedByHook:     "a hook the operator configured refused this write",
	denyHookUnavailable:  "a hook the operator configured could not be reached and its failure policy is fail_closed: retry later or ask the operator",
	denyDraftsOnly:       "the token's rule for this KB carries writes: drafts, which allows creating, changing and deleting only pages whose status is draft, and never changing a status",
	denyReadOnlyKB:       "this KB is read-only on this connection: its access is read on the client (knowledge_bases access: read), or the folder reaches it only by a binding's subtree, or it is a transversal KB the folder is not bound to (knowledge_bases transversal, D2410); the other KBs of the connection stay writable",
	denyReadOnlyProfile:  "this connection was opened read-only (access=read-min): connect without it to write",
	denyUnboundFolder: "this session is read-only because the folder it was started in is bound to no KB: " +
		"bind the folder (cartographer workspace bind <provider> <path> --kb <name>) or declare its repository in a KB's paths.yaml, then start a new agent session",
}

// deny builds the reasoned denial for code, with an optional replacement hint.
func deny(code string, hint ...string) error {
	h := denyHints[code]
	if len(hint) > 0 {
		h = hint[0]
	}
	return fmt.Errorf("forbidden: %s: %s", code, h)
}

const (
	resourceCollection   = "collection"
	resourceExact        = "exact-concept"
	resourceMove         = "source-destination"
	resourceWhole        = "whole-kb"
	resourceCuratedIndex = "curated-index"
	resourceBatch        = "multi-concept-batch"
	// resourceKBWrite addresses no page but shows and takes what every writer
	// of the KB shares: it needs a whole-KB write grant (lease, D2891).
	resourceKBWrite = "kb-write"
)

// resourceClassForTool is an exhaustive registry inventory. Keeping it next
// to the policy resolver makes a new tool fail closed at registration until
// its resource semantics are deliberately chosen.
// IsToolName reports whether name is a tool this build can register. Every
// registered tool must have a resource class (RegisterKBTools panics otherwise),
// so resourceClassForTool is the complete list; the client's doctor uses it to
// tell a stale Cartographer tool name from any other word__word (D320).
func IsToolName(name string) bool { return resourceClassForTool(name) != "" }

func resourceClassForTool(name string) string {
	switch name {
	case "atlas_overview", "changes_since", "map_list", "concept_list", "graph_neighbors", "graph_context", "link_suggest", "graph_path", "graph_edges", "search", "contradiction_report", "service_list", "source_list", "work_list", "dashboard_list", "dashboard_get", "kb_guide":
		return resourceCollection
	case "concept_read", "concept_history", "concept_write", "concept_new", "concept_patch", "concept_expand", "concept_collapse", "concept_merge", "concept_delete", "supersede", "asset_read", "asset_list", "asset_write", "asset_delete", "service_get":
		return resourceExact
	case "concept_move", "concept_archive", "concept_transfer":
		return resourceMove
	case "concept_batch", "import_session":
		return resourceBatch
	case "index_patch":
		return resourceCuratedIndex
	case "index_get", "log_tail", "conflicts_list", "skill_list", "artifact_list", "template_list", "preset_list", "map_create", "map_update", "map_delete", "log_append", "source_register", "ingest_setup", "snapshot", "commit_gate", "conflict_resolve", "git_conflict_resolve", "sync_status", "sync_check", "sync_pull", "reindex", "kb_status", "secret_list", "secret_resolve", "secret_set", "secrets_init", "skill_install", "artifact_read", "artifact_write", "artifact_delete", "artifact_move", "cross_link_rewrite", "dashboard_patch", "dashboard_delete", "validate", "lint", "gate_check", "kb_repair", "repair_revert", "kb_review":
		return resourceWhole
	case "lease":
		return resourceKBWrite
	default:
		return ""
	}
}

// installPolicy binds a KB's immutable data-plane descriptors to the central
// dispatch gate. It performs no I/O until a tool is actually called.
func installPolicy(s *Server, k *kb.KB) {
	s.SetAuthorizer(func(ctx context.Context, tool string, args json.RawMessage) error {
		p := auth.PrincipalFromContext(ctx)
		if p.ID != "" && p.Policy.Admin {
			return nil
		}
		name := s.PolicyKB()
		if name == "" {
			name = kbName(k)
		}
		if tool == "" {
			if p.Policy.HasKBAccess(name, false) {
				return nil
			}
			return deny(denyNoKBAccess)
		}
		shape := s.toolShape(tool)
		err := authorizeShaped(p.Policy, k, name, tool, args, shape)
		// Every grant on the KB of this kind of call hears which argument is
		// wrong: the fault is read from the tool's schema and the caller's
		// own arguments, never from the KB (#2943).
		if err != nil && p.Policy.HasKBAccess(name, shape.write) {
			s.mu.Lock()
			t := s.tools[tool]
			s.mu.Unlock()
			return namedArgumentError(t, shape.class, args, err)
		}
		return err
	})
}

// reauthorizeUnderLock repeats the same decision immediately before a
// mutation. A changed concept classification between dispatch and git lock
// therefore cannot turn a previously authorized request into a write.
func reauthorizeUnderLock(ctx context.Context, k *kb.KB, tool string, args json.RawMessage) error {
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return nil
	}
	return authorizeTool(p.Policy, k, kbName(k), tool, args)
}

// authorizeTool is authorizeShaped for a core tool, by its name.
func authorizeTool(policy auth.Policy, k *kb.KB, name, tool string, args json.RawMessage) error {
	return authorizeShaped(policy, k, name, tool, args, coreToolShape(tool))
}

// authorizeShaped decides whether the policy may call the tool, given its shape
// (whether it writes and its resource class), which a plugin's tool takes from
// its registration and a core tool from the static table.
func authorizeShaped(policy auth.Policy, k *kb.KB, name, tool string, args json.RawMessage, shape toolShape) error {
	// A write tool outside draftsWriteTools is closed to a token whose only
	// write on the KB is drafts-only, whatever its arguments say: the answer
	// names the rule rather than a scope or a whole-KB problem. A token with
	// another write rule on the KB keeps the answers that rule gives.
	if shape.write && shape.class != "" && !draftsWriteTools[tool] {
		if only, other := policy.HoldsDraftsOnlyWrite(name); only && !other {
			return deny(denyDraftsOnly, "this tool is not available under a drafts-only rule")
		}
	}
	return authorizeRules(policy, k, name, tool, args, shape)
}

// authorizeBatchOps is the per-operation rule of a call that carries a list of
// concept operations (concept_batch): every operation must individually pass
// allowedWrite, drafts-only rule included, and a denial names no operation.
// name is the KB's name.
func authorizeBatchOps(policy auth.Policy, k *kb.KB, name string, rawOps []json.RawMessage) error {
	// The type an expand is judged on when a write of the same id creates the
	// page in this list: the page does not exist yet, so the stored type is none.
	creatingType := map[string]string{}
	for _, opRaw := range rawOps {
		var f map[string]json.RawMessage
		if json.Unmarshal(opRaw, &f) == nil && stringField(f, "op") == "write" {
			if id := stringField(f, "id"); id != "" {
				if _, ok := creatingType[id]; !ok {
					creatingType[id] = frontmatterType(f["frontmatter"])
				}
			}
		}
	}
	for _, opRaw := range rawOps {
		var opFields map[string]json.RawMessage
		if json.Unmarshal(opRaw, &opFields) != nil {
			return deny(denyBadArguments)
		}
		id := stringField(opFields, "id")
		proposedType := frontmatterType(opFields["frontmatter"])
		intent := writeIntent{proposedType: proposedType}
		// A forced delete and an expand are refused under a drafts-only rule
		// only inside the perimeter, after allowedWrite: outside it the answer
		// stays the generic one.
		var forceDenied bool
		switch stringField(opFields, "op") {
		case "expand":
			// An expand leaves the status alone, which a drafts-only rule
			// admits only through concept_expand, closed under that rule: the
			// batch must not open it.
			intent.status = statusUntouched
			intent.proposedType = creatingType[id]
			forceDenied = draftsOnlyOnly(policy, name)
		case "delete":
			intent.status = statusUntouched
			forceDenied = forceRequested(opFields) && draftsOnlyOnly(policy, name)
		case "patch":
			intent.status = statusPatch
			intent.mentionsStatus = patchMentionsStatus(opFields)
		default:
			// "write", and an unknown op as the strictest: the handler
			// rejects the unknown one anyway.
			intent.status = statusFullWrite
			intent.fm = frontmatterMap(opFields["frontmatter"])
		}
		if err := writeDenial(allowedWrite(policy, k, name, id, intent), deny(denyOutsideScope, "an operation is outside the maps, journals or types the token grants")); err != nil {
			return err
		}
		if forceDenied {
			return deny(denyDraftsOnly)
		}
	}
	return nil
}

// authorizeRules is the body of authorizeShaped once the closed-tool step has
// passed.
func authorizeRules(policy auth.Policy, k *kb.KB, name, tool string, args json.RawMessage, shape toolShape) error {
	write, class := shape.write, shape.class
	if class == "" {
		return deny(denyUnclassifiedTool)
	}
	// Tested before the whole-KB switch so every write tool, scoped or not,
	// names the missing write grant rather than a scope problem. A token with
	// no grant on this KB at all is not told its token is read-only: that
	// would confirm the KB exists, and the exact-concept sites must answer
	// genericNotFound to it (TestMultiKBIsolation_...).
	if write && policy.HasKBAccess(name, false) && !policy.HasKBAccess(name, true) {
		return deny(denyReadOnlyToken)
	}
	// A tool that addresses no page but shares state across the KB's scopes
	// needs whole-KB write: a map-scoped writer would read and block the
	// claims of other scopes. The read-only case is refused just above.
	if class == resourceKBWrite {
		if !policy.HasKBAccess(name, true) {
			return deny(denyNoKBAccess, fmt.Sprintf("the token has no scope on KB %q", name))
		}
		if !policy.AllowsWholeKB(name, true) {
			return deny(denyNeedsWholeKB)
		}
		return nil
	}
	// Whole-KB tools have no safe partial semantics. The list is deliberately
	// conservative; adding an unclassified tool can only deny a restricted caller.
	if class == resourceWhole {
		// A KB no scope of the token covers is not a scoped KB: say so, by the
		// name the caller itself targeted (#2446).
		if !policy.HasKBAccess(name, false) {
			return deny(denyNoKBAccess, fmt.Sprintf("the token has no scope on KB %q", name))
		}
		// kb_status answers a scoped caller too: its handler then returns
		// only that caller's own `access` (D100043).
		if tool == "kb_status" {
			return nil
		}
		if !policy.AllowsWholeKB(name, write) {
			return deny(denyNeedsWholeKB)
		}
		if artifactWriteTools[tool] && !policy.AllowsArtifactWrite(name) {
			return deny(denyArtifactsRO)
		}
		if tool == "git_conflict_resolve" && !policy.AllowsArtifactWrite(name) && settlesArtifactConflict(k, args) {
			return deny(denyArtifactsRO, artifactConflictHint)
		}
		if secretTools[tool] && !policy.AllowsSecrets(name) {
			return deny(denySecretsRestr)
		}
		// A template and a conflict-resolved file are whole bodies a later
		// call copies into pages: a token with no secrets authority may not
		// write secret_refs or secrets_source through them.
		if policy.WithholdsSecrets(name) && writesSecretFieldBody(tool, args) {
			return deny(denySecretsRestr)
		}
		return nil
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(args, &raw); err != nil {
		return deny(denyBadArguments)
	}
	if class == resourceCollection && !policy.HasKBAccess(name, false) {
		return deny(denyNoKBAccess)
	}
	if tool == "service_get" {
		var serviceArgs struct {
			ResolveSecrets bool `json:"resolve_secrets"`
		}
		if json.Unmarshal(args, &serviceArgs) != nil {
			return deny(denyBadArguments)
		}
		if serviceArgs.ResolveSecrets && !policy.AllowsWholeKB(name, true) {
			return deny(denyNeedsWholeKB)
		}
		if serviceArgs.ResolveSecrets && !policy.AllowsSecrets(name) {
			return deny(denySecretsRestr)
		}
	}
	// A token that writes this KB only through secrets: none rules may not set
	// a field that points at a secret. Tested after the KB-access check, so a
	// token with no grant on the KB still gets what it got before.
	if secretFieldTools[tool] && policy.WithholdsSecrets(name) && mentionsSecretField(args) {
		return deny(denySecretsRestr)
	}
	// concept_move, concept_archive and supersede carry a whole concept without
	// naming the field: the stored frontmatter of the source decides.
	if secretCarryingTools[tool] && policy.WithholdsSecrets(name) && sourcesHoldSecretFields(k, args) {
		return deny(denySecretsRestr)
	}
	if tool == "concept_new" {
		id := stringField(raw, "id")
		proposedType, ok := templateType(k, stringField(raw, "template"))
		if !ok {
			// One text for a missing, unreadable or untyped template, so a
			// scoped token cannot probe templates/.
			return deny(denyTemplateUnusable)
		}
		// concept_new copies the template's frontmatter into the page.
		if policy.WithholdsSecrets(name) && templateHoldsSecretFields(k, stringField(raw, "template")) {
			return deny(denySecretsRestr)
		}
		// The page the template makes carries the template's status: a
		// drafts-only rule admits it only when that is the literal draft.
		fm := map[string]any{}
		if v, present := templateStatus(k, stringField(raw, "template")); present {
			fm["status"] = v
		}
		return writeDenial(allowedWrite(policy, k, name, id, writeIntent{proposedType: proposedType, status: statusFullWrite, fm: fm}), deny(denyOutsideScope))
	}
	// concept_archive is a move to <to>/<last segment> with links always
	// rewritten (D344): whole-KB write, then the single pair must pass.
	if tool == "concept_archive" {
		var a struct {
			ID string `json:"id"`
			To string `json:"to"`
		}
		if json.Unmarshal(args, &a) != nil || a.ID == "" {
			return deny(denyBadArguments)
		}
		if !policy.AllowsWholeKB(name, true) {
			return deny(denyNeedsWholeKB)
		}
		to := a.To
		if to == "" {
			to = "archive"
		}
		if !allowedMove(policy, k, name, a.ID, archiveTarget(a.ID, to)) {
			return deny(denyOutsideScope)
		}
		return nil
	}
	// concept_transfer (D760) rewrites inbound links in this KB, so it needs the
	// whole-KB write grant here; each source must pass, and the target KB's half
	// is authorizeTransferTarget's, run by the tool with both KBs in hand.
	if tool == "concept_transfer" {
		var tr struct {
			Moves []conceptMoveEntry `json:"moves"`
		}
		if json.Unmarshal(args, &tr) != nil || len(tr.Moves) == 0 {
			return deny(denyBadArguments)
		}
		if !policy.AllowsWholeKB(name, true) {
			return deny(denyNeedsWholeKB)
		}
		for _, m := range tr.Moves {
			if !allowedID(policy, k, name, m.SourceID, true, "") {
				return deny(denyOutsideScope)
			}
		}
		return nil
	}
	// Explicit multi-resource moves must be completely authorized before the
	// git wrapper can synchronize or mutate anything.
	if tool == "concept_move" {
		var moves struct {
			SourceID string `json:"source_id"`
			TargetID string `json:"target_id"`
			Moves    []struct {
				SourceID string `json:"source_id"`
				TargetID string `json:"target_id"`
			} `json:"moves"`
			RewriteLinks *bool `json:"rewrite_links"`
		}
		if json.Unmarshal(args, &moves) != nil {
			return deny(denyBadArguments)
		}
		// Link rewriting walks and writes arbitrary inbound concepts. A bounded
		// source/destination grant is sufficient only when it is disabled.
		draftsRewrite := false
		if (moves.RewriteLinks == nil || *moves.RewriteLinks) && !policy.AllowsWholeKB(name, true) {
			if only, other := policy.HoldsDraftsOnlyWrite(name); only && !other {
				// D100005: allowed when no concept page links to a
				// moved page (checked below, once the pairs pass); the server
				// rewrites the index lines itself.
				draftsRewrite = true
			} else {
				return deny(denyNeedsWholeKB, "pass rewrite_links=false for a scoped token")
			}
		}
		pairs := moves.Moves
		if len(pairs) == 0 {
			pairs = append(pairs, struct {
				SourceID string `json:"source_id"`
				TargetID string `json:"target_id"`
			}{moves.SourceID, moves.TargetID})
		}
		if len(pairs) == 0 {
			return deny(denyBadArguments)
		}
		for _, pair := range pairs {
			if err := writeDenial(allowedMoveWrite(policy, k, name, pair.SourceID, pair.TargetID), deny(denyOutsideScope)); err != nil {
				return err
			}
		}
		if draftsRewrite {
			var mps []movePair
			for _, pair := range pairs {
				mps = append(mps, movePair{pair.SourceID, pair.TargetID})
			}
			return draftsMoveLinkers(policy, k, name, mps)
		}
		return nil
	}
	// concept_batch addresses several distinct exact concepts at once
	// (D125): every id in "operations" must individually pass allowedID
	// before the batch can proceed, and a denied id rejects the whole call
	// without disclosing which one — same non-disclosure guarantee as a
	// single concept_write, just applied to the full explicit set up front.
	if tool == "concept_batch" {
		var batchArgs struct {
			Operations []json.RawMessage `json:"operations"`
		}
		if json.Unmarshal(args, &batchArgs) != nil || len(batchArgs.Operations) == 0 {
			return deny(denyBadArguments)
		}
		return authorizeBatchOps(policy, k, name, batchArgs.Operations)
	}
	// import_session: `add` stages a list of operations, each judged as in
	// concept_batch (the drafts rule included, a denial naming none); every
	// other action needs the write grant on the KB.
	if tool == "import_session" {
		var sessionArgs struct {
			Action     string            `json:"action"`
			Operations []json.RawMessage `json:"operations"`
		}
		if json.Unmarshal(args, &sessionArgs) != nil {
			return deny(denyBadArguments)
		}
		if sessionArgs.Action == "add" {
			if len(sessionArgs.Operations) == 0 {
				return deny(denyBadArguments)
			}
			return authorizeBatchOps(policy, k, name, sessionArgs.Operations)
		}
		if !policy.HasKBAccess(name, true) {
			return deny(denyNoKBAccess)
		}
		return nil
	}
	// index_patch addresses a bounded root/Map/Journal resource, not a
	// concept: it is authorized against that resource directly rather than
	// falling through to the "id" field logic below, which expects a
	// ConceptID. The root index has no map/journal of its own — it affects
	// the whole KB's atlas view — so it requires the same unscoped write
	// grant as the resourceWhole tools above; a Map/Journal path is checked
	// against that single collection, same as allowedMove's destination.
	if tool == "index_patch" {
		var indexArgs struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &indexArgs) != nil {
			return deny(denyBadArguments)
		}
		if normalizeIndexPath(indexArgs.Path) == "" {
			if policy.AllowsWholeKB(name, true) {
				return nil
			}
			return deny(denyNeedsWholeKB)
		}
		mapName, journalName := normalizeIndexPath(indexArgs.Path), ""
		if meta, err := k.ReadArchiveMeta(mapName); err == nil {
			if kind, _ := meta.Get("kind"); kind == "journal" {
				mapName, journalName = "", mapName
			}
		}
		// Not AllowsCollection: the index lists pages of every type, so a role
		// narrowed by type may not rewrite it; its own entry is written with
		// index_entry when the page is created, under the page's grant (D714).
		if policy.Allows(name, mapName, journalName, "", true) {
			return nil
		}
		return deny(denyOutsideScope)
	}
	if tool == "supersede" {
		var relation struct {
			SourceID string `json:"source_id"`
			TargetID string `json:"target_id"`
		}
		if json.Unmarshal(args, &relation) != nil {
			return deny(denyBadArguments)
		}
		if !allowedID(policy, k, name, relation.SourceID, true, "") || !allowedID(policy, k, name, relation.TargetID, true, "") {
			return deny(denyOutsideScope)
		}
		return nil
	}

	// Exact concept operations share the conventional id/concept_id/service_id
	// fields. Missing or forbidden resources intentionally collapse to not found.
	// concept_merge redirects every inbound link of the satellite across the
	// whole KB (pages and curated indexes), so it needs the whole-KB write
	// grant, as concept_move with link rewriting does. A caller with no
	// access to the KB at all is told not found, as every exact site does.
	if tool == "concept_merge" {
		sat := stringField(raw, "satellite_id")
		if v := stringField(raw, "id"); v != "" && v != sat {
			return errors.New(genericNotFound)
		}
		if !policy.HasKBAccess(name, false) {
			return errors.New(genericNotFound)
		}
		if !policy.AllowsWholeKB(name, true) {
			// The merge rewrites links in pages of any status, which the gate
			// does not know before the walk: a drafts-only token is refused.
			if only, other := policy.HoldsDraftsOnlyWrite(name); only && !other {
				return deny(denyDraftsOnly, "merge rewrites links in pages of any status: use a rule without writes: drafts")
			}
			return deny(denyNeedsWholeKB)
		}
		parts := strings.Split(sat, "/")
		if len(parts) < 2 || !allowedID(policy, k, name, sat, true, "") || !allowedID(policy, k, name, strings.Join(parts[:2], "/"), true, "") {
			return errors.New(genericNotFound)
		}
		return nil
	}
	// Authorize the field the handler reads, not the first one present: a
	// request that carries a second, differing id field is refused.
	idField := exactIDField(tool)
	id := stringField(raw, idField)
	for _, other := range []string{"id", "concept_id", "service_id"} {
		if v := stringField(raw, other); other != idField && v != "" && v != id {
			return errors.New(genericNotFound)
		}
	}
	if id == "" && class == resourceExact {
		return deny(denyMissingID)
	}
	if id != "" {
		proposedType := frontmatterType(raw["frontmatter"])
		if write && draftsWriteTools[tool] {
			intent := writeIntent{proposedType: proposedType}
			var forceDenied bool // refused after allowedWrite, inside the perimeter only
			switch tool {
			case "concept_patch":
				intent.status = statusPatch
				intent.mentionsStatus = patchMentionsStatus(raw)
			case "concept_delete":
				intent.status = statusUntouched
				forceDenied = forceRequested(raw) && draftsOnlyOnly(policy, name)
			default: // concept_write
				intent.status = statusFullWrite
				intent.fm = frontmatterMap(raw["frontmatter"])
			}
			if err := writeDenial(allowedWrite(policy, k, name, id, intent), errors.New(genericNotFound)); err != nil {
				return err
			}
			if forceDenied {
				return deny(denyDraftsOnly, "force is not available under a drafts-only rule: it lifts the cross-KB link refusal")
			}
		} else if !allowedID(policy, k, name, id, write, proposedType) {
			return errors.New(genericNotFound)
		}
		if !write && !conceptExists(k, id) {
			// The path of an artifact is told where it is read, to a grant of
			// the whole KB only.
			if hint, ok := artifactReadHint(k, id); ok && tool == "concept_read" && policy.AllowsWholeKB(name, false) {
				return errors.New(hint)
			}
			return errors.New(genericNotFound)
		}
		return nil
	}
	// A caller may only request an explicitly scoped collection inside an
	// allowed map/journal. Unscoped collection reads are filtered by Visible.
	// A collection has no type, so the type selector is not consulted (D228).
	if scope := stringField(raw, "scope", "map", "journal"); scope != "" && !policy.AllowsCollection(name, scope, "", false) && !policy.AllowsCollection(name, "", scope, false) {
		return deny(denyOutsideScope)
	}
	return nil
}

func conceptExists(k *kb.KB, id string) bool {
	conceptID, err := okf.PathToID(id + ".md")
	if err != nil {
		return false
	}
	_, err = k.ReadConcept(conceptID)
	return err == nil
}

func kbName(k *kb.KB) string {
	if k.AuthName != "" {
		return k.AuthName
	}
	parts := strings.Split(strings.TrimRight(k.Root, "/"), "/")
	return parts[len(parts)-1]
}

// exactIDField is the argument a tool's handler reads its concept id from.
func exactIDField(tool string) string {
	switch tool {
	case "asset_read", "asset_list", "asset_write", "asset_delete":
		return "concept_id"
	case "service_get":
		return "service_id"
	}
	return "id"
}

func stringField(raw map[string]json.RawMessage, names ...string) string {
	for _, name := range names {
		var value string
		if b := raw[name]; len(b) > 0 && json.Unmarshal(b, &value) == nil {
			return value
		}
	}
	return ""
}

func frontmatterType(raw json.RawMessage) string {
	var values map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &values) != nil {
		return ""
	}
	v, _ := values["type"].(string)
	return v
}

// templateType resolves the actual type that concept_new will write. A
// template with an unreadable, missing, or dynamically substituted type is
// denied to scoped callers rather than being authorized as an untyped create.
func templateType(k *kb.KB, slug string) (string, bool) {
	fm, ok := templateFrontmatter(k, slug)
	if !ok {
		return "", false
	}
	t, present := fm.Get("type")
	if !present {
		return "", false
	}
	typeName, ok := t.(string)
	return typeName, ok && typeName != "" && !strings.Contains(typeName, "{{")
}

// templateFrontmatter parses the frontmatter of templates/<slug>.md.
func templateFrontmatter(k *kb.KB, slug string) (*okf.Frontmatter, bool) {
	if slug == "" || strings.Contains(slug, "/") || strings.Contains(slug, "\\") {
		return nil, false
	}
	path, err := k.ResolveRootPath("templates/" + slug + ".md")
	if err != nil {
		return nil, false
	}
	contentBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	fmRaw, _, ok := okf.SplitFrontmatter(string(contentBytes))
	if !ok {
		return nil, false
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return nil, false
	}
	return fm, true
}

// templateStatus is the status value the template's frontmatter holds, read as
// the type is: a status that is not the literal string draft is never accepted
// by a drafts-only rule, so a placeholder in it (vars) cannot set one.
func templateStatus(k *kb.KB, slug string) (any, bool) {
	fm, ok := templateFrontmatter(k, slug)
	if !ok {
		return nil, false
	}
	return fm.Get("status")
}

// kbRosterVisible reports whether the caller may see the /clients roster rows
// of a KB. The roster is protocol metadata (a row names a KB, not a concept),
// so any read grant on the KB is enough, whatever its map/journal/type
// selectors; an admin sees every KB. The zero principal (no ID) is non-admin
// and holds no rules: nothing is visible, fail-closed.
func kbRosterVisible(ctx context.Context, name string) bool {
	// An isolated session sees only its own set: this is the one predicate
	// behind every view that names a KB (relations, links, notices).
	if isolatedOutside(ctx, name) {
		return false
	}
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return true
	}
	return p.Policy.HasKBAccess(name, false)
}

// readableKBs keeps, in order, the KBs of names the caller may read at all
// (kbRosterVisible: any read grant, whatever its selectors). It is what a
// routed connection may advertise and name (D1096); the zero principal gets
// none.
func readableKBs(ctx context.Context, names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if kbRosterVisible(ctx, n) {
			out = append(out, n)
		}
	}
	return out
}

// writesAnyKB reports whether the caller holds a write grant on at least one
// of names; an identified admin does, the zero principal holds nothing.
func writesAnyKB(ctx context.Context, names []string) bool {
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return len(names) > 0
	}
	for _, n := range names {
		if p.Policy.HasKBAccess(n, true) {
			return true
		}
	}
	return false
}

// Visible is the reusable collection predicate. It never treats an unreadable
// concept as visible, avoiding an error side channel for restricted callers.
func Visible(ctx context.Context, k *kb.KB, id string) bool {
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return true
	}
	return allowedID(p.Policy, k, kbName(k), id, false, "")
}

func VisibleCollection(ctx context.Context, k *kb.KB, name, kind string) bool {
	p := auth.PrincipalFromContext(ctx)
	if p.ID != "" && p.Policy.Admin {
		return true
	}
	if kind == "journal" {
		return p.Policy.AllowsCollection(kbName(k), "", name, false)
	}
	return p.Policy.AllowsCollection(kbName(k), name, "", false)
}

// artifactWriteTools take a caller-chosen artifact path and content: the tools
// an `artifacts: r` rule withholds whatever their arguments (#1405). Files the
// server writes with fixed content (templates/source.md) stay allowed.
// git_conflict_resolve is not one: it also settles pages, so the rule withholds
// it call by call (settlesArtifactConflict, D-new-conflict-follows-the-file).
var artifactWriteTools = map[string]bool{
	"artifact_write": true, "artifact_delete": true, "artifact_move": true, "skill_install": true,
	// A dashboard is a KB-root file of caller-chosen content, written like an artifact.
	"dashboard_patch": true, "dashboard_delete": true,
}

const artifactConflictHint = "the token's rule for this KB carries artifacts: r, which withholds settling a conflict on a file outside the pages " +
	"(a skill, agent, hook, template or settings file): settle it with a token that may change artifacts; a conflict on a page can still be settled"

// settlesArtifactConflict reports whether a git_conflict_resolve call names an
// open conflict on a file outside data/. The registered entry decides, never the
// look of the id: hooks/run can be a page or a file. No entry, or an unreadable
// registry, answers false: the tool then reports its own error. The arguments
// are decoded as the handler decodes them.
func settlesArtifactConflict(k *kb.KB, args json.RawMessage) bool {
	var p struct {
		ConceptID string `json:"concept_id"`
	}
	if json.Unmarshal(args, &p) != nil {
		return false
	}
	open, err := k.ListConflicts()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(open, func(c kb.Conflict) bool {
		return c.ConceptID == p.ConceptID && c.Kind == kb.ConflictKindArtifact &&
			!strings.HasPrefix(filepath.ToSlash(c.Path), "data/")
	})
}

// secretTools reveal or change a KB's secrets: the whole-KB tools an
// `secrets: none` rule withholds (D1894). A new tool that touches secrets is
// added here and to TestSecretsNoneTools. secret_list is deliberately NOT in it:
// it shows a caller what concept_read already shows that caller (the names and
// targets of secret_refs and secrets_source, never a value), and says
// authority:false to a `secrets: none` caller instead of refusing it; its row of
// TestSecretsNoneTools states so.
var secretTools = map[string]bool{"secret_resolve": true, "secret_set": true, "secrets_init": true}

// secretFieldTools write concept frontmatter, where secret_refs and
// secrets_source point a concept at a secret.
var secretFieldTools = map[string]bool{
	"concept_write": true, "concept_new": true, "concept_patch": true,
	"concept_batch": true, "concept_merge": true, "concept_expand": true,
	"import_session": true,
}

// secretCarryingTools take a concept by id and keep or move its frontmatter, so
// a token with no secrets authority may not apply them to a concept that holds
// secret_refs or secrets_source.
var secretCarryingTools = map[string]bool{"concept_move": true, "concept_archive": true, "supersede": true}

// sourcesHoldSecretFields reports whether any source concept of the call (and
// each satellite of an expanded one) holds secret_refs or secrets_source. A
// source that does not exist is the tool's error to word; any other read error
// fails closed.
func sourcesHoldSecretFields(k *kb.KB, args json.RawMessage) bool {
	var a struct {
		ID       string `json:"id"`
		SourceID string `json:"source_id"`
		Moves    []struct {
			SourceID string `json:"source_id"`
		} `json:"moves"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	ids := []string{a.ID, a.SourceID}
	for _, m := range a.Moves {
		ids = append(ids, m.SourceID)
	}
	for _, id := range ids {
		if id == "" || okf.ValidateID(id) != nil {
			continue
		}
		for _, pair := range movePairs(k, id, id) {
			data, err := k.ReadConcept(okf.ConceptID(pair.from))
			if errors.Is(err, okf.ErrNotFound) {
				continue
			}
			if err != nil || strings.Contains(data.FrontmatterRaw, "secret_refs") || strings.Contains(data.FrontmatterRaw, "secrets_source") {
				return true
			}
		}
	}
	return false
}

// writesSecretFieldBody reports whether the call writes a whole body that names
// secret_refs or secrets_source: artifact_write of templates/*.md, or
// git_conflict_resolve with strategy edit. Conservative like mentionsSecretField.
func writesSecretFieldBody(tool string, args json.RawMessage) bool {
	var a struct {
		Path     string `json:"path"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Strategy string `json:"strategy"`
		Body     string `json:"body"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	var text string
	switch tool {
	case "artifact_write":
		p := strings.TrimPrefix(strings.ReplaceAll(a.Path, "\\", "/"), "./")
		if !strings.HasPrefix(strings.ToLower(p), "templates/") {
			return false
		}
		text = a.Content
		if a.Encoding == "base64" {
			// artifact_write stores the decoded bytes: judge those. Undecodable
			// content is refused by the tool itself; fail closed on it here.
			data, err := base64.StdEncoding.DecodeString(a.Content)
			if err != nil {
				return true
			}
			text = string(data)
		}
	case "git_conflict_resolve":
		if a.Strategy != "edit" {
			return false
		}
		text = a.Body
	default:
		return false
	}
	return strings.Contains(text, "secret_refs") || strings.Contains(text, "secrets_source")
}

// templateHoldsSecretFields reports whether the template's frontmatter names
// secret_refs or secrets_source. An unreadable template is templateType's to
// refuse.
func templateHoldsSecretFields(k *kb.KB, slug string) bool {
	if slug == "" || strings.Contains(slug, "/") || strings.Contains(slug, "\\") {
		return false
	}
	path, err := k.ResolveRootPath("templates/" + slug + ".md")
	if err != nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	fmRaw, _, ok := okf.SplitFrontmatter(string(data))
	return ok && (strings.Contains(fmRaw, "secret_refs") || strings.Contains(fmRaw, "secrets_source"))
}

// mentionsSecretField reports whether any key or string value of the decoded
// arguments names secret_refs or secrets_source. Conservative: a false positive
// denies, it never allows; an undecodable argument is not this check's to
// judge (the tool answers bad_arguments).
func mentionsSecretField(args json.RawMessage) bool {
	var v interface{}
	if json.Unmarshal(args, &v) != nil {
		return false
	}
	var walk func(interface{}) bool
	walk = func(x interface{}) bool {
		switch t := x.(type) {
		case map[string]interface{}:
			for k, e := range t {
				if strings.Contains(k, "secret_refs") || strings.Contains(k, "secrets_source") || walk(e) {
					return true
				}
			}
		case []interface{}:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		case string:
			return strings.Contains(t, "secret_refs") || strings.Contains(t, "secrets_source")
		}
		return false
	}
	return walk(v)
}

// SecretsVisible is WholeVisible(read) plus the secrets grant, for the Atlas
// routes that list a KB's secret files.
func SecretsVisible(ctx context.Context, k *kb.KB) bool {
	p := auth.PrincipalFromContext(ctx)
	return p.ID != "" && (p.Policy.Admin || (p.Policy.AllowsWholeKB(kbName(k), false) && p.Policy.SecretsVisible(kbName(k))))
}

// ArtifactWriteVisible is WholeVisible(write) plus the artifacts grant, for the
// routes that change artifact metadata (/api/usage).
func ArtifactWriteVisible(ctx context.Context, k *kb.KB) bool {
	p := auth.PrincipalFromContext(ctx)
	return p.ID != "" && (p.Policy.Admin || p.Policy.AllowsArtifactWrite(kbName(k)))
}

func WholeVisible(ctx context.Context, k *kb.KB, write bool) bool {
	p := auth.PrincipalFromContext(ctx)
	return p.ID != "" && (p.Policy.Admin || p.Policy.AllowsWholeKB(kbName(k), write))
}

// allowedMove requires access to both the source and the destination, for the
// concept and for every satellite an expanded concept carries along. The
// destination does not exist yet, so each destination slot inherits the type of
// the concept it receives.
func allowedMove(policy auth.Policy, k *kb.KB, name, sourceID, targetID string) bool {
	if okf.ValidateID(sourceID) != nil || okf.ValidateID(targetID) != nil {
		return false
	}
	for _, pair := range movePairs(k, sourceID, targetID) {
		if !allowedID(policy, k, name, pair.from, true, "") {
			return false
		}
		_, _, typ := conceptClass(k, pair.from)
		mapName, journalName, _ := conceptClass(k, pair.to)
		if !policy.Allows(name, mapName, journalName, typ, true) {
			return false
		}
	}
	return true
}

// draftsOnlyOnly reports a token whose only write rule on the KB is drafts-only.
func draftsOnlyOnly(policy auth.Policy, name string) bool {
	only, other := policy.HoldsDraftsOnlyWrite(name)
	return only && !other
}

// forceRequested reports a true "force" among the arguments of a delete. A
// value that is not a JSON boolean counts as requested (fail-closed).
func forceRequested(fields map[string]json.RawMessage) bool {
	b, ok := fields["force"]
	if !ok {
		return false
	}
	var v bool
	return json.Unmarshal(b, &v) != nil || v
}

// allowedMoveWrite is allowedMove with the status-aware match, for a tool in
// draftsWriteTools: a drafts-only rule admits the move of a stored draft (and,
// for an expanded concept, of each satellite), and a move never changes the
// status. A destination slot granted only by a drafts-only rule needs the
// moved page to be a draft too, whatever rule granted the source. A page
// outside the perimeter outranks a drafts-only refusal, as in allowedWrite.
func allowedMoveWrite(policy auth.Policy, k *kb.KB, name, sourceID, targetID string) writeVerdict {
	if okf.ValidateID(sourceID) != nil || okf.ValidateID(targetID) != nil {
		return writeOutside
	}
	verdict := writeAllowed
	for _, pair := range movePairs(k, sourceID, targetID) {
		switch allowedWrite(policy, k, name, pair.from, writeIntent{status: statusUntouched}) {
		case writeOutside:
			return writeOutside
		case writeDraftsOnly:
			verdict = writeDraftsOnly
		}
		_, _, typ := conceptClass(k, pair.from)
		mapName, journalName, _ := conceptClass(k, pair.to)
		unrestricted, draftsOnly := policy.WriteMatch(name, mapName, journalName, typ)
		switch {
		case unrestricted:
		case draftsOnly:
			if !draftsAllow(k, pair.from, writeIntent{status: statusUntouched}) {
				verdict = writeDraftsOnly
			}
		default:
			return writeOutside
		}
	}
	return verdict
}

// draftsMoveLinkers is the extra condition of a link-rewriting move under a
// drafts-only rule: link rewriting writes the linking pages, whatever their
// status, so it is admitted only when no concept page outside the moved set
// links to a moved page, and no index.md (root or map) outside the caller's
// write grant does either (the server rewrites the index lines of the maps the
// token may write, as on create and delete). It runs again under the git lock,
// on the post-sync graph. The denial names the linkers the caller may read,
// never a count, and says only that others exist when none is readable.
func draftsMoveLinkers(policy auth.Policy, k *kb.KB, name string, pairs []movePair) error {
	moved := map[okf.ConceptID]bool{}
	moveMap := map[string]string{}
	var olds []okf.ConceptID
	for _, p := range pairs {
		for _, mp := range movePairs(k, p.from, p.to) {
			id := okf.ConceptID(mp.from)
			moved[id] = true
			olds = append(olds, id)
			moveMap[mp.from] = mp.to
		}
	}
	var visible []string
	hidden := false
	failed := func() error {
		return deny(denyDraftsOnly, "could not list the pages linking to the moved drafts; pass rewrite_links=false only for a draft nothing links to")
	}
	err := k.WalkConceptsLinkingTo(olds, nil, func(id okf.ConceptID, _, _ string) error {
		if moved[id] {
			return nil
		}
		if allowedID(policy, k, name, string(id), false, "") {
			visible = append(visible, string(id))
		} else {
			hidden = true
		}
		return nil
	})
	if err != nil {
		return failed()
	}
	maps, err := k.ListArchives()
	if err != nil {
		return failed()
	}
	for _, mapName := range append([]string{""}, maps...) {
		if unrestricted, draftsOnly := policy.WriteMatch(name, mapName, "", ""); unrestricted || draftsOnly {
			continue // inside the grant: the server rewrites its lines
		}
		content, _, ierr := k.IndexHash(mapName)
		if ierr != nil {
			continue
		}
		_, body, _ := okf.SplitFrontmatter(content)
		base := "index.md"
		if mapName != "" {
			base = mapName + "/index.md"
		}
		if _, n := kb.RewriteLinks(body, base, moveMap, k.AssetExists); n == 0 {
			continue
		}
		readable := policy.AllowsWholeKB(name, false)
		if mapName != "" {
			readable = policy.AllowsCollection(name, mapName, "", false)
		}
		if readable {
			visible = append(visible, base)
		} else {
			hidden = true
		}
	}
	if len(visible) == 0 && !hidden {
		return nil
	}
	msg := "link rewriting writes pages outside what this token may write, and "
	if len(visible) == 0 {
		msg += "other pages you cannot read link to a moved draft"
	} else {
		shown := visible
		if len(shown) > 5 {
			shown = shown[:5]
		}
		msg += "these pages link to a moved draft: " + strings.Join(shown, ", ")
		switch {
		case len(visible) > len(shown) && hidden:
			msg += " and more, and other pages you cannot read"
		case len(visible) > len(shown):
			msg += " and more"
		case hidden:
			msg += " and other pages you cannot read"
		}
	}
	return deny(denyDraftsOnly, msg+"; ask a token that may write them to move the draft, or remove those links first")
}

// movePair is one concept that changes ID when sourceID moves to targetID.
type movePair struct{ from, to string }

// movePairs lists the concept and, only when it is expanded, each satellite
// with its target ID (the mapping applyConceptMoves and planTransfer apply).
// A flat concept costs one location lookup; an expanded one walks its own
// directory, never the whole KB. A concept that cannot be located yields just
// itself: the handler fails it afterwards.
func movePairs(k *kb.KB, sourceID, targetID string) []movePair {
	pairs := []movePair{{sourceID, targetID}}
	loc, err := k.LocateConcept(okf.ConceptID(sourceID))
	if err != nil || !loc.Expanded {
		return pairs
	}
	_ = filepath.WalkDir(loc.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != loc.Dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(loc.Dir, path)
		if rerr != nil || !strings.EqualFold(filepath.Ext(rel), ".md") {
			return nil
		}
		// "<dir>/index.md" is the concept "<dir>" (an expanded satellite).
		id, perr := okf.PathToID(strings.TrimSuffix(sourceID+"/"+filepath.ToSlash(rel), "/index.md"))
		if perr != nil || string(id) == sourceID {
			return nil
		}
		pairs = append(pairs, movePair{string(id), targetID + strings.TrimPrefix(string(id), sourceID)})
		return nil
	})
	return pairs
}

func allowedID(policy auth.Policy, k *kb.KB, name, id string, write bool, proposedType string) bool {
	if okf.ValidateID(id) != nil {
		return false
	}
	mapName, journalName, oldType := conceptClass(k, id)
	if proposedType != "" {
		if !policy.Allows(name, mapName, journalName, proposedType, write) {
			return false
		}
		if !conceptExists(k, id) {
			return true
		}
	}
	return policy.Allows(name, mapName, journalName, oldType, write)
}

// draftsWriteTools is the explicit list of tools a drafts-only rule (writes:
// drafts) admits, through allowedWrite. Every other write tool keeps allowedID,
// which ignores such a rule, and is therefore closed to a token that holds
// nothing else: a surface exposed outside is admitted by a list, never by
// "everything except" (AGENTS.md).
var draftsWriteTools = map[string]bool{
	"concept_new":    true,
	"concept_write":  true,
	"concept_patch":  true,
	"concept_batch":  true,
	"import_session": true,
	"concept_delete": true,
	"concept_move":   true,
}

// writeVerdict is the answer of allowedWrite.
type writeVerdict int

const (
	writeAllowed    writeVerdict = iota
	writeOutside                 // outside the perimeter a rule grants: the caller answers as allowedID's denial
	writeDraftsOnly              // inside the perimeter, the drafts-only rule is what fails
)

// statusIntent says what a write does to the page's status.
type statusIntent int

const (
	statusUntouched statusIntent = iota // delete, move
	statusFullWrite                     // the whole frontmatter is replaced: fm is what it proposes
	statusPatch                         // a merge: mentionsStatus says whether it names a status key
)

// writeIntent is what a write proposes, for allowedWrite.
type writeIntent struct {
	proposedType   string
	status         statusIntent
	fm             map[string]any // statusFullWrite: the proposed frontmatter
	mentionsStatus bool           // statusPatch
}

// allowedWrite is allowedID for a write with the status-aware match: a rule with
// DraftsOnly admits the write only when the stored page is a draft (or does not
// exist) and the write cannot change a status. The status of the stored page
// comes from the facets, read now: reauthorizeUnderLock calls this again after
// the sync, so the second answer sees the pulled page.
func allowedWrite(policy auth.Policy, k *kb.KB, name, id string, w writeIntent) writeVerdict {
	if okf.ValidateID(id) != nil {
		return writeOutside
	}
	mapName, journalName, oldType := conceptClass(k, id)
	var draftOK, draftDone bool
	test := func(typ string) writeVerdict {
		unrestricted, draftsOnly := policy.WriteMatch(name, mapName, journalName, typ)
		if unrestricted {
			return writeAllowed
		}
		if !draftsOnly {
			return writeOutside
		}
		if !draftDone {
			draftOK, draftDone = draftsAllow(k, id, w), true
		}
		if draftOK {
			return writeAllowed
		}
		return writeDraftsOnly
	}
	if w.proposedType == "" {
		return test(oldType)
	}
	v := test(w.proposedType)
	if !conceptExists(k, id) {
		return v
	}
	// Both the proposed and the stored type must pass; outside outranks a
	// drafts-only refusal, so a page outside the perimeter stays not found.
	v2 := test(oldType)
	if v == writeOutside || v2 == writeOutside {
		return writeOutside
	}
	if v == writeDraftsOnly || v2 == writeDraftsOnly {
		return writeDraftsOnly
	}
	return writeAllowed
}

// draftsAllow decides a drafts-only rule: the page does not exist, or its stored
// status is exactly draft (a page with no status, another one, a status that is
// not a string or a frontmatter that does not parse is not a draft), and the
// write leaves the status alone or proposes draft.
func draftsAllow(k *kb.KB, id string, w writeIntent) bool {
	conceptID, err := okf.PathToID(id + ".md")
	if err != nil {
		return false
	}
	// Absence is decided by ReadConcept, never by the facets (zero value on any
	// error): an unreadable page exists and cannot be shown to be a draft.
	if _, err := k.ReadConcept(conceptID); err != nil {
		if !errors.Is(err, okf.ErrNotFound) {
			return false
		}
	} else if f := k.ConceptFacets(conceptID); !f.Parsed || f.Status != "draft" {
		return false
	}
	switch w.status {
	case statusFullWrite:
		return proposesDraft(w.fm)
	case statusPatch:
		return !w.mentionsStatus
	}
	return true
}

// proposesDraft: the frontmatter carries status as the string draft and no
// other key that reads as status once trimmed and case-folded.
func proposesDraft(fm map[string]any) bool {
	if s, ok := fm["status"].(string); !ok || s != "draft" {
		return false
	}
	for key := range fm {
		if key != "status" && strings.EqualFold(strings.TrimSpace(key), "status") {
			return false
		}
	}
	return true
}

// patchMentionsStatus reports whether a patch names a status key in frontmatter,
// frontmatter_append, frontmatter_remove or unset, whatever the value: the gate
// cannot simulate applyPatchFrontmatter, so a mention is refused (fail-closed).
// A field that does not decode is a mention too.
func patchMentionsStatus(raw map[string]json.RawMessage) bool {
	isStatus := func(key string) bool { return strings.EqualFold(strings.TrimSpace(key), "status") }
	for _, field := range []string{"frontmatter", "frontmatter_append", "frontmatter_remove"} {
		b := raw[field]
		if len(b) == 0 {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			return true
		}
		for key := range m {
			if isStatus(key) {
				return true
			}
		}
	}
	if b := raw["unset"]; len(b) > 0 {
		var keys []string
		if json.Unmarshal(b, &keys) != nil {
			return true
		}
		for _, key := range keys {
			if isStatus(key) {
				return true
			}
		}
	}
	return false
}

// frontmatterMap decodes a proposed frontmatter object; nil when absent or not one.
func frontmatterMap(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// writeDenial turns a verdict into the denial; outside is what the call site
// answers for a page outside the perimeter (not found, or outside_scope).
func writeDenial(v writeVerdict, outside error) error {
	switch v {
	case writeAllowed:
		return nil
	case writeDraftsOnly:
		return deny(denyDraftsOnly)
	}
	return outside
}

func conceptClass(k *kb.KB, id string) (mapName, journalName, typ string) {
	parts := strings.Split(id, "/")
	if len(parts) > 1 {
		mapName = parts[0]
		if meta, err := k.ReadArchiveMeta(mapName); err == nil {
			if kind, _ := meta.Get("kind"); kind == "journal" {
				journalName, mapName = mapName, ""
			}
		}
	}
	// The type comes from the graph cache's facet lookup (D241), which
	// resolves the file as ReadConcept does and re-reads it only when its
	// signature changed: this runs once per concept in every visibility
	// filter. No frontmatter, one that does not parse, or no type → "".
	if conceptID, err := okf.PathToID(id + ".md"); err == nil {
		if f := k.ConceptFacets(conceptID); f.HasFrontmatter && f.Parsed {
			typ = f.Type
		}
	}
	return
}
