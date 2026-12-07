package kb

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// The link graph as a stat-validated in-memory cache (D241).
//
// D108's guarantee — the graph always follows the files — is kept by
// validation, not by notification: every full graph access enumerates the
// concept files, stats them (the walk's DirEntry.Info is an lstat) and
// re-reads only the files whose signature changed. Nothing is persisted and
// nothing depends on a write path remembering to invalidate: an edit made by
// a handler, a git pull or an operator's editor is seen the same way.
//
// What is cached per file is what the graph readers need — links, the lines
// that wrote them (D317), the asset probes that decided them, the content
// hash and the frontmatter facets (ConceptFacets, the provenance list among
// them: a handful of short strings per page, within D241's budget) — never the
// body, so memory stays proportional to the link count.

// racyWindow is how close to its observation a modification time may be
// before the signature stops being trusted. A file rewritten within the same
// timestamp tick, keeping its size, has an unchanged signature; git calls
// such a file "racily clean" and re-reads it. Two seconds covers FAT's
// granularity, the coarsest a KB is likely to sit on. A variable only so a
// test can reach the reuse path for a file it cannot backdate (a symlink).
var racyWindow = 2 * time.Second

// conceptFile is one file the concept walk emits, before it is read.
type conceptFile struct {
	id  okf.ConceptID
	rel string // KB-relative path, as ReadRaw takes it
	// entry is the walk's directory entry: Info() is an lstat, Type() tells a
	// symlink apart.
	entry fs.DirEntry
}

// walkVisibleDirs walks root and calls visit for every entry outside a hidden
// directory (a name starting with "."), as ListArchives, ListExpanded and
// ListAssets already do: data/.trash/old.md is not a concept. A subdirectory
// that cannot be read is skipped with one stderr line, so a single bad
// directory does not fail the graph, search, lint or the index regeneration
// that follows every write; only the root's own error is returned.
func walkVisibleDirs(root string, visit func(p string, d fs.DirEntry)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root || d == nil || !d.IsDir() {
				return err
			}
			fmt.Fprintf(os.Stderr, "cartographer: skipping unreadable directory %s: %v\n", p, err)
			return filepath.SkipDir
		}
		if p != root && d.IsDir() && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		visit(p, d)
		return nil
	})
}

// conceptFiles enumerates exactly the files walkConceptPaths emits, in its
// order, without reading them. It is the one place the walk's rules live:
// data/ plus services/, only map/concept/index.md among index files (as
// map/concept), reserved names skipped. A symlinked file is not a concept
// (D1025): concept paths never follow links, and lint's symlinked_path tells
// the operator why it is missing.
func (kb *KB) conceptFiles() ([]conceptFile, error) {
	var files []conceptFile
	dataRoot, err := kb.ResolvePath(".")
	if err != nil {
		return nil, err
	}
	err = walkVisibleDirs(dataRoot, func(p string, d fs.DirEntry) {
		if !d.IsDir() && d.Type()&fs.ModeSymlink == 0 && strings.HasSuffix(p, ".md") {
			rel, _ := filepath.Rel(kb.DataRoot(), p)
			files = append(files, conceptFile{rel: filepath.ToSlash(rel), entry: d})
		}
	})
	if err != nil {
		return nil, err
	}
	servicesDir := filepath.Join(kb.Root, "services")
	if _, statErr := os.Stat(servicesDir); !os.IsNotExist(statErr) {
		err = walkVisibleDirs(servicesDir, func(p string, d fs.DirEntry) {
			if !d.IsDir() && d.Type()&fs.ModeSymlink == 0 && strings.HasSuffix(p, ".md") {
				rel, _ := filepath.Rel(kb.Root, p)
				files = append(files, conceptFile{rel: filepath.ToSlash(rel), entry: d})
			}
		})
		if err != nil {
			return nil, err
		}
	}

	out := files[:0]
	for _, f := range files {
		base := path.Base(f.rel)
		if base == "index.md" {
			dir := path.Dir(f.rel)
			if dir == "." || len(strings.Split(dir, "/")) != 2 {
				// Root index.md and map-level index.md ("map/index.md")
				// stay reserved/excluded — only an expanded concept's
				// index.md ("map/concept/index.md") is emitted.
				continue
			}
			f.id = okf.ConceptID(dir)
			out = append(out, f)
			continue
		}
		if okf.IsReserved(base) {
			continue
		}
		f.id = okf.ConceptID(strings.TrimSuffix(f.rel, ".md"))
		out = append(out, f)
	}
	return out, nil
}

