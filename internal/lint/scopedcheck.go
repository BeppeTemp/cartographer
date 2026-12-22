package lint

import (
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// scopedNeighbourCap bounds how many graph neighbours of the written concepts
// ScopedCheck examines (D312). A hub linked from 500 pages must not turn one
// write into a whole-KB lint: past the cap the remaining neighbours are left to
// the next lint or gate_check. The cap is per direction (linkers, link
// targets) and applies after sorting, so the same write always examines the
// same neighbours.
const scopedNeighbourCap = 200

// ScopedCheck is the write-time structural lint (D312): the body, link and
// lightweight graph findings that concern the given concept IDs, without
// walking the KB. CheckConcept already covers the frontmatter-driven checks, so
// a write response is CheckConcept plus ScopedCheck.
//
// On each existing ID it runs broken_link, duplicate_link, bare_link_list,
// reciprocal_link_item, unknown_placeholder, forbidden_term, orphan,
// broken_relation, link_to_retired (when the concept is deprecated or superseded) and
// index_incomplete (its map or expanded concept keeps a curated index).
// On the neighbours it reports only what the write introduced: a broken_link
// on a page that links an ID that does not exist (a moved or deleted
// concept), and link_to_retired on a deprecated or superseded concept the given ID links. A
// neighbour's own pre-existing findings are never returned.
//
// The whole-KB structural analysis stays out: the whole-graph checks are left
// to lint and gate_check. The graph-shape and map-size observations (D947) are
// not findings and reach no write: only kb_review lists them.
// Nothing silences a finding (D907). The cost is one cached graph read, the written
// concepts' own files and at most scopedNeighbourCap neighbours per direction.
// Nil when there is nothing to report.
func ScopedCheck(k *kb.KB, ids []okf.ConceptID) []Finding {
	return ScopedCheckVisible(k, ids, nil)
}

// ScopedCheckVisible is ScopedCheck for a caller who may read only the concepts
// visible accepts (nil: all). Every finding is the one the same check gives on a
// KB in which the other concepts do not exist: a link to one is a broken link,
// one that links the written page is no inbound link, one that cites it is no
// citation, and nothing is read from it. The live census of an orphan's
// "only concept" exemption stays the whole KB's (D1099).
func ScopedCheckVisible(k *kb.KB, ids []okf.ConceptID, visible func(okf.ConceptID) bool) []Finding {
	if len(ids) == 0 {
		return nil
	}
	lg, err := k.LinkGraph(nil)
	if err != nil {
		return nil
	}
	census := lg
	links := lg.Links
	if visible != nil {
		lg, err = k.LinkGraph(func(id string) bool { return visible(okf.ConceptID(id)) })
		if err != nil {
			return nil
		}
		links = visibleLinks(lg.Links, visible)
	}
	archives, err := k.ListArchives()
	if err != nil {
		return nil
	}
	archiveSet := make(map[string]bool, len(archives))
	for _, a := range archives {
		archiveSet[a] = true
	}
	st := newStructure(k, lg, archives, nil)
	if visible != nil {
		resolves := st.resolves
		st.resolves = func(id string) bool {
			base := okf.ConceptID(strings.TrimSuffix(id, "/index"))
			if _, whole := census.Links.Exists[base]; whole && !visible(base) {
				return false
			}
			return resolves(id)
		}
	}

	inputs := append([]okf.ConceptID(nil), ids...)
	sort.Slice(inputs, func(i, j int) bool { return inputs[i] < inputs[j] })
	isInput := make(map[okf.ConceptID]bool, len(inputs))
	for _, id := range inputs {
		isInput[id] = true
	}

	// exists mirrors runChecks: the graph's answer first, the resolver on a
	// miss (a link may name "<id>/index" or a map's own index).
	exists := func(target okf.ConceptID) bool {
		if _, ok := links.Exists[target]; ok {
			return true
		}
		if visible != nil {
			// A concept outside the caller's view, or an alias of one
			// ("<id>/index"), is as absent as a missing one.
			if _, whole := census.Links.Exists[okf.ConceptID(strings.TrimSuffix(string(target), "/index"))]; whole {
				return false
			}
		}
		return conceptReadable(k, target)
	}

	// Provenance citations need every concept's frontmatter: read once, and
	// only when an orphan candidate asks.
	var citedSet map[string][]string
	var citedErr bool
	provCited := func(t okf.ConceptID) bool {
		if citedSet == nil {
			all := map[okf.ConceptID]string{}
			if err := k.WalkConcepts(func(cid okf.ConceptID, content string) error {
				if visible == nil || visible(cid) {
					all[cid] = content
				}
				return nil
			}); err != nil {
				// Unknown citations: never call a page orphan on partial data.
				citedErr = true
			}
			citedSet = kb.SourceCitations(all)
		}
		return citedErr || len(citedSet[string(t)]) > 0
	}

	// The live census (D1099) counts the whole graph, but only an orphan
	// candidate asks for it: an ordinary write pays nothing.
	var liveCount *liveCensus

	var findings []Finding
	emitFor := func(okf.ConceptID) func(Finding) {
		return func(f Finding) { findings = append(findings, f) }
	}

	registry, _ := loadRegistryLint(k)
	glossary, _ := loadGlossaryLint(k)
	bodies := map[okf.ConceptID]string{}
	readTargetBody := func(target okf.ConceptID) (string, string) {
		b, ok := bodies[target]
		if !ok {
			if visible != nil && !visible(target) {
				bodies[target] = ""
				return "", ""
			}
			if data, err := k.ReadConcept(target); err == nil {
				b = data.Body
			}
			bodies[target] = b
		}
		rel, _ := k.ConceptRelPath(target)
		return b, rel
	}
	contracts := map[string]kb.MapContract{}
	contractOf := func(mapName string) (kb.MapContract, bool) {
		if c, ok := contracts[mapName]; ok {
			return c, true
		}
		if !archiveSet[mapName] {
			return kb.MapContract{}, false
		}
		c, err := k.ReadMapContract(mapName)
		if err != nil {
			return kb.MapContract{}, false
		}
		contracts[mapName] = c
		return c, true
	}

	// curated collects the written concepts per curated index to check: the
	// map's index for a top-level concept, the expanded concept's own index
	// for a satellite.
	curated := map[string][]okf.ConceptID{}
	present := func(t okf.ConceptID) bool { _, ok := links.Exists[t]; return ok }

	written := map[string]bool{} // top-level folders of the pages written
	for _, id := range inputs {
		if visible != nil && !visible(id) {
			continue // a page the caller cannot read has no finding it may be told of
		}
		node, inGraph := lg.Index[id]
		if _, ok := links.Exists[id]; !ok || !inGraph {
			// Gone (moved away or deleted): what remains are the pages that
			// still link it.
			if exists(id) {
				continue
			}
			linkers := sortedIDs(links.In[id])
			if len(linkers) > scopedNeighbourCap {
				linkers = linkers[:scopedNeighbourCap]
			}
			for _, u := range linkers {
				if u == id || isInput[u] || !present(u) {
					continue
				}
				emitFor(u)(newFinding("broken_link", Finding{
					Path:    okf.IDToPath(u),
					Message: "broken link to " + okf.IDToPath(id),
				}))
			}
			// The curated index that listed it is not in the graph: a line still
			// linking the gone id is a broken link there (#1764).
			if f, ok := goneIndexLink(k, id, contractOf); ok {
				findings = append(findings, f)
			}
			continue
		}
		data, err := k.ReadConcept(id)
		if err != nil {
			continue
		}
		relPath := okf.IDToPath(id)
		linkBase, _ := k.ConceptRelPath(id)
		emit := emitFor(id)

		linkFindings(k, id, relPath, linkBase, data.Body, exists, links.Out, readTargetBody, emit)
		if undeclared := registry.undeclared(lg.Facets[node].Placeholders); len(undeclared) > 0 {
			emit(unknownPlaceholderFinding(relPath, undeclared))
		}
		for _, f := range forbiddenTermFindings(relPath, data.Body, glossary) {
			emit(f)
		}
		if f, ok := orphanFinding(id, relPath, retired(lg.Facets[node].Status), kb.IsSourceType(lg.Facets[node].Type), links.In, links.Out, archiveSet, present, provCited, func() bool {
			if liveCount == nil {
				liveCount = newLiveCensus(census)
			}
			return liveCount.only(id, archiveSet)
		}, func() []string { return crossEdgeIn(k, id) }, func() []string { return crossEdgeOut(k, data.Body) }); ok {
			emit(f)
		}
		for _, f := range st.brokenRelation(id, relPath, lg.Facets[node]) {
			emit(f)
		}
		for _, f := range st.linkToRetired(node, relPath, lg.Facets[node]) {
			emit(f)
		}

		// The retired concepts this one links: it is one of the linkers they
		// are reported for, so the write introduced (or kept) the finding.
		targets := lg.Graph.Out[node]
		if len(targets) > scopedNeighbourCap {
			targets = targets[:scopedNeighbourCap]
		}
		for _, ti := range targets {
			tid := lg.IDs[ti]
			if isInput[tid] || !linkRetired(lg.Facets[ti].Status) {
				continue
			}
			linked := false
			for _, l := range st.retiredLinkers(ti, lg.Facets[ti]) {
				if l == string(id) {
					linked = true
					break
				}
			}
			if linked {
				for _, f := range st.linkToRetired(ti, okf.IDToPath(tid), lg.Facets[ti]) {
					emitFor(tid)(f)
				}
			}
		}

		parts := strings.Split(string(id), "/")
		if len(parts) >= 2 {
			written[parts[0]] = true
		}
		switch {
		case len(parts) == 2:
			curated[parts[0]] = append(curated[parts[0]], id)
		case len(parts) > 2:
			curated[parts[0]+"/"+parts[1]] = append(curated[parts[0]+"/"+parts[1]], id)
		}
	}

	// A write into a folder that is not a declared Map, in a KB that declares
	// some, is a typo until proven otherwise (#2185). A KB with no Map at all
	// is a legacy one and is left alone.
	if len(written) > 0 && len(declaredMaps(k, archives)) > 0 {
		for _, name := range slices.Sorted(maps.Keys(written)) {
			// A reserved namespace is the server's own, never a Map (#2223).
			if !hasMapDescriptor(k, name) && !slices.Contains(okf.ReservedMapNames, name) {
				findings = append(findings, unmappedFolderFinding(k, name, archives))
			}
		}
	}

	folders := make([]string, 0, len(curated))
	for folder := range curated {
		folders = append(folders, folder)
	}
	sort.Strings(folders)
	for _, folder := range folders {
		mapName, _, _ := strings.Cut(folder, "/")
		contract, ok := contractOf(mapName)
		if !ok {
			continue
		}
		// A generated index lists the map's own concepts only. The folder of an
		// expanded concept has a curated index whatever the map says, and Run
		// checks it (D312); a folder without an index.md is reported as
		// expanded_missing_index, as Run does, not as index_incomplete.
		if folder == mapName {
			if contract.Index == kb.IndexGenerated {
				continue
			}
		} else if _, err := k.ReadIndex(folder); errors.Is(err, okf.ErrNotFound) {
			findings = append(findings, newFinding("expanded_missing_index", Finding{
				Path:    folder + "/index.md",
				Message: "expanded concept missing index.md",
				Fix:     &Fix{Kind: FixWriteIndexStub, Field: folder},
			}))
			continue
		}
		checkCuratedIndex(k, folder, folder+"/index.md", curated[folder], false, &findings, exists, retiredOf(lg))
	}

	out := findings
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		if out[i].Check != out[j].Check {
			return out[i].Check < out[j].Check
		}
		return out[i].Message < out[j].Message
	})
	return out
}

