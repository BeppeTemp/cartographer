package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// The write gate (D350), fixed behaviour since D907: no setting turns it off
// or lowers it, and nothing accepts a finding. One enforcement point in
// gitWrap, not per tool: every tool that writes concepts goes through it, and
// the working-tree diff says what changed whatever the tool. After the safe
// fixes a write applies to what it wrote (D349), a write that introduces a
// finding it could have avoided (lint.CheckSpec.AvoidableAtWrite) is rolled
// back to HEAD and refused with each finding and its fix.
// Findings the concepts already had never block a repair, and a check no
// write can avoid (time, a legacy state) is left to the doctor.

// gateStashPop is the stash restore of the baseline step, a variable only so a
// test can make it fail.
var gateStashPop = gitx.StashPop

// gateAfterStage runs once the gate has staged the write, a variable only so a
// test can take a foreign index.lock at that point, deterministically (#2222).
var gateAfterStage = func(*kb.KB) {}

// gatedTool says whether a wrapped tool goes through the gate: the concept
// writers by name prefix (so concept_archive and later concept_* tools need no
// list to edit), supersede and source_register (#1297), and import_session
// (whose commit action is one write judged once). kb_repair,
// repair_revert, conflict_resolve, log_append, snapshot, map_* and index_patch
// are exempt by construction.
func gatedTool(name string) bool {
	// concept_transfer commits two KBs itself and reports findings per KB (D760).
	return (strings.HasPrefix(name, "concept_") && name != "concept_transfer") || name == "supersede" || name == "source_register" || name == "import_session"
}

// writeGateActive says whether the gate can judge a write on this KB: a
// refusal rolls the tree back to HEAD, so it needs a git repository. A KB that
// is not one commits nothing either (D903), and its writes report findings
// without a gate.
func writeGateActive(k *kb.KB) bool { return gitx.IsRepo(k.Root) }

// avoidableFindings keeps the findings a write could have avoided (D907), in
// lint's deterministic order.
//
// personal_data is the one check whose avoidability is the KB's policy, not the
// registry's (D2789): its spec is not AvoidableAtWrite, and it
// is kept here when the KB's personal_data setting is block.
func avoidableFindings(k *kb.KB, findings []lint.Finding) []lint.Finding {
	block := k.PersonalDataMode() == kb.PersonalDataBlock
	var out []lint.Finding
	for _, f := range lint.Order(findings) {
		if s, ok := lint.Spec(f.Check); ok && (s.AvoidableAtWrite || (block && f.Check == "personal_data")) {
			out = append(out, f)
		}
	}
	return out
}

// gatePrecheck decides, before the handler runs, whether this call can be
// gated: the tree must be clean (rolling back would destroy foreign changes)
// and HEAD must exist. It prints one stderr line when it skips.
func gatePrecheck(k *kb.KB) bool {
	if gitx.HeadUnborn(k.Root) {
		fmt.Fprintln(os.Stderr, "cartographer: write_gate skipped: repository has no commit yet")
		return false
	}
	status, err := gitx.Status(k.Root)
	if err != nil || strings.TrimSpace(status) != "" {
		fmt.Fprintln(os.Stderr, "cartographer: write_gate skipped: working tree not clean before write")
		return false
	}
	return true
}

// gateMessage is a finding's message as the gate compares it: without the
// history clause of a potential_secret, which differs for a page and its move.
func gateMessage(m string) string { return strings.TrimSuffix(m, lint.SecretHistoryClause) }

type gateKey struct{ path, check, message string }

// gateIdentity is what the gate compares a finding by. A check that quotes the
// page's own text (open_marker quotes its first marker line) is keyed on path
// and check alone, and the finding's Count says how many there are: editing
// the quoted line is not a new finding, adding a marker is (#2220).
func gateIdentity(path, check, message string) gateKey {
	if check == "open_marker" {
		message = ""
	}
	// Trap: a personal_data message ends, after lint.PersonalDataDetailMark, in
	// the count and the body lines. Lines must not enter the identity: an edit
	// that shifts a value down would read as a new finding. The head (kind and
	// location) is the identity and Finding.Count the multiplicity (gateCount),
	// so editing a line is not a new finding and adding a value is.
	if check == "personal_data" {
		message = lint.PersonalDataHead(message)
	}
	return gateKey{path, check, gateMessage(message)}
}