// ConceptIDOfPath maps a KB-root-relative file path (as git reports it) to the
// concept ID conceptFiles would emit for it, applying the same rules: only
// .md files under data/ or services/, a reserved name is never a concept, and
// only a two-segment index.md (an expanded concept) is one (D350). It does not
// touch the disk, so a deleted file maps too.
func ConceptIDOfPath(rel string) (okf.ConceptID, bool) {
	rel = filepath.ToSlash(rel)
	if !strings.HasSuffix(rel, ".md") {
		return "", false
	}
	switch {
	case strings.HasPrefix(rel, "data/"):
		rel = strings.TrimPrefix(rel, "data/")
	case strings.HasPrefix(rel, "services/"):
	default:
		return "", false
	}
	segs := strings.Split(rel, "/")
	for _, seg := range segs[:len(segs)-1] { // directories only, as walkVisibleDirs
		if strings.HasPrefix(seg, ".") {
			return "", false // a hidden directory holds no concepts (walkVisibleDirs)
		}
	}
	base := path.Base(rel)
	if base == "index.md" {
		dir := path.Dir(rel)
		if dir == "." || len(strings.Split(dir, "/")) != 2 {
			return "", false
		}
		return okf.ConceptID(dir), true
	}
	if okf.IsReserved(base) {
		return "", false
	}
	return okf.ConceptID(strings.TrimSuffix(rel, ".md")), true
}

// fileSig is what a file's cache entry is validated against. The mode is
// part of it because a chmod changes neither size nor mtime, yet decides
// whether the uncached walk can read the file at all.
type fileSig struct {
	size    int64
	modTime int64 // nanoseconds
	mode    fs.FileMode
}

// ConceptFacets are the frontmatter fields graph readers and the policy use.
type ConceptFacets struct {
	// Exists is false for an id no file holds (or one that cannot be read).
	Exists bool
	// HasFrontmatter and Parsed say whether a frontmatter block was found and
	// whether it parsed; the string facets are empty unless Parsed.
	HasFrontmatter bool
	Parsed         bool
	Type           string
	Title          string
	Status         string
	SupersededBy   string
	// Provenance are the entries of the `provenance` frontmatter list
	// (ProvenanceEntries): what lets a move find the pages that cite a moved
	// Source without reading every file (#1510).
	Provenance []string
	// Placeholders are the {{repo:…}}/{{path:…}} keys the body cites, plus
	// those of a Source's frontmatter `locator` (D278), as sorted, unique
	// "kind:key" strings (okf.Placeholders: escaped ones and metasyntax
	// excluded). Cached with the rest of the entry, so sync_pull lists a KB's
	// keys without re-reading a file (D262). The body's are independent of
	// whether the frontmatter parsed: a body cites what it cites.
	Placeholders []string
	// Bytes is the concept file's size (D301), from the stat ConceptFacets
	// validates with: what reading it costs. The cache keeps the size in
	// each entry's signature, not here.
	Bytes int64
}

func facetsOf(content string) ConceptFacets {
	fmRaw, body, hasFM := okf.SplitFrontmatter(content)
	f := ConceptFacets{Exists: true, HasFrontmatter: hasFM, Placeholders: okf.Placeholders(body)}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return f
	}
	f.Parsed = true
	f.Type = fm.Type()
	if v, ok := fm.Get("title"); ok {
		f.Title, _ = v.(string)
	}
	if v, ok := fm.Get("status"); ok {
		f.Status, _ = v.(string)
	}
	if v, ok := fm.Get("superseded_by"); ok {
		f.SupersededBy, _ = v.(string)
	}
	f.Provenance = ProvenanceEntries(fm)
	if v, ok := fm.Get("locator"); ok {
		if loc, _ := v.(string); loc != "" {
			f.Placeholders = okf.Placeholders(loc + "\n" + body)
		}
	}
	return f
}

