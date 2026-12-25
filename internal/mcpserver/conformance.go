package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"golang.org/x/sync/singleflight"
)

// findingOut is a lint finding as the tools return it (D289): the optional
// machine-readable fix is omitted when the finding has none.
type findingOut struct {
	Path     string         `json:"path"`
	Check    string         `json:"check"`
	Message  string         `json:"message"`
	Fix      *lint.Fix      `json:"fix,omitempty"`
	Proposal *lint.Proposal `json:"proposal,omitempty"`
}

// callerView is what a caller may be told of a lint finding, one rule for the
// write gate's refusal and for a write's own response (D907): a finding on a
// page the caller cannot see is dropped; an artifact (path-less) finding is
// kept only for a caller that sees the whole KB; a whole-graph finding
// (lint.WholeGraphChecks) reaches a caller without whole-KB visibility with
// the check and the visible page only, no other page's id or count, and no
// fix (its fields come from the whole KB's vocabulary and pages). A nil view
// shows everything (the callers that serve the operator).
type callerView struct {
	visible func(id string) bool
	whole   bool
	// crossOK says whether the caller may be told of a finding that names other KBs.
	crossOK func(f lint.Finding) bool
}

// newCallerView is the view of the principal of ctx on k. Whole-KB visibility
// is the read one, as for the read tools.
func newCallerView(ctx requestContext, k *kb.KB) *callerView {
	return &callerView{
		visible: func(id string) bool { return Visible(ctx, k, id) },
		whole:   WholeVisible(ctx, k, false),
		crossOK: func(f lint.Finding) bool { return crossFindingVisible(ctx, k, f) },
	}
}

// conceptMask is the view as the lint's visibility predicate: nil for a caller
// that reads the whole KB, else the concepts it may read. The lint then judges
// the write on a KB in which the others do not exist (a link to one is a broken
// link), so a refusal never tells a hidden page from an absent one.
func (v *callerView) conceptMask() func(okf.ConceptID) bool {
	if v == nil || v.whole || v.visible == nil {
		return nil
	}
	return func(id okf.ConceptID) bool { return v.visible(string(id)) }
}

// seesCross says whether the caller may be told of f as far as the other KBs it
// names go; a finding that names none is always true.
func (v *callerView) seesCross(f lint.Finding) bool {
	return v == nil || v.crossOK == nil || v.crossOK(f)
}

// sees says whether the caller may be told of f at all.
func (v *callerView) sees(f lint.Finding) bool {
	if v != nil && v.crossOK != nil && !v.crossOK(f) {
		return false
	}
	if v == nil || v.whole {
		return true
	}
	if f.Artifact {
		return false
	}
	return v.visible(strings.TrimSuffix(f.Path, ".md"))
}

// redact is f as the caller may read it: unchanged for a whole-KB caller or a
// finding that reads one page, cut down for a whole-graph one.
func (v *callerView) redact(f lint.Finding) lint.Finding {
	if v == nil || v.whole || !lint.WholeGraphChecks[f.Check] {
		return f
	}
	f.Message = fmt.Sprintf("%s: %s fails a check that reads the whole KB; the other pages involved are outside what this caller can see", f.Check, f.Path)
	f.Fix, f.Proposal = nil, nil
	return f
}

// filterRewritten keeps the rewritten concepts the caller can see.
func (v *callerView) filterRewritten(in []rewrittenConcept) []rewrittenConcept {
	if v == nil || v.whole {
		if in == nil {
			return []rewrittenConcept{} // a list is [] when empty, never null (D1327)
		}
		return in
	}
	out := make([]rewrittenConcept, 0, len(in))
	for _, r := range in {
		if v.visible(r.ID) {
			out = append(out, r)
		}
	}
	return out
}

// filterMentions keeps the mentions the caller may be told of: those in pages
// it can see, and artifact ones only for a whole-KB caller (as an index path
// is).
func (v *callerView) filterMentions(in []mentionOut) []mentionOut {
	if v == nil || v.whole {
		return in
	}
	out := make([]mentionOut, 0, len(in))
	for _, m := range in {
		if m.Kind != "artifact" && v.visible(mentionConceptID(m.Path)) {
			out = append(out, m)
		}
	}
	return out
}