// CheckMapIndex is what Run reports on the index.md of one Map (#2898): the
// index is not a concept, so neither CheckConcept nor ScopedCheck judges it. It
// reads the cached link graph, the Map's descriptor and its index, plus what a
// generated index or a link missing from the graph needs, never the whole KB
// (D312).
func CheckMapIndex(k *kb.KB, mapName string) []Finding {
	lg, err := k.LinkGraph(nil)
	if err != nil {
		return nil
	}
	direct := map[okf.ConceptID]string{}
	for id := range lg.Links.Exists {
		if rest, ok := strings.CutPrefix(string(id), mapName+"/"); ok && !strings.Contains(rest, "/") {
			direct[id] = ""
		}
	}
	exists := func(target okf.ConceptID) bool {
		if _, ok := lg.Links.Exists[target]; ok {
			return true
		}
		return conceptReadable(k, target)
	}
	contract, contractErr := k.ReadMapContract(mapName)
	findings := mapIndexFindings(k, mapName, contract, contractErr == nil, slices.Collect(maps.Keys(direct)), exists, retiredOf(lg))
	return append(findings, indexListsRetired(k, mapName, contract, direct, lg)...)
}

// goneIndexLink reports a broken_link on the curated index of the map that held id when one of its lines still links it. A
// generated index, or one that is not there, reports nothing.
func goneIndexLink(k *kb.KB, id okf.ConceptID, contractOf func(string) (kb.MapContract, bool)) (Finding, bool) {
	parts := strings.Split(string(id), "/")
	if len(parts) != 2 {
		// A satellite is listed in a concept of the graph, whose linkers are
		// reported above.
		return Finding{}, false
	}
	folder := parts[0]
	contract, ok := contractOf(folder)
	if !ok || contract.Index == kb.IndexGenerated {
		return Finding{}, false
	}
	content, err := k.ReadIndex(folder)
	if err != nil {
		return Finding{}, false
	}
	indexPath := folder + "/index.md"
	_, body, _ := okf.SplitFrontmatter(content)
	for _, t := range kb.ExtractLinks(body, indexPath, k.AssetExists) {
		if t == id || strings.TrimSuffix(string(t), "/index") == string(id) {
			return newFinding("broken_link", Finding{
				Path:    indexPath,
				Message: "broken link to " + okf.IDToPath(id) + ": a line of the index that cites it beside other concepts is kept, edit it with index_patch, then delete",
			}), true
		}
	}
	return Finding{}, false
}