// graphEntry is the parse result of one physical file.
type graphEntry struct {
	id       okf.ConceptID
	rel      string
	sig      fileSig
	observed time.Time
	// links is ExtractLinks' result, in its order.
	links []okf.ConceptID
	// linkLines are, per link target, the normalised lines that link it
	// (linkLinesOf): what weighs a template's boilerplate edges (D317). Only
	// lines carrying a link are kept, so memory stays proportional to links.
	linkLines map[okf.ConceptID][]string
	// probes are the asset-resolver answers that decided links: an href is a
	// concept link or an asset citation depending on whether a file exists,
	// so a new or deleted asset changes the links without touching this file.
	probes map[string]bool
	hash   string
	facets ConceptFacets
	// cross is ExtractCrossLinks' result: kept beside links, never in the
	// in-KB adjacency (a cross edge must not reach PageRank or graph_context).
	cross []CrossLink
	// textRefs is ExtractTextRefs' result: a cross state of the cached lint and
	// of the cached bodies, never an edge.
	textRefs []TextRef
}

// trusted reports whether e may be reused for a file now signed sig.
func (e *graphEntry) trusted(sig fileSig) bool {
	return e.sig == sig && time.Unix(0, e.sig.modTime).Before(e.observed.Add(-racyWindow))
}

// graphView is an immutable derived view: published once, never mutated, so
// readers traverse it without holding the cache lock.
type graphView struct {
	generation uint64
	// entries are the emitted files in walk order: GraphSnapshot replays them
	// exactly as it replayed the walk.
	entries []*graphEntry
	adj     linkAdjacency
	exists  map[okf.ConceptID]struct{}
	// facets per id; when two files emit one id, the later in walk order
	// wins, as GraphSnapshot's replay does.
	facets map[okf.ConceptID]ConceptFacets
	// bytes is each id's file size from its stat signature (D301): what a
	// read of the concept costs, known without reading it.
	bytes map[okf.ConceptID]int64
	// linkLines merges every entry's linkLines per id, as adj merges links.
	linkLines map[okf.ConceptID]map[okf.ConceptID][]string
	// cross is each id's cross-KB links; when two files emit one id the later
	// in walk order wins, as facets does. crossByTarget indexes them by target:
	// name as written, target id, source ids (crosslink_resolve.go).
	cross         map[okf.ConceptID][]CrossLink
	crossByTarget map[string]map[okf.ConceptID][]okf.ConceptID
	// textRefs is each id's text references, merged like cross.
	textRefs map[okf.ConceptID][]TextRef
	// whole memoises the projection of the whole view (linkGraphOf, include nil).
	whole     *LinkGraph
	wholeOnce sync.Once
}

type graphCache struct {
	entries map[string]*graphEntry // by rel
	// facetOnly holds single-file facet lookups (ConceptFacets). Kept apart
	// from entries: refreshing a full entry outside a validation would leave
	// the published view stale while the next validation saw nothing to do.
	facetOnly map[string]*graphEntry
	view      *graphView
	// stale is true while the last validation could not list the concept
	// files: view is then an older snapshot, possibly naming concepts that
	// are gone.
	stale bool
	// validatedAt is when the last full validation ended successfully: what
	// GraphGenerationWithin trusts instead of walking again.
	validatedAt time.Time
	stats       graphCacheStats
	// reported is, per id, the content hash ConceptChanges last reported
	// (D245). nil until the first call or a seed.
	reported map[okf.ConceptID]string
}

// graphCacheStats counts the work of the last full validation and the facet
// lookups, for tests that assert a warm read parses nothing.
type graphCacheStats struct {
	validations int
	parsed      int
	reused      int
	facetReads  int
	// facetLookups counts every ConceptFacets call that reached the cache,
	// trusted hit or not, so a test can assert a hot path does not call it
	// once per candidate.
	facetLookups int
	// reads counts every file read the cache makes, over its lifetime.
	reads int
}

// GraphValidations reports how many full validations of the link-graph cache
// this KB has run. It exists so tests outside this package can assert that a
// reader validates once per call rather than once per concept (D241).
func (kb *KB) GraphValidations() int {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if kb.graph == nil {
		return 0
	}
	return kb.graph.stats.validations
}

// GraphFacetLookups reports how many ConceptFacets calls reached the cache: a
// test asserts that a read path answers from the view it already holds instead
// of asking per concept (an Lstat plus the graph lock each).
func (kb *KB) GraphFacetLookups() int {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if kb.graph == nil {
		return 0
	}
	return kb.graph.stats.facetLookups
}