// filterPaths keeps the index paths the caller may be told of: an index is a
// whole-KB resource (index_get needs whole-KB access), so a caller without
// whole-KB visibility is told of none.
func (v *callerView) filterPaths(in []string) []string {
	if v == nil || v.whole {
		return in
	}
	return []string{}
}

// filter keeps the findings the caller may see, each redacted.
func (v *callerView) filter(findings []lint.Finding) []lint.Finding {
	if v == nil {
		return findings
	}
	if v.whole {
		return v.dropCross(findings)
	}
	out := make([]lint.Finding, 0, len(findings))
	for _, f := range findings {
		if v.sees(f) {
			out = append(out, v.redact(f))
		}
	}
	return out
}

// dropCross drops, for a whole-KB caller, the findings that name a KB it cannot read.
func (v *callerView) dropCross(findings []lint.Finding) []lint.Finding {
	if v.crossOK == nil {
		return findings
	}
	out := findings
	copied := false
	for i, f := range findings {
		if !crossNamed(f) || v.crossOK(f) {
			if copied {
				out = append(out, f)
			}
			continue
		}
		if !copied {
			out = append([]lint.Finding(nil), findings[:i]...)
			copied = true
		}
	}
	return out
}

func findingsOut(findings []lint.Finding) []findingOut {
	out := make([]findingOut, 0, len(findings))
	for _, f := range findings {
		out = append(out, findingOut{Path: f.Path, Check: f.Check, Message: f.Message, Fix: f.Fix, Proposal: f.Proposal})
	}
	return out
}

// compactFinding is the lint compact mode shape (#841, #1273): one row per
// path with the count of its findings per check, so an index with 50 missing
// entries is one row, not fifty. It is a distinct type so the full findingOut
// contract (message always present, D342) is untouched.
type compactFinding struct {
	Path   string         `json:"path"`
	Checks map[string]int `json:"checks"`
}

// findingsOutMode returns the full findingOut slice, or the compact
// path+checks shape when compact is set (lint compact mode): the per-finding
// message repeats across a check, and an agent locating debt needs only where
// it is and which checks fire. Rows keep the order in which a path first
// appears. The full shape stays the default so no caller is surprised.
func findingsOutMode(findings []lint.Finding, compact bool) interface{} {
	if !compact {
		return findingsOut(findings)
	}
	out := make([]compactFinding, 0, len(findings))
	at := map[string]int{}
	for _, f := range findings {
		i, ok := at[f.Path]
		if !ok {
			i = len(out)
			at[f.Path] = i
			out = append(out, compactFinding{Path: f.Path, Checks: map[string]int{}})
		}
		out[i].Checks[f.Check]++
	}
	return out
}

// findingMap is the map a finding belongs to, for the lint digest=by_map
// breakdown (#841): a concept path's first segment is its map (as
// conceptMapName derives it from an id). An artifact finding (skills/…,
// agents/…, instructions.md — never a concept, lint.Finding.Artifact) has no
// concept map, and a path with no separator is a KB-root file; both group under
// "(root)" so the breakdown stays total.
func findingMap(f lint.Finding) string {
	if f.Artifact {
		return "(root)"
	}
	if i := strings.IndexByte(f.Path, '/'); i > 0 {
		return f.Path[:i]
	}
	return "(root)"
}

// rejectToolParamKeys refuses a frontmatter map that carries a write-tool
// parameter name as a key (D289): an agent that passed if_match, body... inside
// the frontmatter object, which would otherwise be persisted as a field. With
// allowNull a null value passes: in a patch it removes the key, which is the
// repair, not the mistake.
func rejectToolParamKeys(fm map[string]interface{}, allowNull bool) error {
	keys := make([]string, 0, len(fm))
	for k := range fm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if lint.IsToolParamField(k) && !(allowNull && fm[k] == nil) {
			return fmt.Errorf("tool_param_field: frontmatter key %q is a tool parameter, not a field — pass it as a top-level argument", k)
		}
	}
	return nil
}

