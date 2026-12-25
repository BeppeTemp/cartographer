package lint

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// ReviewObservation (D947) is the kb_review kind of a state of a KB that has no
// single right answer: a shape a reasonable maintainer may look at and leave as
// it is. It is not a lint finding. `lint`, `gate_check`, a write's response and
// the background repair never return one; only the doctor's list does, where a
// person decides.
const ReviewObservation = "observation"

// ObservationSpec describes one observation (D947). A lint check stays in the
// lint only if it has a definite fix: a state of the KB that makes it
// disappear and is always better than the current one. An observation fails
// that test, yet each one has a page state that closes its item (D907), so the
// doctor can work it without a dismissal.
type ObservationSpec struct {
	Name string
	// Category is the reader's group (Categories); it orders the items of the
	// kind, earlier categories first.
	Category string
	// WholeGraph: the item reads concepts other than the ones it names (a count
	// over a map, a graph component), so a caller who cannot see the whole KB
	// never receives it.
	WholeGraph bool
	// Why says why no single state is always better than the current one.
	Why string
	// Closes is the page state that closes the item.
	Closes string
	// Advice is the item's suggested_action.
	Advice string
}

// observations is the single list of observations, in reading order (D947).
var observations = []ObservationSpec{
	{
		Name: "cut_concept", Category: CategoryLinks, WholeGraph: true,
		Why:    "a hub that holds pages together is often the right shape of a wiki",
		Closes: "removing or unlinking the concept disconnects fewer than 3 concepts",
		Advice: "decide whether the pages it holds up should also link to each other or to the rest of the graph; leave it when the hub is the point",
	},
	{
		Name: "island", Category: CategoryLinks, WholeGraph: true,
		Why:    "two pages that belong only to each other are a legitimate pair",
		Closes: "a page outside the group links into it, or one of its pages links out",
		Advice: "link the group to the page that should point to it, or leave it when the pages stand alone",
	},
	{
		Name: "map_misfit", Category: CategoryLinks, WholeGraph: true,
		Why:    "where a page belongs is a matter of taste once its links point elsewhere",
		Closes: "the concept moves to the map its links point to, or its links no longer mostly point to another map",
		Advice: "concept_move it to the named map, or rebalance its links; leave it when its map is the right home",
	},
	{
		Name: "concept_oversize", Category: CategoryPages,
		Why:    "a reference table or a long procedure may be one thing at any length",
		Closes: "the body is at most 30000 bytes",
		Advice: "split it: concept_expand into a dossier, or sibling satellites for a satellite; leave it when it is one reference",
	},
	{
		Name: "locator_personal", Category: CategoryPages,
		Why:    "a person may keep a source in a personal place on purpose, and the URL alone cannot tell every case",
		Closes: "the locator no longer matches (the document moved and the locator is updated), or the Source is retired (concept_archive)",
		Advice: "ask the person or operator to move the document to a shared place (never move, copy or share it yourself), then update the locator (concept_patch); archive the Source (concept_archive) if it is no longer needed; leave it when keeping it there is the decision",
	},
	{
		Name: "map_oversize", Category: CategoryMaps, WholeGraph: true,
		Why:    "a map grows by construction and none of its pages is the one that is wrong",
		Closes: "the map has at most 50 top-level concepts",
		Advice: "split the map thematically into a new map (map_create, concept_move)",
	},
	{
		Name: "facet_sprawl", Category: CategoryMaps, WholeGraph: true,
		Why:    "tags are a free vocabulary, and which values to merge is an editorial call",
		Closes: "fewer than 30 distinct tag values, or fewer than half of them used once",
		Advice: "declare the proposed vocabulary in the map's contract (map_update field_values and value_synonyms), then kb_repair invalid_field_value converges the pages; leave it when the free tags are intended",
	},
	{
		Name: "missing_value_contract", Category: CategoryMaps, WholeGraph: true,
		Why:    "whether a field is a closed vocabulary is the map's choice, not a defect",
		Closes: "the map declares field_values for the field",
		Advice: "declare the proposed vocabulary in the map's contract (map_update field_values), then kb_repair invalid_field_value converges the pages",
	},
	{
		Name: "moved_id_cited", Category: CategoryLinks, WholeGraph: true,
		Why:    "a journal entry or a quotation keeps the ID a page had when it was written",
		Closes: "the page no longer names the old ID outside a link, or a concept with that ID exists again",
		Advice: "a recorded move renamed the ID this page cites: name the current ID where the page speaks of the concept today (concept_patch); leave it where the old ID is historical (a journal entry, a quotation, a changelog line)",
	},
	{
		Name: "requires_unresolved", Category: CategoryArtifacts,
		Why:    "the named skill, agent or hook may come from another KB bound to the same client",
		Closes: "the entry names an artifact of this KB or of the bundle, or is removed from requires",
		Advice: "check the name; leave it when another KB provides the artifact, otherwise fix or remove the entry",
	},
	{
		Name: "requires_undeclared", Category: CategoryArtifacts,
		Why:    "a skill may name an agent in prose without needing it; the match is a word search",
		Closes: "the skill lists agent:<name> in requires, or its body stops naming the agent outside code",
		Advice: "add agent:<name> to the skill's requires if it needs that agent; leave it when the mention is incidental",
	},
	{
		Name: "instructions_binding_on_demand", Category: CategoryArtifacts,
		Why:    "a KB may keep its instructions as reference the agent reads on demand",
		Closes: "instructions.md carries block: full or rules: locked, or its body is at most 1024 bytes",
		Advice: "put <!-- cartographer: block: full --> on a leading line of instructions.md to keep the text in every session (or <!-- cartographer: rules: locked --> when KBs that depend on this one must not override its keyed directives); leave it when everything in the file is reference the agent can fetch on demand",
	},
	{
		Name: "skill_reads_server_config", Category: CategoryArtifacts,
		Why:    "a skill may administer a local server on purpose, and a fixed pattern list cannot tell it from one that only borrows a value",
		Closes: "the script no longer names the server's config file or credentials directory",
		Advice: "a skill runs on the user's machine, where the server's files are not and should not be: take a value through secret_resolve by name, or ${secret:...} of an MCP descriptor; leave it when the skill administers a local server on purpose",
	},
	{
		Name: "agent_tools_foreign_vocabulary", Category: CategoryArtifacts,
		Why:    "the agent may be written for one client of that vocabulary, and the top-level list may be intended as it is",
		Closes: "the top-level tools names no other client's tools, or the agent lists its native names in providers.<client>",
		Advice: "write the Claude Code name in tools, or move the other client's list to providers.<client> copied verbatim; leave it when the agent is not meant for Claude Code",
	},
	{
		Name: "mcp_shell_command", Category: CategoryArtifacts,
		Why:    "an existing descriptor, skill or agent may need a pipeline or a redirection that only a shell gives it",
		Closes: "command and args no longer name a shell interpreter with a command-string flag, in the descriptor or in the frontmatter `mcpServers` of the skill or agent",
		Advice: "give the program and its arguments separately (command + args); keep the shell only after reading the approval line `shell:` and the string it runs",
	},
}