// GraphFileReads reports how many concept files the link-graph cache has read
// over its lifetime: validations, facet lookups and change notifications. It
// exists so tests outside this package can assert that a warm read touches no
// file (D241, D245).
func (kb *KB) GraphFileReads() int {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if kb.graph == nil {
		return 0
	}
	return kb.graph.stats.reads
}

// GraphGeneration returns the current graph view generation: a monotonically
// increasing counter that bumps whenever a file add, remove or content change
// is detected during validation. Callers outside the package use it to key
// caches that depend on the set of concepts (D294). The call itself runs a
// validation, so an out-of-band edit invalidates as expected.
func (kb *KB) GraphGeneration() (uint64, error) {
	v, err := kb.graphView()
	if err != nil {
		return 0, err
	}
	return v.generation, nil
}

// GraphGenerationWithin is GraphGeneration for a poller: when some reader
// validated the cache less than maxAge ago it returns that view's generation
// without another walk of the concept files, so N tabs polling every few
// seconds cost one lstat walk per maxAge, not N. Every other reader still
// validates strictly (D241), and its validation counts as the last one. A
// write made through the server (WithGitLock) forgets the last validation, so
// the next poll sees it at once; an edit made out of band is seen within
// maxAge.
func (kb *KB) GraphGenerationWithin(maxAge time.Duration) (uint64, error) {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if c := kb.graph; c != nil && c.view != nil && !c.stale && time.Since(c.validatedAt) < maxAge {
		return c.view.generation, nil
	}
	v, err := kb.graphViewLocked(nil)
	if err != nil {
		return 0, err
	}
	return v.generation, nil
}

// graphViewWithin is graphView for a poller: a view validated less than
// maxAge ago is returned without another walk (maxAge 0 always validates).
func (kb *KB) graphViewWithin(maxAge time.Duration) (*graphView, error) {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if c := kb.graph; c != nil && c.view != nil && !c.stale && time.Since(c.validatedAt) < maxAge {
		return c.view, nil
	}
	return kb.graphViewLocked(nil)
}

// forgetGraphValidation makes the next GraphGenerationWithin validate: every
// write goes through WithGitLock, which calls it when the write ends, so the
// poll never answers with the generation from before a write this server made.
func (kb *KB) forgetGraphValidation() {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	if kb.graph != nil {
		kb.graph.validatedAt = time.Time{}
	}
}

func (kb *KB) graphCacheLocked() *graphCache {
	if kb.graph == nil {
		kb.graph = &graphCache{entries: map[string]*graphEntry{}, facetOnly: map[string]*graphEntry{}}
	}
	return kb.graph
}

// graphView validates the cache against the files and returns the current
// view, building a new one when anything changed.
func (kb *KB) graphView() (*graphView, error) {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	return kb.graphViewLocked(nil)
}

// graphViewLocked is graphView with graphMu held. When read is non-nil, every
// file the validation reads is recorded in it by rel, so ConceptChanges can
// hand the content on without a second read.
func (kb *KB) graphViewLocked(read map[string]string) (*graphView, error) {
	c := kb.graphCacheLocked()

	files, err := kb.conceptFiles()
	c.stale = err != nil
	if err != nil {
		return nil, err
	}
	c.stats.validations++
	c.stats.parsed, c.stats.reused = 0, 0
	changed := c.view == nil
	seen := make(map[string]struct{}, len(files))
	emitted := make([]*graphEntry, 0, len(files))

	for _, f := range files {
		seen[f.rel] = struct{}{}
		entry, err := kb.validateEntry(c, f, read)
		if err != nil {
			// A read that failed for a reason other than the file being gone
			// (load, a sharing violation) must not make the concept vanish
			// from the graph: the build fails like an unlistable walk, and
			// the next call retries against the untouched cache.
			c.stale = true
			return nil, err
		}
		if entry == nil {
			// Unreadable: skipped, as the walk skips it.
			if _, had := c.entries[f.rel]; had {
				delete(c.entries, f.rel)
				changed = true
			}
			continue
		}
		if old := c.entries[f.rel]; old != entry {
			c.entries[f.rel] = entry
			if old == nil || old.hash != entry.hash || old.id != entry.id || !sameProbeResult(old, entry) {
				changed = true
			}
		}
		emitted = append(emitted, entry)
	}
	for rel := range c.entries {
		if _, ok := seen[rel]; !ok {
			delete(c.entries, rel)
			changed = true
		}
	}
	if !changed && c.view != nil && len(emitted) != len(c.view.entries) {
		changed = true
	}
	c.validatedAt = time.Now()
	if !changed {
		return c.view, nil
	}
	c.view = buildGraphView(emitted, generationAfter(c.view))
	return c.view, nil
}