// findingsOrEmpty is the findings array a write answers with: always present,
// empty when there is nothing to say (D342).
func findingsOrEmpty(f []findingOut) []findingOut {
	if f == nil {
		return []findingOut{}
	}
	return f
}

// scopedFindings is the structural half of writeLintFindings alone, for a write
// that changed no concept's own content (an index_patch, D312), keeping only
// the findings of the check named: what the patch did, not what was already
// there.
func scopedFindings(k *kb.KB, ids []string, check string, view *callerView) []findingOut {
	scoped := make([]okf.ConceptID, len(ids))
	for i, id := range ids {
		scoped[i] = okf.ConceptID(id)
	}
	var kept []lint.Finding
	for _, f := range lint.ScopedCheckVisible(k, scoped, view.conceptMask()) {
		if f.Check == check {
			kept = append(kept, f)
		}
	}
	kept = view.filter(kept)
	if len(kept) == 0 {
		return nil
	}
	return findingsOut(kept)
}

// findingsOrNil is findingsOut with nil for an empty list.
func findingsOrNil(f []lint.Finding) []findingOut {
	if len(f) == 0 {
		return nil
	}
	return findingsOut(f)
}

// writeLintFindings returns the lint findings of the concepts a write left on
// disk (written) or removed (gone) (D289, D312); gate_check's
// changed_ids path (D312) decides pass on their absence.
func writeLintFindings(k *kb.KB, written, gone []string, view *callerView) []lint.Finding {
	var found []lint.Finding
	scoped := make([]okf.ConceptID, 0, len(written)+len(gone))
	for _, id := range written {
		scoped = append(scoped, okf.ConceptID(id))
		if data, err := k.ReadConcept(okf.ConceptID(id)); err == nil {
			found = append(found, lint.CheckConcept(k, okf.ConceptID(id), data.Content)...)
			// unknown_type is a whole-KB check for lint but one page's fact for
			// the gate: lint and the gate report the same page the same (#2220).
			found = append(found, lint.CheckType(k, okf.ConceptID(id), data.Content)...)
		}
	}
	for _, id := range gone {
		scoped = append(scoped, okf.ConceptID(id))
	}
	found = append(found, lint.ScopedCheckVisible(k, scoped, view.conceptMask())...)
	// CheckConcept and ScopedCheck can both report the same thing (the
	// frontmatter-driven part of a body check): one finding, not two.
	seen := map[string]bool{}
	uniq := found[:0]
	for _, f := range found {
		key := f.Path + "\x00" + f.Check + "\x00" + f.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		uniq = append(uniq, f)
	}
	return uniq
}

// conformanceChecks are the checks kb_status counts as conformance debt (D290):
// the D289 ones plus the structural debt that accumulates when nothing
// surfaces it. Everything else lint reports is content, not drift.
var conformanceChecks = map[string]bool{
	"nonstandard_field":         true,
	"tool_param_field":          true,
	"broken_link":               true,
	"broken_cross_kb_link":      true,
	"broken_relation":           true,
	"link_to_retired":           true,
	"index_lists_retired":       true,
	"prose_value":               true,
	"invalid_field_value":       true,
	"stale_open":                true,
	"closed_with_open_items":    true,
	"legacy_archive_descriptor": true,
}

// doctorMarker opens the first line of the body of a log.md entry the
// cartographer-kb-doctor skill wrote when it closed a session: kb_status reads
// the date of the newest one. It is a log marker, not the skill name: existing
// KB logs carry "kb-doctor:", so it stays when the skill is renamed (D958). It
// is matched at the START of the entry body, never anywhere in the block, so a
// write whose id or text only mentions the word (concept_write:
// tools/kb-doctor-checklist, a note "kb-doctor tomorrow") is not a session
// (D1557, amending D958's note).
const doctorMarker = "kb-doctor:"

var logDateRe = regexp.MustCompile(`^## (\d{4}-\d{2}-\d{2})`)

// lastDoctorDate returns the date (YYYY-MM-DD) of the newest log.md entry whose
// body starts with doctorMarker (isDoctorEntry), or "".
func lastDoctorDate(k *kb.KB) string {
	tail, err := k.LogTail("", 1<<20)
	if err != nil {
		return ""
	}
	newest := ""
	for _, block := range strings.Split("\n"+tail, "\n## ")[1:] {
		heading, _, _ := strings.Cut(block, "\n")
		m := logDateRe.FindStringSubmatch("## " + heading)
		if m == nil || !isDoctorEntry(block) {
			continue
		}
		if m[1] > newest {
			newest = m[1]
		}
	}
	return newest
}