// gateCount is the multiplicity of a finding for the gate: its Count for a
// counted check, 1 otherwise.
//   - open_marker: the markers found.
//   - personal_data: the values of one kind and location, so a value added to a
//     page that already had one is counted.
//   - escaped_newlines: the hits; its message is constant, so removing some
//     hits from a page that already had the finding is not a new one.
func gateCount(f lint.Finding) int {
	if (f.Check == "open_marker" || f.Check == "escaped_newlines" || f.Check == "personal_data") && f.Count > 0 {
		return f.Count
	}
	return 1
}

// judgeWrite is the gate proper. It runs after the handler, the generated
// index regeneration and the repair-on-write (D349), so what it judges is what
// would be committed. It fails open (nil) on a git problem that leaves the
// tree intact, and rolls back on a refusal, which it returns.
//
// A finding on a page the caller cannot see is neither judged nor named: a
// caller scoped to some maps is not blocked by, and learns nothing of, what
// its write does to the rest (the same rule the read tools follow).
// What it judges is the KB the caller can read: a page it cannot read is, for
// every check, an absent one (lint.ScopedCheckVisible), so a link to it is
// refused as a link to a missing page and a refusal never tells the two apart.
func judgeWrite(k *kb.KB, toolName string, args json.RawMessage, view *callerView) *ToolResult {
	// Everything the gate stages or stashes goes into a quarantine object
	// directory that is deleted on return: a refused write leaves no object in
	// the repository, not even the blob of the refused text (#2186). The quarantine
	// has a private index (its entries name quarantined blobs), so the real index
	// is never written here and a foreign index.lock cannot strand it (#2222); the
	// commit stages the write again into the real store.
	q, err := gitx.NewQuarantine(k.Root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: write_gate skipped (%s): %v\n", toolName, err)
		return nil
	}
	defer q.Close()
	changes, err := gitx.StagedChangesEnv(k.Root, q.Env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: write_gate skipped (%s): %v\n", toolName, err)
		return nil
	}
	gateAfterStage(k)
	var written, gone, baseIDs []string
	renamedFrom := map[string]string{} // new concept id -> old concept id
	addBase := func(id string) { baseIDs = append(baseIDs, id) }
	for _, c := range changes {
		newID, newOK := kb.ConceptIDOfPath(c.Path)
		switch c.Status {
		case "D":
			if newOK {
				gone = append(gone, string(newID))
				addBase(string(newID))
			}
		case "R":
			oldID, oldOK := kb.ConceptIDOfPath(c.OldPath)
			if oldOK {
				gone = append(gone, string(oldID))
				addBase(string(oldID))
			}
			if newOK {
				written = append(written, string(newID))
				if oldOK {
					renamedFrom[string(newID)] = string(oldID)
				}
			}
		case "A":
			if newOK {
				written = append(written, string(newID))
			}
		default:
			if newOK {
				written = append(written, string(newID))
				addBase(string(newID))
			}
		}
	}
	if len(written) == 0 && len(gone) == 0 {
		return nil
	}
	pairUnmatchedMoves(changes, renamedFrom, func(o, n string) bool { return samePage(k, o, n) })
	// Only what the caller may be told of decides whether the baseline is paid:
	// a finding it cannot see must not change the latency of the call.
	post := slices.DeleteFunc(avoidableFindings(k, writeLintFindings(k, written, gone, view)), func(f lint.Finding) bool { return !view.sees(f) })
	if toolName == "source_register" {
		// A registration that worked before the gate must still work: the
		// shape of a Source is bound when one template says so, and a journal
		// whose templates do not settle it, or whose curated index is missing, is left
		// to lint and the doctor.
		post = slices.DeleteFunc(post, func(f lint.Finding) bool {
			return f.Check == "template_missing" || (f.Check == "index_incomplete" && strings.Contains(f.Message, "missing or unreadable"))
		})
	}
	if toolName == "concept_move" {
		// A move into a name no Map holds yet is a rename (the services
		// namespace migration): the folder is left to lint and the doctor.
		post = slices.DeleteFunc(post, func(f lint.Finding) bool { return f.Check == "unmapped_folder" })
	}
	if len(post) == 0 {
		return nil
	}

	// Baseline: the same concepts at HEAD. Only paid when the write left
	// something to judge.
	if err := gitx.StashPushAllEnv(k.Root, append(kb.ServerGitEnv(), q.Env...)...); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: write_gate skipped (%s): %v\n", toolName, err)
		return nil
	}
	base := avoidableFindings(k, writeLintFindings(k, baseIDs, nil, view))
	if err := gateStashPop(k.Root, q.Env...); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: write_gate: restoring the write failed (%s): %v\n", toolName, err)
		_ = gitx.StashDrop(k.Root, q.Env...)
		discard(k, toolName)
		res := errorResult("write_gate: could not restore the write, nothing was written")
		return &res
	}
	pre := map[gateKey]int{}
	for _, f := range base {
		pre[gateIdentity(f.Path, f.Check, f.Message)] += gateCount(f)
	}
	oldPath := map[string]string{} // finding path of a renamed concept -> its old path
	for newID, oldID := range renamedFrom {
		oldPath[newID+".md"] = oldID + ".md"
		// An expanded concept's findings are reported on its index.md.
		oldPath[newID+"/index.md"] = oldID + "/index.md"
	}

	var introduced []lint.Finding
	for _, f := range post {
		if !view.sees(f) {
			continue
		}
		p := f.Path
		if op, ok := oldPath[p]; ok {
			p = op
		}
		if pre[gateIdentity(p, f.Check, f.Message)] >= gateCount(f) {
			continue
		}
		// A finding that names the moved concept (a map's index_incomplete)
		// is the same finding under its old id.
		msg := f.Message
		for newID, oldID := range renamedFrom {
			msg = strings.ReplaceAll(msg, newID, oldID)
			// A fix hint spells the page by file name ("write ../topic.md"):
			// a rename changes that too.
			if nb, ob := path.Base(newID)+".md", path.Base(oldID)+".md"; nb != ob {
				msg = strings.ReplaceAll(msg, nb, ob)
			}
		}
		if pre[gateIdentity(p, f.Check, msg)] < gateCount(f) {
			introduced = append(introduced, f)
		}
	}
	if len(introduced) == 0 {
		return nil
	}
	// The corrected body of an escaped_newlines page is read before discard
	// rolls the tree back, from what the caller sees only (introduced is
	// already filtered by view.sees).
	var corrected []string
	for _, f := range introduced {
		if f.Check != "escaped_newlines" {
			continue
		}
		if text, ok := correctedBody(k, f.Path); ok {
			corrected = append(corrected, text)
		}
	}
	discard(k, toolName)
	fix := expandedLinkFix(toolName, args, renamedFrom)
	introduced = mergeOrphanAndIndex(introduced, fix)
	for i, f := range introduced {
		introduced[i] = view.redact(f)
	}
	entryAdvice := nameExpandedLinks(introduced, fix)
	body, _ := json.Marshal(findingsOut(introduced))
	advice := "Fix each one as its message and fix say, then retry; concept_batch is atomic, so a page and the link, index entry or target it needs can land in one call."
	if entryAdvice {
		advice += " A new page in a map with a curated index needs index_entry: true on its concept_write, concept_new or creating concept_batch write."
	}
	if toolName == "source_register" {
		advice = sourceRegisterAdvice(introduced)
	}
	if toolName == "import_session" {
		// The session is kept: the fix is to stage the corrected pages again (an
		// add of a staged id replaces it, D100008), then commit again.
		advice = "Fix each one as its message and fix say: add the corrected pages to the session (an add of an id already staged replaces its operations) and the page, link, index entry or target they need, then commit again; the session is kept."
		if entryAdvice {
			advice += " A new page in a map with a curated index needs index_entry: true on its creating write."
		}
	}
	for _, f := range introduced {
		if f.Check == "personal_data" {
			advice += " For personal_data, remove the value or replace it with a placeholder; this KB's settings.yaml personal_data key (warn, block, off) decides whether it blocks."
			break
		}
	}
	if len(corrected) > 0 {
		advice += " For escaped_newlines, resend the body with real line breaks; the corrected body follows as the next content block(s)."
	}
	res := errorResult(fmt.Sprintf("write_gate: refused, nothing was written. This call introduced %d finding(s) a write can avoid (D907):\n%s\n%s",
		len(introduced), body, advice))
	for _, text := range corrected {
		res.Content = append(res.Content, ContentBlock{Type: "text", Text: text})
	}
	return &res
}