func generationAfter(v *graphView) uint64 {
	if v == nil {
		return 1
	}
	return v.generation + 1
}

// validateEntry returns the cache entry for f, reusing the cached one when its
// signature, its racy window and its asset probes all still hold, and
// re-reading the file otherwise. It returns a nil entry for a file that is
// refused or gone, and an error for a read that failed transiently.
func (kb *KB) validateEntry(c *graphCache, f conceptFile, read map[string]string) (*graphEntry, error) {
	now := time.Now()
	old := c.entries[f.rel]
	// A symlinked concept (or one whose Info fails) is dropped, never read or
	// cached: concept paths do not follow links (D1025).
	symlink := f.entry.Type()&fs.ModeSymlink != 0
	var sig fileSig
	if info, err := f.entry.Info(); err == nil {
		sig = fileSig{size: info.Size(), modTime: info.ModTime().UnixNano(), mode: info.Mode()}
	} else {
		symlink = true // no signature to trust
	}
	if old != nil && !symlink && old.id == f.id && old.trusted(sig) && kb.probesHold(old.probes) {
		c.stats.reused++
		return old, nil
	}

	if symlink {
		// Refused like every concept path (D1025); lint's symlinked_path
		// tells the operator why the concept is missing.
		return nil, nil
	}
	content, err := kb.ReadRaw(f.rel)
	c.stats.reads++
	if err != nil {
		var pe *fs.PathError
		if errors.Is(err, okf.ErrNotFound) || errors.Is(err, fs.ErrPermission) || !errors.As(err, &pe) {
			// Deleted since the walk, or refused for good (permissions, path
			// validation): skipped, as every uncached reader skips it.
			return nil, nil
		}
		return nil, err
	}
	c.stats.parsed++
	if read != nil {
		read[f.rel] = content
	}
	hash := okf.ContentHash(content)
	if old != nil && old.id == f.id && old.hash == hash && kb.probesHold(old.probes) {
		// Same bytes: keep the parse, refresh what it was checked against.
		refreshed := *old
		refreshed.sig, refreshed.observed = sig, now
		return &refreshed, nil
	}
	entry := parseGraphEntry(kb, f, content, hash)
	entry.sig, entry.observed = sig, now
	return entry, nil
}

func parseGraphEntry(kb *KB, f conceptFile, content, hash string) *graphEntry {
	_, body, _ := okf.SplitFrontmatter(content)
	probes := map[string]bool{}
	resolver := func(rel string) bool {
		ok := kb.AssetExists(rel)
		probes[rel] = ok
		return ok
	}
	return &graphEntry{
		id:    f.id,
		rel:   f.rel,
		links: ExtractLinks(body, f.rel, resolver),
		// The same read, no second walk: the body is not kept (D317).
		linkLines: linkLinesOf(body, f.rel, resolver),
		probes:    probes,
		hash:      hash,
		facets:    facetsOf(content),
		cross:     ExtractCrossLinks(body),
		textRefs:  ExtractTextRefs(body),
	}
}

func (kb *KB) probesHold(probes map[string]bool) bool {
	for rel, was := range probes {
		if kb.AssetExists(rel) != was {
			return false
		}
	}
	return true
}

// sameProbeResult reports whether two entries for the same bytes derived the
// same links (an asset appearing or vanishing changes them).
func sameProbeResult(a, b *graphEntry) bool {
	if len(a.links) != len(b.links) {
		return false
	}
	for i := range a.links {
		if a.links[i] != b.links[i] {
			return false
		}
	}
	return true
}