// isDoctorEntry reports whether a log.md block (heading line and body) is a
// doctor session: its first non-blank body line starts with doctorMarker.
func isDoctorEntry(block string) bool {
	_, body, _ := strings.Cut(block, "\n")
	for _, line := range strings.Split(body, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return strings.HasPrefix(t, doctorMarker)
		}
	}
	return false
}

// doctorDue says whether a cartographer-kb-doctor session is due (D299): the KB's interval
// has passed since the last one, or there never was one. An interval of 0
// means the operator turned the proposal off.
func doctorDue(lastDoctor string, intervalDays int, now time.Time) bool {
	if intervalDays <= 0 {
		return false
	}
	t, err := time.Parse("2006-01-02", lastDoctor)
	return err != nil || !now.Before(t.AddDate(0, 0, intervalDays))
}

// repairCallHint is the conformance.repair text of kb_status when something is
// repairable: the one call that plans, then applies, every mechanical fix.
const repairCallHint = "kb_repair(check: \"*\") plans every mechanical fix; add dry_run: false to apply them in one commit"

// repairHeldHint is added when "*" leaves some of them out (roleHeldFix).
const repairHeldHint = "; fixes that change who reaches a page are left out and need the check named"

// summarizeConformance turns the findings and the review items the caller may
// see into the kb_status conformance object. A pure function of its inputs, so
// the doctor_suggested truth table is testable without a KB.
//
// doctor_suggested is debt && due (D299): any lint finding the caller can
// see or any review item, once the KB's doctor interval has passed. Time, not
// the first warning, decides, so the flag does not stay on for good on a real
// KB. Every finding counts, not only the conformance checks (D336, D947): a
// finding is a problem, the Health panel shows them all, every one has a way
// out, and a doctor session is done only at zero — a debt that never calls the
// doctor never gets there. Review items count too, observations aside (D947).
//
// repairable counts, per check, every finding kb_repair can fix — conformance
// check or not (D331): fixable alone hid stringified_list or title_h1_mismatch
// from a doctor session planning its mechanical pass.
//
// held is how many of those findings check: "*" leaves out (countRoleHeld).
func summarizeConformance(findings []lint.Finding, held, reviewTotal int, lastDoctor string, intervalDays int, now time.Time) map[string]interface{} {
	conformance, fixable, withFix := 0, 0, 0
	repairable := map[string]int{}
	for _, f := range findings {
		if f.Fix != nil {
			repairable[f.Check]++
			withFix++
		}
		if !conformanceChecks[f.Check] {
			continue
		}
		conformance++
		if f.Fix != nil {
			fixable++
		}
	}
	out := map[string]interface{}{
		"findings":         conformance,
		"fixable":          fixable,
		"repairable":       repairable,
		"lint_findings":    len(findings),
		"doctor_suggested": (len(findings)+reviewTotal) > 0 && doctorDue(lastDoctor, intervalDays, now),
	}
	// Names the one call, unless it would plan nothing; fixed text, no finding,
	// count or KB content.
	if withFix > held {
		out["repair"] = repairCallHint
		if held > 0 {
			out["repair"] = repairCallHint + repairHeldHint
		}
	}
	if lastDoctor != "" {
		out["last_doctor"] = lastDoctor
		if t, err := time.Parse("2006-01-02", lastDoctor); err == nil && intervalDays > 0 {
			out["next_doctor"] = t.AddDate(0, 0, intervalDays).Format("2006-01-02")
		}
	}
	return out
}