var observationIndex = func() map[string]ObservationSpec {
	m := make(map[string]ObservationSpec, len(observations))
	for _, o := range observations {
		if _, dup := m[o.Name]; dup {
			panic("lint: observation registered twice: " + o.Name)
		}
		m[o.Name] = o
	}
	return m
}()

// Observations returns every observation in reading order.
func Observations() []ObservationSpec { return append([]ObservationSpec(nil), observations...) }

// ObservationSpecOf returns the descriptor of an observation.
func ObservationSpecOf(name string) (ObservationSpec, bool) {
	o, ok := observationIndex[name]
	return o, ok
}

// newObservation builds the carrier of an observation. It is a Finding only
// inside this package, on the way to a review item: no lint entry point returns
// one. A name that is not an observation panics under test, so a check cannot be
// emitted as an observation by mistake, nor an observation as a finding.
func newObservation(check string, f Finding) Finding {
	f.Check = check
	if _, ok := ObservationSpecOf(check); !ok && testing.Testing() {
		panic("lint: " + check + " is not an observation")
	}
	return f
}

// categoryOrder is the position of a category in Categories, len(Categories)
// for one the list does not know.
func categoryOrder(category string) int {
	for i, c := range Categories {
		if c == category {
			return i
		}
	}
	return len(Categories)
}

// categoryWeight is the Weight of a review item that comes from a check or an
// observation of the given category: earlier categories weigh more, so the
// doctor starts where the lint lists first. It is an order, not a gravity.
func categoryWeight(category string) int { return len(Categories) - categoryOrder(category) }

// conceptOversizeObservation is concept_oversize for one page: a body over the
// threshold. The threshold is derived from the read guard rather than an
// independent number (D159): the observation fires at half the size at which a
// plain concept_read degrades to an outline, so the doctor hears of it before
// reads change shape.
func conceptOversizeObservation(id okf.ConceptID, body string) (Finding, bool) {
	if len(body) <= conceptOversizeThreshold {
		return Finding{}, false
	}
	// concept_expand requires exactly two segments and the write path caps depth
	// at three, so for a satellite the remedy this advice used to name is
	// structurally unavailable — and the two largest concepts in the reporting KB
	// were satellites (D159).
	remedy := "consider concept_expand to split it into a dossier"
	if len(strings.Split(string(id), "/")) > 2 {
		remedy = "this is a satellite, so concept_expand does not apply: split it into sibling satellites of the same expanded concept and link them from its index"
	}
	return newObservation("concept_oversize", Finding{
		Path:    string(id),
		Message: fmt.Sprintf("%d bytes in one concept (threshold %d; concept_read returns an outline instead of the body above %d) — %s", len(body), conceptOversizeThreshold, okf.ConceptReadSizeGuard, remedy),
	}), true
}