func buildGraphView(entries []*graphEntry, generation uint64) *graphView {
	v := &graphView{
		generation: generation,
		entries:    entries,
		adj: linkAdjacency{
			out: make(map[okf.ConceptID]map[okf.ConceptID]struct{}),
			in:  make(map[okf.ConceptID]map[okf.ConceptID]struct{}),
		},
		exists: make(map[okf.ConceptID]struct{}, len(entries)),
		facets: make(map[okf.ConceptID]ConceptFacets, len(entries)),
		bytes:  make(map[okf.ConceptID]int64, len(entries)),

		linkLines: make(map[okf.ConceptID]map[okf.ConceptID][]string, len(entries)),
		cross:     make(map[okf.ConceptID][]CrossLink),
		textRefs:  make(map[okf.ConceptID][]TextRef),
	}
	for _, e := range entries {
		v.exists[e.id] = struct{}{}
	}
	// canon maps a link target spelled <concept>/index to the expanded concept
	// itself (D310): conceptFiles gives that index.md the ID of its directory,
	// so "map/c/index" is never a node. A target whose parent is not a concept
	// stays as written: it is a genuine broken link. Done here, not in
	// ExtractLinks, because RewriteLinks must keep resolving exactly as
	// ExtractLinks does (D248, TestRewriteLinks_MatchesExtractLinks).
	canon := func(t okf.ConceptID) okf.ConceptID {
		if parent, ok := strings.CutSuffix(string(t), "/index"); ok {
			if _, ok := v.exists[okf.ConceptID(parent)]; ok {
				return okf.ConceptID(parent)
			}
		}
		return t
	}
	for _, e := range entries {
		if len(e.linkLines) > 0 {
			merged := v.linkLines[e.id]
			if merged == nil {
				merged = make(map[okf.ConceptID][]string, len(e.linkLines))
				v.linkLines[e.id] = merged
			}
			for target, lines := range e.linkLines {
				if target = canon(target); target == e.id {
					continue
				}
				merged[target] = append(merged[target], lines...)
			}
		}
		v.facets[e.id] = e.facets
		if len(e.cross) > 0 {
			v.cross[e.id] = e.cross
		} else {
			delete(v.cross, e.id)
		}
		if len(e.textRefs) > 0 {
			v.textRefs[e.id] = e.textRefs
		} else {
			delete(v.textRefs, e.id)
		}
		v.bytes[e.id] = e.sig.size
		if v.adj.out[e.id] == nil {
			v.adj.out[e.id] = make(map[okf.ConceptID]struct{})
		}
		for _, target := range e.links {
			if c := canon(target); c != target {
				if target = c; target == e.id {
					continue
				}
			}
			v.adj.out[e.id][target] = struct{}{}
			if v.adj.in[target] == nil {
				v.adj.in[target] = make(map[okf.ConceptID]struct{})
			}
			v.adj.in[target][e.id] = struct{}{}
		}
	}
	v.crossByTarget = indexCrossByTarget(v.cross)
	return v
}

// ConceptFacets returns the frontmatter facets of one concept, resolving the
// file exactly as ReadConcept does (the direct form wins over an expanded
// index.md). It never runs a full validation — it is called once per concept
// inside visibility predicates — and re-reads the file only when its own
// signature is not trusted.
func (kb *KB) ConceptFacets(id okf.ConceptID) ConceptFacets {
	rel, _, err := kb.resolveConceptRelPath(id, false)
	if err != nil {
		return ConceptFacets{}
	}
	abs, err := kb.ResolvePath(rel)
	if err != nil {
		return ConceptFacets{}
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return ConceptFacets{}
	}
	symlink := info.Mode()&fs.ModeSymlink != 0
	sig := fileSig{size: info.Size(), modTime: info.ModTime().UnixNano(), mode: info.Mode()}

	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	c := kb.graphCacheLocked()
	c.stats.facetLookups++
	if !symlink {
		if e := c.entries[rel]; e != nil && e.trusted(sig) {
			f := e.facets
			f.Bytes = sig.size
			return f
		}
		if e := c.facetOnly[rel]; e != nil && e.trusted(sig) {
			f := e.facets
			f.Bytes = sig.size
			return f
		}
	}
	content, err := kb.ReadRaw(rel)
	c.stats.facetReads++
	c.stats.reads++
	if err != nil {
		delete(c.facetOnly, rel)
		return ConceptFacets{}
	}
	facets := facetsOf(content)
	if !symlink {
		c.facetOnly[rel] = &graphEntry{rel: rel, sig: sig, observed: time.Now(), facets: facets}
	}
	// A symlink's Lstat size is the link's, not the concept's.
	facets.Bytes = int64(len(content))
	return facets
}