// conformanceCache caches the whole-KB lint findings and the last-doctor date
// keyed on the graph view generation (D294). The cached slice is the unfiltered
// output of lint.Run; per-caller visibility (D226) is applied on every read, so
// the cache never leaks a hidden concept.
type conformanceCache struct {
	mu sync.Mutex
	// flight runs one computation per key at a time: the Atlas asks for the
	// overview, the artifacts, the lint and the status together, and on a cold
	// cache each would otherwise run its own whole-KB lint.
	flight singleflight.Group

	// lint findings, cached on graph generation.
	gen      uint64
	stamp    string
	cached   bool // true once findings has been set (findings may be nil = no issues)
	findings []lint.Finding

	// lastDoctorDate, cached on the root log file's mtime+size.
	doctorDate string
	logMtime   int64
	logSize    int64

	// clock replaces time.Now for the lint history in tests.
	clock func() time.Time

	// lintCalls counts how many times lint.Run was actually called (for tests).
	lintCalls int

	// review work list (D298), cached on the same key as findings.
	reviewGen    uint64
	reviewStamp  string
	reviewCached bool
	review       []lint.ReviewItem

	// whole-KB read cost (D301), cached on the graph generation alone: it
	// reads nothing but concept files.
	readCostGen    uint64
	readCostCached bool
	readCost       kb.ReadCost

	// work view (D302), cached on the same key as findings.
	workGen    uint64
	workStamp  string
	workCached bool
	work       []lint.WorkEntry
}

// workEntries returns the whole-KB work view (D302), unfiltered, on the lint
// cache key: the open statuses come from map contracts, which the stamp
// covers. Visibility is the caller's (visibleWork).
func (cc *conformanceCache) workEntries(ctx requestContext, k *kb.KB) ([]lint.WorkEntry, error) {
	gen, err := k.GraphGeneration()
	if err != nil {
		return nil, err
	}
	// Age and staleness move with the calendar, not with the files: the day
	// is part of the key, so an idle KB does not serve yesterday's ages.
	day := lint.Now().UTC().Format("2006-01-02")
	stamp := lintStampOf(ctx, k) + "|" + day
	cc.mu.Lock()
	if cc.workCached && gen == cc.workGen && stamp == cc.workStamp {
		out := cc.work
		cc.mu.Unlock()
		return out, nil
	}
	cc.mu.Unlock()
	entries, err := lint.Work(k)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []lint.WorkEntry{}
	}
	if genAfter, gerr := k.GraphGeneration(); gerr == nil && genAfter == gen && lintInputsStamp(k)+"|"+day == stamp {
		cc.mu.Lock()
		cc.workGen, cc.workStamp, cc.work, cc.workCached = gen, stamp, entries, true
		cc.mu.Unlock()
	}
	return entries, nil
}

// readCostFor returns kb_status.read_cost for a caller. The whole-KB answer
// is cached on the graph generation; a narrowed caller's is computed on its
// visible graph every time, since percentiles over a filtered cache entry
// would still count the hidden concepts (D226).
func (cc *conformanceCache) readCostFor(k *kb.KB, include func(string) bool, whole bool) (kb.ReadCost, error) {
	if !whole {
		return k.ReadCost(include)
	}
	gen, err := k.GraphGeneration()
	if err != nil {
		return kb.ReadCost{}, err
	}
	cc.mu.Lock()
	if cc.readCostCached && cc.readCostGen == gen {
		out := cc.readCost
		cc.mu.Unlock()
		return out, nil
	}
	cc.mu.Unlock()
	rc, err := k.ReadCost(nil)
	if err != nil {
		return kb.ReadCost{}, err
	}
	if genAfter, gerr := k.GraphGeneration(); gerr == nil && genAfter == gen {
		cc.mu.Lock()
		cc.readCostGen, cc.readCost, cc.readCostCached = gen, rc, true
		cc.mu.Unlock()
	}
	return rc, nil
}

// reviewItems returns the whole-KB review work list (D298), unfiltered, on the
// same cache key as lintFindings: kb_status and kb_review share one
// computation per generation. Visibility is the caller's (lint.FilterReview).
func (cc *conformanceCache) reviewItems(ctx requestContext, k *kb.KB) ([]lint.ReviewItem, error) {
	gen, err := k.GraphGeneration()
	if err != nil {
		return nil, err
	}
	stamp := lintStampOf(ctx, k)
	cc.mu.Lock()
	if cc.reviewCached && gen == cc.reviewGen && stamp == cc.reviewStamp {
		out := cc.review
		cc.mu.Unlock()
		return out, nil
	}
	cc.mu.Unlock()
	v, err, _ := cc.flight.Do(fmt.Sprintf("review|%d|%s", gen, stamp), func() (interface{}, error) {
		return cc.computeReview(ctx, k, gen, stamp)
	})
	if err != nil {
		return nil, err
	}
	return v.([]lint.ReviewItem), nil
}