// correctedBody is the raw content block of a refused escaped_newlines page:
// a first line naming the page, then the body with real line breaks, verbatim.
// It is a block of its own, never a field of the JSON finding: json.Marshal
// would escape the line breaks again, which is the defect being refused. The
// finding's fix carries no copy of the body (lint stays cheap). It reads the
// page as the write left it, so it must run before the tree is rolled back.
func correctedBody(k *kb.KB, findingPath string) (string, bool) {
	id := strings.TrimSuffix(findingPath, ".md")
	cd, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil && strings.HasSuffix(id, "/index") {
		cd, err = k.ReadConcept(okf.ConceptID(strings.TrimSuffix(id, "/index")))
	}
	if err != nil {
		return "", false
	}
	fixed, ok := lint.UnescapeNewlines(cd.Body)
	if !ok {
		return "", false
	}
	return "corrected body of " + findingPath + " (send it as the body; frontmatter unchanged):\n" + fixed, true
}

// sourceRegisterAdvice is the trailing advice of a refused source_register,
// built from the checks the refusal carries (#1376): title_quality asks for a
// shorter title, title_h1_mismatch for the body's first heading to match the
// title (or go), any other check for the generic reading of message and fix.
func sourceRegisterAdvice(introduced []lint.Finding) string {
	var parts []string
	var other bool
	seen := map[string]bool{}
	for _, f := range introduced {
		if seen[f.Check] {
			continue
		}
		seen[f.Check] = true
		switch f.Check {
		case "title_quality":
			parts = append(parts, "title_quality: shorten the title")
		case "title_h1_mismatch":
			parts = append(parts, "title_h1_mismatch: align the body's first heading with the title, or drop it")
		default:
			other = true
		}
	}
	if other {
		parts = append(parts, "any other check: as its message and fix say")
	}
	return "Fix each one (" + strings.Join(parts, "; ") + ") and retry; the index entry is added by source_register itself."
}