// ConceptChange is one id-level change a derived index must apply (D245).
type ConceptChange struct {
	ID okf.ConceptID
	// Content and Hash are the concept as ReadConcept resolves it; both are
	// empty for a removal.
	Content string
	Hash    string
	Removed bool
	// Known says the id had been reported before: an update, not an addition.
	Known bool
}

// ConceptChanges validates the cache and returns, in id order, every concept
// whose resolved content changed, appeared or vanished since the previous
// call (D245). This is how the search indexes follow the files: by
// validation, like the graph, not by each write path remembering to notify.
//
// An id resolves as ReadConcept resolves it — the direct form wins over an
// expanded index.md — because that is what the indexes hold. The content is
// the validation's own read; a second read happens only for an id whose file
// the validation reused (its content changed hands without the file changing,
// or a graph reader validated first). The first call reports every concept,
// unless SeedReportedHashes declared them.
func (kb *KB) ConceptChanges() ([]ConceptChange, error) {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	read := map[string]string{}
	view, err := kb.graphViewLocked(read)
	if err != nil {
		return nil, err
	}
	c := kb.graph
	if c.reported == nil {
		c.reported = map[okf.ConceptID]string{}
	}

	resolved := make(map[okf.ConceptID]*graphEntry, len(view.entries))
	for _, e := range view.entries {
		direct := e.rel == string(e.id)+".md"
		if prev, ok := resolved[e.id]; ok && prev.rel == string(e.id)+".md" && !direct {
			continue
		}
		resolved[e.id] = e
	}

	var changes []ConceptChange
	for id, e := range resolved {
		old, known := c.reported[id]
		if known && old == e.hash {
			continue
		}
		content, ok := read[e.rel]
		hash := e.hash
		if !ok {
			raw, err := kb.ReadRaw(e.rel)
			c.stats.reads++
			if err != nil {
				continue // left unreported: the next call retries
			}
			content, hash = raw, okf.ContentHash(raw)
			if known && old == hash {
				continue
			}
		}
		c.reported[id] = hash
		changes = append(changes, ConceptChange{ID: id, Content: content, Hash: hash, Known: known})
	}
	for id := range c.reported {
		if _, ok := resolved[id]; !ok {
			delete(c.reported, id)
			changes = append(changes, ConceptChange{ID: id, Removed: true, Known: true})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].ID < changes[j].ID })
	return changes, nil
}

// SeedReportedHashes declares the content hashes a caller already holds, so
// the next ConceptChanges reports only what differs from them. A nil map
// makes the next call report every concept again.
func (kb *KB) SeedReportedHashes(hashes map[okf.ConceptID]string) {
	kb.graphMu.Lock()
	defer kb.graphMu.Unlock()
	c := kb.graphCacheLocked()
	if hashes == nil {
		c.reported = nil
		return
	}
	c.reported = make(map[okf.ConceptID]string, len(hashes))
	for id, h := range hashes {
		c.reported[id] = h
	}
}

// CatalogEntry is what a count of the KB needs from one concept: the facets
// the link-graph cache already holds, so no file is read.
type CatalogEntry struct {
	ID       okf.ConceptID
	Expanded bool // the concept lives in <id>/index.md
	Title    string
	Type     string
	Status   string
}

// ConceptCatalog lists the concepts WalkConceptPaths would emit, in its
// order and one per file, from the stat-validated cache (D241): a warm call
// reads and parses nothing. A file whose frontmatter does not parse has empty
// facets, as it has in the walk.
func (kb *KB) ConceptCatalog() ([]CatalogEntry, error) {
	view, err := kb.graphView()
	if err != nil {
		return nil, err
	}
	out := make([]CatalogEntry, 0, len(view.entries))
	for _, e := range view.entries {
		out = append(out, CatalogEntry{
			ID:       e.id,
			Expanded: e.rel == path.Join(string(e.id), "index.md"),
			Title:    e.facets.Title,
			Type:     e.facets.Type,
			Status:   e.facets.Status,
		})
	}
	return out, nil
}