// computeReview is reviewItems' cache miss, run once per key (flight).
func (cc *conformanceCache) computeReview(ctx requestContext, k *kb.KB, gen uint64, stamp string) ([]lint.ReviewItem, error) {
	findings, err := cc.lintFindingsCtx(ctx, k)
	if err != nil {
		return nil, err
	}
	items, err := lint.Review(k, findings)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []lint.ReviewItem{}
	}
	if genAfter, gerr := k.GraphGeneration(); gerr == nil && genAfter == gen && lintInputsStamp(k) == stamp {
		cc.mu.Lock()
		cc.reviewGen, cc.reviewStamp, cc.review, cc.reviewCached = gen, stamp, items, true
		cc.mu.Unlock()
	}
	return items, nil
}

// lintFindings returns the whole-KB lint findings, reusing the cache while
// the KB's inputs are unchanged. The key is the graph generation plus a stamp
// of every non-concept input lint reads (map descriptors and indexes, assets,
// glossary.yaml, paths.yaml, hooks, templates): the graph cache tracks concept
// files only, so a map_update or an out-of-band contract edit would otherwise
// serve stale findings. The result is never nil, so callers can tell "cached,
// no findings" from "not computed".
func (cc *conformanceCache) lintFindings(k *kb.KB) ([]lint.Finding, error) {
	return cc.lintFindingsCtx(context.Background(), k)
}

// lintFindingsCtx is lintFindings reading the lint-inputs stamp through the
// request's memo (withLintStamp).
func (cc *conformanceCache) lintFindingsCtx(ctx requestContext, k *kb.KB) ([]lint.Finding, error) {
	gen, err := k.GraphGeneration()
	if err != nil {
		return nil, err
	}
	stamp := lintStampOf(ctx, k)
	cc.mu.Lock()
	if cc.cached && gen == cc.gen && stamp == cc.stamp {
		out := cc.findings
		cc.mu.Unlock()
		return out, nil
	}
	cc.mu.Unlock()
	v, err, _ := cc.flight.Do(fmt.Sprintf("lint|%d|%s", gen, stamp), func() (interface{}, error) {
		return cc.computeLint(k, gen, stamp)
	})
	if err != nil {
		return nil, err
	}
	return v.([]lint.Finding), nil
}

// computeLint is lintFindings' cache miss, run once per key (flight).
func (cc *conformanceCache) computeLint(k *kb.KB, gen uint64, stamp string) ([]lint.Finding, error) {
	findings, err := lint.Run(k, "", false)
	if err != nil {
		return nil, err
	}
	if findings == nil {
		findings = []lint.Finding{}
	}
	// A write that landed while lint ran would make these findings older
	// than the state the new key describes: return them, but cache only when
	// the inputs did not move underneath.
	genAfter, gerr := k.GraphGeneration()
	if gerr == nil && genAfter == gen && lintInputsStamp(k) == stamp {
		cc.mu.Lock()
		cc.gen, cc.stamp, cc.findings, cc.cached = gen, stamp, findings, true
		cc.lintCalls++
		cc.mu.Unlock()
		// D370: one sample a day of the whole-KB totals, taken where the
		// whole-KB lint is recomputed and cached; a finding that names another
		// KB is left out (newLintSample).
		now := time.Now()
		if cc.clock != nil {
			now = cc.clock()
		}
		_ = recordLintSample(k, newLintSample(k, findings, now), now)
	} else {
		cc.mu.Lock()
		cc.lintCalls++
		cc.mu.Unlock()
	}
	return findings, nil
}

// lintStampWalks counts the walks lintInputsStamp does (tests only: it is how
// a test proves a kb_status computes one stamp, not one per getter).
var lintStampWalks atomic.Int64