// pairUnmatchedMoves completes renamedFrom for the pages git's similarity
// heuristic reported as a delete plus an add: a small page whose frontmatter or
// links a move rewrote falls under the rename threshold, and its findings would
// then look new under the new id. A deleted and an added concept page that are
// the only ones with that file name, and for which same(deletedPath, addedPath)
// holds (the judge passes: same title and type), are the same page moved. An
// unrelated delete plus create that happens to share a file name (every expanded
// concept is an index.md) is not paired, so it is judged as the new page it is.
func pairUnmatchedMoves(changes []gitx.FileChange, renamedFrom map[string]string, same func(oldPath, newPath string) bool) {
	type page struct{ id, path string }
	deleted, added := map[string][]page{}, map[string][]page{}
	for _, c := range changes {
		id, ok := kb.ConceptIDOfPath(c.Path)
		if !ok {
			continue
		}
		base := path.Base(c.Path)
		switch c.Status {
		case "D":
			deleted[base] = append(deleted[base], page{string(id), c.Path})
		case "A":
			added[base] = append(added[base], page{string(id), c.Path})
		}
	}
	for base, olds := range deleted {
		if news := added[base]; len(olds) == 1 && len(news) == 1 && same(olds[0].path, news[0].path) {
			renamedFrom[news[0].id] = olds[0].id
		}
	}
}

// samePage says whether the page deleted from oldPath (read at HEAD) and the
// one added at newPath (read from the working tree) have the same frontmatter
// title and type: the identity a move keeps.
func samePage(k *kb.KB, oldPath, newPath string) bool {
	oldRaw, err := gitx.ShowFile(k.Root, "HEAD", filepath.ToSlash(oldPath))
	if err != nil {
		return false
	}
	newRaw, err := os.ReadFile(filepath.Join(k.Root, filepath.FromSlash(newPath)))
	if err != nil {
		return false
	}
	ot, oty, ok1 := titleAndType(oldRaw)
	nt, nty, ok2 := titleAndType(string(newRaw))
	return ok1 && ok2 && ot == nt && oty == nty
}

func titleAndType(content string) (title, typ string, ok bool) {
	raw, _, has := okf.SplitFrontmatter(content)
	if !has {
		return "", "", false
	}
	fm, err := okf.ParseFrontmatter(raw)
	if err != nil {
		return "", "", false
	}
	t, _ := fm.Get("title")
	ty, _ := fm.Get("type")
	title, _ = t.(string)
	typ, _ = ty.(string)
	return title, typ, title != ""
}

// discard returns the tree to HEAD; a failure is logged, the refusal still goes
// out (the caller holds the KB lock and checked the tree was clean).
func discard(k *kb.KB, toolName string) {
	if err := k.DiscardUncommitted(); err != nil { // falls back past a foreign index.lock (#2190)
		fmt.Fprintf(os.Stderr, "cartographer: write_gate: rollback failed (%s): %v\n", toolName, err)
	}
}

