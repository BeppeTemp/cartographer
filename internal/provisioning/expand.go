package provisioning

import (
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

// The placeholder syntax — the regex, the escape rule and the metasyntax
// exemption — lives in internal/okf (D262): it is concept syntax, and the
// server lists the keys a KB's concepts cite from the same parser the client
// expands with, so the two can never disagree about what counts as a key.

// expansionTracker accumulates state across one whole Apply invocation:
// every warning raised while expanding placeholders (surfaced once, at the
// end, in AppliedResult.Warnings), every placeholder key resolved along the
// way, key -> local path — the source data for the "Local paths" table
// applyInstructionsGroup appends to the instructions block (D75 WP4) — and
// every key that could not be resolved, key -> reason (D262).
//
// It holds one repoindex.Resolver for the whole Apply, so however many
// {{repo:…}} keys miss, the search roots are walked at most once (D262).
type expansionTracker struct {
	warnings   []string
	resolved   map[string]string // e.g. "repo:cartographer" -> "/home/x/repos/cartographer"
	unresolved map[string]string // e.g. "path:assets" -> "no \"assets\" entry under paths: …"
	// invalid holds the cited keys outside okf.ValidPlaceholderKey: never
	// resolved (a `|`, a backtick or a newline would break the Local paths
	// table row), left verbatim in the page and warned about once.
	invalid  map[string]bool
	resolver *repoindex.Resolver
	// decls are the bound KBs' declared keys (D263), "kind:key" -> the
	// winning declaration: the remote a repo key is looked up by, and the
	// default used when nothing else resolves the key.
	decls map[string]contract.PathDecl
	// scopedResolved and scopedUnresolved memoize resolveFor, keyed "scope\x00kind:key".
	scopedResolved   map[string]string
	scopedUnresolved map[string]string
}

func newExpansionTracker() *expansionTracker {
	return &expansionTracker{resolved: map[string]string{}, unresolved: map[string]string{}}
}

// resolve answers one placeholder, memoized for the whole Apply: a key seen
// twice is looked up once, and an unresolved key is recorded once — the
// failure is reported as one aggregated line per sync, not one per
// occurrence (D262).
func (t *expansionTracker) resolve(kind, key string, opts ApplyOptions) (string, bool) {
	id := kind + ":" + key
	if p, ok := t.resolved[id]; ok {
		return p, true
	}
	if _, ok := t.unresolved[id]; ok {
		return "", false
	}
	if t.invalid[id] {
		return "", false
	}
	if !okf.ValidPlaceholderKey(key) {
		if t.invalid == nil {
			t.invalid = map[string]bool{}
		}
		t.invalid[id] = true
		t.warnings = append(t.warnings, fmt.Sprintf("placeholder key %q is %s: left unresolved", id, okf.InvalidPlaceholderKeyReason()))
		return "", false
	}
	decl, declared := t.decls[id]
	resolved, err := t.lookup(kind, key, decl, declared, opts)
	if err != nil {
		t.unresolved[id] = err.Error()
		return "", false
	}
	t.resolved[id] = resolved
	return resolved, true
}

// lookup is the one resolution of a valid key, whichever declaration feeds it.
// The order is fixed (D263): the operator's `paths:` entry, then — for a
// repo — the repo index (by the declared remote when there is one), then the
// KB's declared default, used only if it exists here. A default never
// overrides an explicit mapping, and a default that does not exist is an
// unresolved key, not a wrong path.
func (t *expansionTracker) lookup(kind, key string, decl contract.PathDecl, declared bool, opts ApplyOptions) (string, error) {
	switch kind {
	case "repo":
		if t.resolver == nil {
			t.resolver = repoindex.NewResolver(opts.Paths, opts.SearchRoots, repoindex.DefaultDepth)
		}
		resolved, warnings, err := ResolveDeclaredRepo(t.resolver, key, decl, declared)
		t.warnings = append(t.warnings, warnings...)
		return resolved, err
	case "path":
		return ResolveDeclaredPath(opts.Paths, key, decl, declared)
	}
	return "", fmt.Errorf("unknown placeholder kind %q", kind)
}

// resolveFor is resolve for a placeholder of an artifact that waits for an
// approval (scope is its source KB, "" for a plugin): the operator's `paths:`
// entry still wins and stays global, but a declaration (default, remote) is
// read only from the registry of scope itself, never from another bound KB's,
// so what an approval covers cannot be steered from outside the KB it was
// approved from. Memoized per scope for the whole Apply; an unresolved key is
// not recorded in the global tables (they describe the KBs' shared view) and
// is returned with its reason.
func (t *expansionTracker) resolveFor(scope, kind, key string, opts ApplyOptions) (string, bool) {
	id := kind + ":" + key
	memo := scope + "\x00" + id
	if p, ok := t.scopedResolved[memo]; ok {
		return p, true
	}
	if _, ok := t.scopedUnresolved[memo]; ok {
		return "", false
	}
	if !okf.ValidPlaceholderKey(key) {
		return "", false
	}
	var decl contract.PathDecl
	var declared bool
	if scope != "" {
		decl, declared = opts.PathRegistries[scope].ByID()[id]
	}
	resolved, err := t.lookup(kind, key, decl, declared, opts)
	if t.scopedResolved == nil {
		t.scopedResolved, t.scopedUnresolved = map[string]string{}, map[string]string{}
	}
	if err != nil {
		t.scopedUnresolved[memo] = err.Error()
		if _, shared := t.resolved[id]; shared {
			t.warnings = append(t.warnings, fmt.Sprintf(
				"placeholder %s in an artifact that waits for approval%s is left unresolved: only %s's own paths.yaml declares it for such an artifact, and the operator's `paths:` entry is the other source (%v)",
				id, scopeLabel(scope), scopeOwner(scope), err))
		}
		return "", false
	}
	t.scopedResolved[memo] = resolved
	return resolved, true
}

// ResolveDeclaredPath is the one resolution of a `{{path:<key>}}`: the
// operator's `paths:` entry, then the KB's declared default when it exists on
// this machine. The placeholder expansion and `cartographer resolve` both call
// it, so the command answers what `sync` resolved.
func ResolveDeclaredPath(paths map[string]string, key string, decl contract.PathDecl, declared bool) (string, error) {
	if p, ok := paths[key]; ok {
		return expandHomePath(p), nil
	}
	if declared && decl.Default != "" {
		if p, ok := registryDefaultPath(decl.Default); ok && pathExists(p) {
			return p, nil
		}
		return "", fmt.Errorf("no %q entry under paths: (.cartographer.yaml), and the KB's declared default %s does not exist on this machine", key, client.Escape(decl.Default))
	}
	return "", fmt.Errorf("no %q entry under paths: (.cartographer.yaml)", key)
}

// ResolveDeclaredRepo is the one resolution of a `{{repo:<key>}}`: the
// resolver (the operator's `paths:` entry, then the repo index by the declared
// remote when there is one), then — when the KB declares one and the resolver
// found nothing — the declared default, used only if it is a git clone here.
// The placeholder expansion and the derived workspace bindings (D1019) both
// call it, so a repository binds exactly where its placeholder points.
func ResolveDeclaredRepo(r *repoindex.Resolver, key string, decl contract.PathDecl, declared bool) (string, []string, error) {
	resolved, warnings, err := r.ResolveDeclared(key, decl.Remote)
	if err != nil && declared && decl.Default != "" {
		if p, ok := registryDefaultPath(decl.Default); ok && repoindex.IsLiveClone(p) {
			return p, warnings, nil
		}
		err = fmt.Errorf("%w; the KB's declared default %s is not a git clone on this machine", err, client.Escape(decl.Default))
	}
	return resolved, warnings, err
}

// preResolve resolves every listed "kind:key" before any artifact is
// expanded (D262), so the "Local paths" table covers every key the KB cites —
// a concept-only key included — not just the ones inside the artifacts this
// particular Apply happened to rewrite. Metasyntax and malformed ids are
// skipped, exactly as the expander skips them.
func (t *expansionTracker) preResolve(ids []string, opts ApplyOptions) {
	for _, id := range ids {
		kind, key, ok := okf.SplitPlaceholderID(id)
		if !ok || okf.IsPlaceholderMetasyntax(key) {
			continue
		}
		t.resolve(kind, key, opts)
	}
}

// pathExists is the "only if it exists" of a declared default (D263): the
// stat that follows symlinks, since a path the operator reaches through a
// link is still where things are.
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// resolveDeclared offers every declared key no artifact or concept cites
// (D263): one that resolves joins the "Local paths" table — an agent about
// to write learns the key exists — while one that does not is dropped
// silently, since nothing cites it and there is nothing to fix. declaredBy
// gives such a key its KBs in sources.
func (t *expansionTracker) resolveDeclared(sources map[string][]string, declaredBy map[string][]string, opts ApplyOptions) {
	ids := make([]string, 0, len(t.decls))
	for id := range t.decls {
		if _, cited := sources[id]; !cited {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		kind, key, ok := okf.SplitPlaceholderID(id)
		if !ok {
			continue
		}
		warnings := len(t.warnings)
		if _, ok := t.resolve(kind, key, opts); ok {
			sources[id] = append([]string(nil), declaredBy[id]...)
			continue
		}
		delete(t.unresolved, id)
		// A scan warning is still worth reporting; a lookup of an uncited
		// key is not, so only what the resolver said about roots is kept.
		t.warnings = t.warnings[:warnings]
	}
}

// placeholderSources returns every placeholder this Apply must resolve, as
// "kind:key" -> the KBs citing it: the keys the server listed for the bound
// KBs (ApplyOptions.Placeholders, which covers concept bodies) plus the ones
// found in the authorized artifacts of m itself. The second half is what
// makes the table independent of which artifacts this Apply rewrites — and
// what keeps it complete against an older server that lists nothing. A
// bundled artifact contributes the key with no KB attached.
func placeholderSources(m contract.Manifest, opts ApplyOptions) map[string][]string {
	out := make(map[string][]string, len(opts.Placeholders))
	add := func(id, kb string) {
		kbs, seen := out[id]
		if !seen {
			out[id] = nil
		}
		if kb == "" {
			return
		}
		for _, k := range kbs {
			if k == kb {
				return
			}
		}
		out[id] = append(kbs, kb)
	}
	for id, kbs := range opts.Placeholders {
		add(id, "")
		for _, kb := range kbs {
			add(id, kb)
		}
	}
	for _, a := range m.Artifacts {
		if !artifactAuthorized(a, opts) {
			continue
		}
		kb := ""
		if strings.HasPrefix(a.Source, "kb:") {
			kb = strings.TrimPrefix(a.Source, "kb:")
		}
		for _, f := range a.Files {
			for _, id := range okf.Placeholders(string(f.Content)) {
				add(id, kb)
			}
		}
	}
	for id := range out {
		sort.Strings(out[id])
	}
	return out
}

// expandPlaceholders replaces every {{repo:<key>}}/{{path:<name>}}
// occurrence in content with its locally resolved path. A no-op (content
// returned unchanged) unless opts.ExpandPlaceholders is set — see
// ApplyOptions.ExpandPlaceholders: internal/mcpserver never sets it, so the
// MCP server never expands anything, only client-side callers do. An
// unresolved placeholder is left verbatim in the output and recorded on
// tracker — it never blocks materialization (D75 WP3).
func expandPlaceholders(content []byte, opts ApplyOptions, tracker *expansionTracker) []byte {
	return expandPlaceholdersAs(content, opts, tracker, true, nil)
}

// expandInstructionsText is expandPlaceholders for the text of an instructions
// block. With opts.WithholdLocalPaths the block goes into a file git tracks, so
// no placeholder is resolved: it stays as the KB wrote it, and the paragraph
// the block ends with tells the agent how to resolve it on this machine. An
// escaped placeholder is still unescaped and the documentation metasyntax is
// still verbatim, exactly as when it is resolved (#1897).
func expandInstructionsText(content []byte, opts ApplyOptions, tracker *expansionTracker) []byte {
	return expandPlaceholdersAs(content, opts, tracker, !opts.WithholdLocalPaths, nil)
}

// expandPlaceholdersAs is the shared walk: resolve says whether a placeholder
// that is neither escaped nor metasyntax is looked up (and recorded on tracker)
// or left verbatim.
func expandPlaceholdersAs(content []byte, opts ApplyOptions, tracker *expansionTracker, resolve bool, scope *string) []byte {
	if !opts.ExpandPlaceholders || !okf.PlaceholderRe.Match(content) {
		return content
	}

	return okf.PlaceholderRe.ReplaceAllFunc(content, func(match []byte) []byte {
		p, _ := okf.ParsePlaceholder(match)

		// {{\repo:...}} is the authoritative way to write the syntax down: the
		// backslash is removed and nothing is resolved. Chosen over doubling the
		// braces, which is unreadable in a document that is *about* the syntax,
		// and over an HTML-comment wrapper, since skills are also read as plain
		// markdown (D162).
		if p.Escaped {
			return []byte(strings.Replace(string(match), "{{\\", "{{", 1))
		}
		// Documentation metasyntax: verbatim and silent. Before this, describing
		// the generic form inside a skill produced eleven warnings per sync, which
		// trains people to ignore warnings.
		if okf.IsPlaceholderMetasyntax(p.Key) {
			return match
		}
		if !resolve {
			return match
		}

		var resolved string
		var ok bool
		if scope != nil {
			resolved, ok = tracker.resolveFor(*scope, p.Kind, p.Key, opts)
		} else {
			resolved, ok = tracker.resolve(p.Kind, p.Key, opts)
		}
		if !ok {
			return match
		}
		return []byte(resolved)
	})
}

// expandHomePath expands a leading "~" (alone, or followed by either separator)
// to the user's home directory. It is repoindex.ExpandHome, not a copy of it:
// the two were near-duplicates that had already drifted — this one accepted only
// "~/" — and a `paths:` entry must mean the same thing whether it is read here or
// when a {{repo:…}} placeholder is resolved. This package already imports
// repoindex, so sharing costs no new dependency edge.
func expandHomePath(p string) string { return repoindex.ExpandHome(p) }

// placeholderParagraph is appended to the instructions block by every
// client-side sync, whether or not anything was resolved (D262): before it,
// the explanation only appeared beside a non-empty table, so on a machine
// where nothing had ever resolved the agent was never told the mechanism
// existed and guessed paths instead. It is appended AFTER expansion and must
// stay that way: the placeholders it spells out are metasyntax anyway, but
// the paragraph is Cartographer's text, not the KB's, and nothing in it is
// meant to be resolved.
const placeholderParagraph = "### Local paths\n\n" +
	"Concepts and artifacts may cite local paths as `{{repo:<key>}}` or `{{path:<name>}}` placeholders. " +
	"The server never expands them: only this machine knows where things are. " +
	"The ones resolved here are listed in the table below, when there are any. " +
	"For any other, run `cartographer resolve <kind>:<key>` (e.g. `cartographer resolve repo:name`); " +
	"if that fails, ask the user where that folder is (never guess), run " +
	"`cartographer paths set <kind>:<key> <path>` and `cartographer sync`. " +
	// D263: the KB declares its vocabulary; a key coined in one page is one
	// more manual mapping on every machine.
	"When writing to a KB, cite only the keys declared in its `paths.yaml` (read it with `artifact_read`), " +
	"and declare a new key there in the same change that first cites it."

// pathsTableRows is what the "Local paths" table of this Apply is built from:
// everything resolved, or nothing when opts.WithholdLocalPaths keeps the
// machine's absolute paths out of a tracked file (#1897). Apply and the status
// diff both go through it, so the hash they compare is built from the same rows.
func pathsTableRows(opts ApplyOptions, tracker *expansionTracker) map[string]string {
	if opts.WithholdLocalPaths {
		return nil
	}
	return tracker.resolved
}

// buildPathsSection renders the placeholder part of the instructions block:
// the fixed paragraph, then the "Local paths" table when anything resolved.
func buildPathsSection(resolved map[string]string) string {
	if table := buildPathsTable(resolved); table != "" {
		return placeholderParagraph + "\n\n" + table
	}
	return placeholderParagraph
}

// overrideHashPart is the folder's override line as the tail of the hashed
// section: nothing without a line, so a block that has none keeps the hash it
// had before the line existed.
func overrideHashPart(line string) string {
	if line == "" {
		return ""
	}
	return "\x00override\x00" + line
}

// pathsSectionHash is what the lock records of the rendered section (D262),
// so a table that changed with no artifact change — a concept started citing
// a key, a `paths:` entry was added — still rewrites the block. Its input is
// the client-owned tail of the block: the shared operational section (D1182),
// a NUL, then the placeholder section.
func pathsSectionHash(section string) string {
	sum := sha256.Sum256([]byte("cartographer:paths-section:v1\x00" + section))
	return fmt.Sprintf("%x", sum[:])
}

// buildPathsTable renders the "Local paths" table rows for every resolved
// {{repo:<key>}}/{{path:<name>}} placeholder (D75 WP4): every agent reading
// the instructions block gets a live placeholder -> local path map. The
// pointer to `cartographer resolve` lives in placeholderParagraph, which is
// written even when this is empty. Returns "" when resolved is empty.
func buildPathsTable(resolved map[string]string) string {
	if len(resolved) == 0 {
		return ""
	}

	keys := make([]string, 0, len(resolved))
	for k := range resolved {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("| Placeholder | Local path |\n")
	b.WriteString("|---|---|\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "| `{{%s}}` | `%s` |\n", k, resolved[k])
	}
	return strings.TrimRight(b.String(), "\n")
}

// UnresolvedPlaceholdersWarning renders what a sync prints for the
// placeholders it could not resolve (D262, D282); "" when there is none.
// unresolved is key -> reason, already without the keys the operator marked
// absent (`paths ignore`); fresh names the keys that were not unresolved at
// the previous sync. The first line is always the one-line summary; only the
// fresh keys get detail after it, and a reason they share — the repo-index
// search roots, which differ between two keys only by the key's own name — is
// printed once. Callers aggregate across providers first: the same key
// missing for three providers is one problem.
func UnresolvedPlaceholdersWarning(unresolved map[string]string, fresh map[string]bool) string {
	return UnresolvedPlaceholdersWarningMCP(unresolved, fresh, nil, nil)
}

// UnresolvedPlaceholdersWarningMCP is UnresolvedPlaceholdersWarning for a sync
// where mcpOnly names the keys only skipped MCP descriptors cite: those are not
// left verbatim anywhere, so the summary does not say they are. decls holds the
// paths.yaml declarations of the keys (may be nil), for the question of each
// fresh one.
func UnresolvedPlaceholdersWarningMCP(unresolved map[string]string, fresh map[string]bool, mcpOnly map[string]bool, decls map[string]contract.PathDecl) string {
	if len(unresolved) == 0 {
		return ""
	}
	verbatim := 0
	for id := range unresolved {
		if !mcpOnly[id] {
			verbatim++
		}
	}
	var b strings.Builder
	switch {
	case verbatim == len(unresolved):
		fmt.Fprintf(&b, "%d placeholder(s) not resolved on this machine (left verbatim): cartographer paths list shows each with the command that fixes it", len(unresolved))
	case verbatim == 0:
		fmt.Fprintf(&b, "%d placeholder(s) not resolved on this machine (cited only by skipped MCP descriptors): cartographer paths list shows each with the command that fixes it", len(unresolved))
	default:
		fmt.Fprintf(&b, "%d placeholder(s) not resolved on this machine (%d left verbatim, %d cited only by skipped MCP descriptors): cartographer paths list shows each with the command that fixes it", len(unresolved), verbatim, len(unresolved)-verbatim)
	}

	var ids []string
	for id := range unresolved {
		if fresh[id] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return b.String()
	}
	sort.Strings(ids)

	// Group by the reason with the key's own quoted name factored out.
	var order []string
	groups := map[string][]string{}
	for _, id := range ids {
		reason := unresolved[id]
		if _, key, ok := okf.SplitPlaceholderID(id); ok && key != "" {
			reason = strings.ReplaceAll(reason, strconv.Quote(key), `"<key>"`)
		}
		if _, seen := groups[reason]; !seen {
			order = append(order, reason)
		}
		groups[reason] = append(groups[reason], id)
	}
	fmt.Fprintf(&b, "\n  new since the last sync (%d):", len(ids))
	for _, reason := range order {
		for _, id := range groups[reason] {
			writeKeyAdvice(&b, id, decls[id].Description)
		}
		// Escaped only here: the grouping above matches the raw quoted key, and the
		// escapeText of the caller keeps line breaks.
		fmt.Fprintf(&b, "\n    because: %s", client.Escape(reason))
	}
	// One ignore line per key, or one for them all when there are many.
	ignore := []string{"<key>"}
	if len(ids) <= 3 {
		ignore = nil
		for _, id := range ids {
			if _, ok := okf.PathsSetCommand(id); !ok {
				id = "<key>"
			}
			if !slices.Contains(ignore, id) {
				ignore = append(ignore, id)
			}
		}
	}
	for _, id := range ignore {
		fmt.Fprintf(&b, "\n  if it never exists here: cartographer paths ignore %s", id)
	}
	return b.String()
}

// writeKeyAdvice is the detail of one fresh key: its question and its command.
// A key outside the grammar gets neither: no answer could be recorded for it.
func writeKeyAdvice(b *strings.Builder, id, description string) {
	fmt.Fprintf(b, "\n    %s", okf.ShownPlaceholderID(id))
	if _, key, ok := okf.SplitPlaceholderID(id); !ok || !okf.ValidPlaceholderKey(key) {
		return
	}
	fmt.Fprintf(b, "\n      %s", okf.PathsQuestion(id, description))
	if cmd, ok := okf.PathsSetCommand(id); ok {
		fmt.Fprintf(b, "\n      run: %s", cmd)
	} else {
		b.WriteString("\n      run: cartographer paths set with this key and the folder")
	}
	b.WriteString("\n      then: cartographer sync")
}

func scopeLabel(scope string) string {
	if scope == "" {
		return ""
	}
	return " of KB " + strconv.Quote(scope)
}

func scopeOwner(scope string) string {
	if scope == "" {
		return "the plugin's own mapping"
	}
	return "KB " + strconv.Quote(scope)
}