// lintStampMemo holds the lint-inputs stamp of one request, computed on first
// use. A request asks for it from the lint, review and work getters (kb_status
// asks three times), and each ask was a full walk of the KB root. It lives in
// the request's context and dies with it, so the next call sees any file that
// changed; the re-checks after a recomputation (computeLint, computeReview,
// workEntries) deliberately stay fresh walks.
type lintStampMemo struct {
	once  sync.Once
	k     *kb.KB
	stamp string
}

type lintStampKey struct{}

// withLintStamp returns ctx carrying a stamp memo for k.
func withLintStamp(ctx requestContext, k *kb.KB) requestContext {
	if m, _ := ctx.Value(lintStampKey{}).(*lintStampMemo); m != nil && m.k == k {
		return ctx
	}
	return context.WithValue(ctx, lintStampKey{}, &lintStampMemo{k: k})
}

// lintStampOf is the request's stamp when ctx carries a memo for k, a fresh
// walk otherwise.
func lintStampOf(ctx requestContext, k *kb.KB) string {
	if m, _ := ctx.Value(lintStampKey{}).(*lintStampMemo); m != nil && m.k == k {
		m.once.Do(func() { m.stamp = lintInputsStamp(k) })
		return m.stamp
	}
	return lintInputsStamp(k)
}

// lintInputsStamp fingerprints (path, size, mtime) of every regular file in
// the KB root that is not a concept body and not under .git. Concept bodies
// are covered by the graph generation; everything else lint reads is here.
// A stat walk, no reads.
func lintInputsStamp(k *kb.KB) string {
	root := filepath.Dir(k.DataRoot())
	lintStampWalks.Add(1)
	h := sha256.New()
	// artifact_unused ages with the clock: a finding can appear with no file
	// changing, so the UTC date is an input (D1043).
	fmt.Fprintf(h, "%s\n", time.Now().UTC().Format("2006-01-02"))
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// .cartographer holds local state the server rewrites as it serves:
			// the search index, the read and search-miss telemetry, the lint
			// history (D370), the usage reports and the repair log. Counting
			// them made every concept_read or search invalidate the whole-KB
			// lint (D736). It is never entered; the one input in it, usage.json
			// (artifact_unused reads it, D1043), is added after the walk.
			if d.Name() == ".git" || (d.Name() == ".cartographer" && filepath.Dir(path) == root) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		name := d.Name()
		if strings.HasSuffix(name, ".md") && name != "index.md" && name != "_map.md" && name != "_archive.md" && strings.HasPrefix(filepath.ToSlash(rel), "data/") {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if info, err := os.Lstat(filepath.Join(root, ".cartographer", "usage.json")); err == nil && info.Mode().IsRegular() {
		if checkLocalStatePath(filepath.Join(root, ".cartographer", "usage.json")) == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\n", ".cartographer/usage.json", info.Size(), info.ModTime().UnixNano())
		}
	}
	// value_case_variant says when an access rule selects by a type, and the
	// rules reload without any file of the KB changing.
	if k.RoleTypes != nil {
		fmt.Fprintf(h, "%q\n", k.RoleTypes())
	}
	// The other KBs' pages and links this KB's findings depend on (crossStamp).
	if cs := crossStamp(k); cs != "" {
		fmt.Fprintf(h, "%s\n", cs)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// doctorDate returns the cached last-doctor date, re-reading the log only when
// the file's mtime or size has changed.
func (cc *conformanceCache) cachedDoctorDate(k *kb.KB) string {
	logPath := filepath.Join(k.DataRoot(), "log.md")
	info, err := os.Stat(logPath)
	if err != nil {
		return lastDoctorDate(k)
	}
	mtime := info.ModTime().UnixNano()
	size := info.Size()
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if mtime == cc.logMtime && size == cc.logSize {
		return cc.doctorDate
	}
	cc.mu.Unlock()
	date := lastDoctorDate(k)
	cc.mu.Lock()
	cc.doctorDate = date
	cc.logMtime = mtime
	cc.logSize = size
	return date
}

// LintCalls returns how many times lint.Run was invoked (for tests).
func (cc *conformanceCache) LintCalls() int {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.lintCalls
}