// orphanIndexFix is the one fix of a page that is both an orphan and missing
// from its map's curated index (#1273).
const orphanIndexFix = "link the page from another page and pass index_entry: true (or add its entry to the map's index) in the same call"

// expandedLinkFix words how a page gets the link its expanded parent lacks. A
// write lands with the link in one batch; a move cannot go in a batch, so the
// link to the source goes first and the move rewrites it, unless the call
// keeps the links as they are.
func expandedLinkFix(toolName string, args json.RawMessage, renamedFrom map[string]string) func(child, parent string) string {
	var params struct {
		RewriteLinks *bool `json:"rewrite_links"`
	}
	_ = json.Unmarshal(args, &params) // the handler already accepted them
	return func(child, parent string) string {
		source, moved := renamedFrom[child]
		switch {
		case toolName != "concept_move" || !moved:
			return fmt.Sprintf("add a link to %s in the page %s (concept_patch), in the same concept_batch", child, parent)
		case params.RewriteLinks != nil && !*params.RewriteLinks:
			return fmt.Sprintf("instead of the move, send one concept_batch that writes %s, links it from %s and deletes %s (this works when no other page links %s)", child, parent, source, source)
		}
		return fmt.Sprintf("add a link to %s in the page %s with concept_patch, then repeat the concept_move, which rewrites it", source, parent)
	}
}

// expandedIndexParent is the expanded concept whose own curated index an
// index_incomplete finding names: that index is the concept's page, which
// index_entry (it adds to the map's index) never writes.
func expandedIndexParent(f lint.Finding) (string, bool) {
	dir, ok := strings.CutSuffix(f.Path, "/index.md")
	return dir, ok && f.Check == "index_incomplete" && strings.Contains(dir, "/")
}

// nameExpandedLinks gives each such finding its fix, and reports whether the
// index_entry advice still applies: not when the only missing entries are
// links from expanded concepts.
func nameExpandedLinks(findings []lint.Finding, fix func(child, parent string) string) bool {
	const prefix = "missing curated index entry for "
	expanded, mapEntry := false, false
	for i, f := range findings {
		if parent, ok := expandedIndexParent(f); ok {
			if child, ok := strings.CutPrefix(f.Message, prefix); ok {
				expanded = true
				findings[i].Message += " — one fix: " + fix(child, parent) + "; index_entry adds only to the map's index"
			}
			continue
		}
		expanded = expanded || strings.Contains(f.Message, expandedOrphanMark)
		mapEntry = mapEntry || f.Check == "index_incomplete" || strings.HasSuffix(f.Message, orphanIndexFix)
	}
	return mapEntry || !expanded
}

// expandedOrphanMark is in the merged finding of an orphan child of an
// expanded concept.
const expandedOrphanMark = ", and missing from the page "

// mergeOrphanAndIndex folds, for a page the call introduced, the orphan finding
// and the index_incomplete finding naming it into one: the two have one fix,
// and reported apart they read as two problems. The merged finding keeps the
// check "orphan" and the page's path, and names both checks so a caller
// searching for either finds it. A finding without its partner is untouched.
func mergeOrphanAndIndex(in []lint.Finding, fix func(child, parent string) string) []lint.Finding {
	const prefix = "missing curated index entry for "
	missing := map[string]int{} // concept id -> index of its index_incomplete finding
	for i, f := range in {
		if f.Check == "index_incomplete" && strings.HasPrefix(f.Message, prefix) {
			missing[strings.TrimPrefix(f.Message, prefix)] = i
		}
	}
	if len(missing) == 0 {
		return in
	}
	drop := map[int]bool{}
	out := make([]lint.Finding, 0, len(in))
	for i, f := range in {
		if f.Check == "orphan" {
			id := strings.TrimSuffix(f.Path, ".md")
			id = strings.TrimSuffix(id, "/index")
			if j, ok := missing[id]; ok && !drop[j] {
				drop[j] = true
				f.Fix = nil
				if parent, expanded := expandedIndexParent(in[j]); expanded {
					// The parent's link clears both.
					f.Message = "orphan and index_incomplete: " + f.Message + expandedOrphanMark + parent +
						" — one fix: " + fix(id, parent)
				} else {
					f.Message = "orphan and index_incomplete: " + f.Message + ", and missing from the map's curated index"
					f.Message += " — one fix: " + orphanIndexFix
				}
				in[i] = f
			}
		}
	}
	for i, f := range in {
		if !drop[i] {
			out = append(out, f)
		}
	}
	return out
}