// visibleLinks is l as a reader of the concepts visible accepts sees it: only
// they exist and only their links count, so a link to any other concept dangles
// as one to an absent target does, and a hidden page is no linker.
func visibleLinks(l kb.Links, visible func(okf.ConceptID) bool) kb.Links {
	out := kb.Links{
		Out:    make(map[okf.ConceptID]map[okf.ConceptID]struct{}, len(l.Out)),
		In:     make(map[okf.ConceptID]map[okf.ConceptID]struct{}, len(l.In)),
		Exists: make(map[okf.ConceptID]struct{}, len(l.Exists)),
		Bytes:  l.Bytes,
	}
	for id := range l.Exists {
		if visible(id) {
			out.Exists[id] = struct{}{}
		}
	}
	for src, targets := range l.Out {
		if _, ok := out.Exists[src]; ok {
			out.Out[src] = targets
		}
	}
	for target, srcs := range l.In {
		kept := map[okf.ConceptID]struct{}{}
		for src := range srcs {
			if _, ok := out.Exists[src]; ok {
				kept[src] = struct{}{}
			}
		}
		if len(kept) > 0 {
			out.In[target] = kept
		}
	}
	return out
}

func sortedIDs(set map[okf.ConceptID]struct{}) []okf.ConceptID {
	out := make([]okf.ConceptID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// BrokenLinkTo is the broken_link finding of the page at relPath whose body
// links target: the one lint reports for a target that is not there. A reader
// who may not read target is told this for it, so a page it cannot read is
// indistinguishable from an absent one.
func BrokenLinkTo(relPath string, target okf.ConceptID) Finding {
	return newFinding("broken_link", Finding{
		Path:    relPath,
		Message: "broken link to " + okf.IDToPath(target),
	})
}

// SourceUncitedVisible is source_uncited for the given concepts as a reader of
// the concepts visible accepts sees it: only they can cite a Source, so a
// citation by a page the reader cannot read is no citation.
func SourceUncitedVisible(k *kb.KB, ids []okf.ConceptID, visible func(okf.ConceptID) bool) []Finding {
	all := map[okf.ConceptID]string{}
	if err := k.WalkConcepts(func(cid okf.ConceptID, content string) error {
		if visible == nil || visible(cid) {
			all[cid] = content
		}
		return nil
	}); err != nil {
		return nil
	}
	cited := kb.SourceCitations(all)
	var out []Finding
	for _, id := range sortedIDList(ids) {
		content, ok := all[id]
		if !ok {
			continue
		}
		rel, found := k.ConceptRelPath(id)
		if !found {
			rel = okf.IDToPath(id)
		}
		if f, ok := uncitedSourceFinding(rel, id, content, cited); ok {
			out = append(out, f)
		}
	}
	return out
}

func sortedIDList(ids []okf.ConceptID) []okf.ConceptID {
	out := append([]okf.ConceptID(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