// observationItems builds the observation items of the whole KB (D947),
// deterministic like the rest of Review.
func observationItems(k *kb.KB, concepts []*reviewConcept, contracts map[string]kb.MapContract, archives []string, exists map[okf.ConceptID]struct{}) ([]ReviewItem, error) {
	found, err := observationFindings(k, concepts, contracts, archives, exists)
	if err != nil {
		return nil, err
	}
	out := make([]ReviewItem, 0, len(found))
	for _, f := range found {
		if it, ok := observationItem(f); ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// observationFindings runs the observation detectors. They are the ones the
// lint ran before these became observations; they read the graph, the
// contracts and the concepts Review already walked.
func observationFindings(k *kb.KB, concepts []*reviewConcept, contracts map[string]kb.MapContract, archives []string, exists map[okf.ConceptID]struct{}) ([]Finding, error) {
	lg, err := k.LinkGraph(nil)
	if err != nil {
		return nil, fmt.Errorf("lint.Review: link graph: %w", err)
	}
	st, err := analyseStructure(k, lg, archives, contracts)
	if err != nil {
		return nil, fmt.Errorf("lint.Review: structure: %w", err)
	}
	found := st.observations()
	skills, _ := loadSkills(k)
	found = append(found, requiresObservations(k, skills)...)
	found = append(found, instructionsOnDemandObservation(k)...)
	found = append(found, skillReadsServerConfig(k, skills)...)
	found = append(found, agentToolsObservations(k)...)
	found = append(found, mcpShellObservations(k)...)
	mentionFiles := make([]MentionFile, 0, len(concepts))
	for _, c := range concepts {
		if c.content != "" {
			mentionFiles = append(mentionFiles, MentionFile{Path: c.path, Content: c.content})
		}
	}
	moved, err := movedIDCitations(k, exists, mentionFiles)
	if err != nil {
		return nil, err
	}
	found = append(found, moved...)

	// Review parsed each concept's frontmatter once; the per-map detectors
	// reuse it instead of parsing every page again for every map.
	fms := make(map[okf.ConceptID]*okf.Frontmatter, len(concepts))
	for _, c := range concepts {
		if c.fm != nil {
			fms[c.id] = c.fm
		}
		if f, ok := conceptOversizeObservation(c.id, c.body); ok {
			found = append(found, f)
		}
		// Reads only the frontmatter Review parsed already (no file, walk or
		// git): a type compare per page, one url.Parse per Source with a
		// locator. The type is c.fm.Type(), not c.typ, which not every caller
		// sets.
		if c.fm != nil {
			if f, ok := locatorPersonalObservation(c.id, c.fm, c.status); ok {
				found = append(found, f)
			}
		}
	}
	sortedArchives := append([]string(nil), archives...)
	sort.Strings(sortedArchives)
	for _, a := range sortedArchives {
		c, ok := contracts[a]
		if !ok {
			continue
		}
		found = append(found, valueContractFindings(a, c, fms)...)
		found = append(found, facetSprawlFindings(a, c, fms)...)
		if f, ok := mapOversizeFinding(a, c, mapOversizeCount(lg, a)); ok {
			found = append(found, f)
		}
	}
	return found, nil
}

// observationItem turns an observation carrier into its kb_review item. The
// item names the concepts the observation is about: a page, the members of an
// island, or a map's pseudo-ID for the ones that read a whole map.
func observationItem(f Finding) (ReviewItem, bool) {
	spec, ok := ObservationSpecOf(f.Check)
	if !ok {
		return ReviewItem{}, false
	}
	var ids []string
	switch {
	case f.Artifact:
		// An artifact file, not a concept: artifacts are whole-KB resources, so
		// the item is whole-graph and only a caller that sees the whole KB gets it.
		return ReviewItem{
			Kind:            ReviewObservation,
			Concepts:        []string{},
			Artifact:        filepath.ToSlash(f.Path),
			Check:           f.Check,
			Evidence:        f.Check + ": " + f.Message,
			SuggestedAction: spec.Advice,
			Weight:          categoryWeight(spec.Category),
			wholeGraph:      true,
		}, true
	case len(f.members) > 0:
		for _, m := range f.members {
			ids = append(ids, string(m))
		}
	case strings.HasSuffix(f.Path, "/_map.md"):
		ids = []string{strings.TrimSuffix(f.Path, ".md")}
	default:
		// A concept path by construction: the carriers that reach here are a
		// concept's own (cut_concept, map_misfit, concept_oversize). Not
		// findingConceptID, which answers "" for any slashless path so that
		// KB-level files such as paths.yaml are not taken for concepts — and
		// so would drop a root-level concept's observation.
		id := strings.TrimSuffix(filepath.ToSlash(f.Path), ".md")
		if id == "" {
			return ReviewItem{}, false
		}
		ids = []string{id}
	}
	return ReviewItem{
		Kind:            ReviewObservation,
		Concepts:        ids,
		Check:           f.Check,
		Evidence:        f.Check + ": " + f.Message,
		SuggestedAction: spec.Advice,
		Proposal:        f.Proposal,
		Weight:          categoryWeight(spec.Category),
		wholeGraph:      spec.WholeGraph,
	}, true
}
