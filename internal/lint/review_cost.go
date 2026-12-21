package lint

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// Thresholds of the D301 cost kinds. They are constants (D907): no map
// overrides them.
const (
	// repeatedFactMinBytes is the shortest normalised line that counts as a
	// fact: below it a repeated line is a label, not something to keep in sync.
	repeatedFactMinBytes = 40
	// repeatedFactMinConcepts is how many concepts must carry the same line.
	repeatedFactMinConcepts = 3
	// hotspotMinInDegree and hotspotMinBytes: a concept reached by many paths
	// and expensive to read. Either alone is not a cost.
	hotspotMinInDegree = 50
	hotspotMinBytes    = 16 * 1024
	// repeatedFactEvidenceBytes caps the quoted line in the evidence.
	repeatedFactEvidenceBytes = 120
	// linkLabelMaxRunes caps the letters and digits of the label of a link
	// line (#2895): the word cap alone would take a whole sentence of a script
	// written without spaces for one word.
	linkLabelMaxRunes = 30
)

var tableSeparatorCell = regexp.MustCompile(`^:?-+:?$`)

// factLines returns the distinct normalised fact lines of one body: prose
// lines and table rows, trimmed with whitespace runs collapsed. Headings,
// code (fenced and inline), table header and separator rows, link or citation
// lines and any line found in a template are not facts (D314). A link or
// citation line is one that, once its wiki-links and inline links are removed
// (and the list marker of an item), has no letter or digit left: a list item
// that is only a link, or the line a hard wrap leaves holding only
// `([call](../journal/meeting.md)).` (#1864). A line that keeps words next to
// a link is still a fact, except a label of one or two words before a colon
// ahead of wiki-links only (`Release: [[area/hub]]`, #2895).
//
// The result maps the comparison key to the line shown to a reader; both are
// the normalised line with its code spans intact: two lines whose inline code
// differs are different facts (#1406). Code spans are masked only to decide
// what a line is (heading, table row, template line), never
// to compare lines (D314); a link or citation line is decided on the unmasked
// line, since a code span is content.
func factLines(body string, boilerplate map[string]bool) map[string]string {
	out := map[string]string{}
	for _, e := range factEntries(body, boilerplate) {
		out[e.key] = e.key
	}
	return out
}

// factEntry is one fact line: key is the normalised unmasked line, masked the
// same line with code spans blanked (what a template line is matched on).
type factEntry struct{ key, masked string }

func factEntries(body string, boilerplate map[string]bool) []factEntry {
	var out []factEntry
	masked := strings.Split(kb.MaskCodeSpans(body), "\n")
	orig := strings.Split(body, "\n")
	for i, line := range masked {
		t := strings.Join(strings.Fields(line), " ")
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		key := t
		if i < len(orig) {
			key = strings.Join(strings.Fields(orig[i]), " ")
		}
		if strings.HasPrefix(t, "|") {
			cells, sep := tableCells(t)
			if sep || (i+1 < len(masked) && isSeparatorRow(masked[i+1])) {
				continue
			}
			t = "| " + strings.Join(cells, " | ") + " |"
			if i < len(orig) {
				o, _ := tableCells(key)
				key = "| " + strings.Join(o, " | ") + " |"
			}
		} else if isLinkOnlyLine(key) {
			// A link or citation is not a fact (#1864); a code span is
			// content, so the test reads the unmasked line.
			continue
		}
		if datedItemRe.MatchString(t) {
			// A list item that opens with an ISO date is the page's own dated
			// record, like D2086's status lines, and a bulk change writes it
			// identically on every page it touches (#2565).
			continue
		}
		if len(t) < repeatedFactMinBytes {
			continue
		}
		if boilerplate[t] || boilerplate[key] {
			continue
		}
		out = append(out, factEntry{key: key, masked: t})
	}
	return out
}

// isLinkOnlyLine says whether an unmasked, non-table line is a link or a
// citation and nothing else: once the list marker (if any), the wiki-links and
// the inline links are removed, no Unicode letter or digit is left. A line with
// wiki-links may also open with a short label (cutLinkLabel): it is the link to
// the owning concept, which the repeated_fact advice asks for (#2895). It takes
// the line with its code spans intact: a code span is content, so a line
// holding one next to a citation or a label is a fact. The threshold of
// repeatedFactMinBytes is deliberately not applied here: a URL makes a
// citation long without making it a fact (#1864).
func isLinkOnlyLine(line string) bool {
	rest := listItemRe.ReplaceAllString(line, "")
	unwiki := wikiLinkRe.ReplaceAllString(rest, "")
	if !hasLetterOrDigit(mdLinkRe.ReplaceAllString(unwiki, "")) {
		return true
	}
	if unwiki == rest || strings.Contains(unwiki, "`") {
		return false
	}
	// The label is looked for with the links still in place: a colon after a
	// wiki-link closes words about that link, not a label. An alias may hold a
	// colon of its own, so each link is blanked, not removed, for the search.
	blank := wikiLinkRe.ReplaceAllStringFunc(rest, func(l string) string { return "[[" + strings.Repeat(" ", len(l)-2) })
	if i := strings.IndexAny(blank, ":\uff1a"); i < 0 || strings.Contains(blank[:i], "[[") {
		return false
	}
	return !hasLetterOrDigit(cutLinkLabel(unwiki))
}

// cutLinkLabel returns what follows a leading label: one or two words, at most
// linkLabelMaxRunes letters and digits, before a colon (ASCII or full-width).
// Without such a label it returns s unchanged.
func cutLinkLabel(s string) string {
	i := strings.IndexAny(s, ":：")
	if i < 0 {
		return s
	}
	words, runes := 0, 0
	for _, f := range strings.Fields(s[:i]) {
		n := 0
		for _, r := range f {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				n++
			}
		}
		if n > 0 {
			words++
			runes += n
		}
	}
	if words == 0 || words > 2 || runes > linkLabelMaxRunes {
		return s
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	return s[i+size:]
}

func hasLetterOrDigit(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// tableCells splits a table row into trimmed cells and says whether it is a
// separator row (every cell dashes, optionally colon-aligned).
func tableCells(row string) ([]string, bool) {
	row = strings.TrimSpace(row)
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	parts := strings.Split(row, "|")
	sep := true
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
		if !tableSeparatorCell.MatchString(parts[i]) {
			sep = false
		}
	}
	return parts, sep
}

func isSeparatorRow(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "|") {
		return false
	}
	_, sep := tableCells(t)
	return sep
}

// templateBoilerplate is every fact line of the templates, normalised the way
// factLines normalises a concept body: whatever a page made from a template
// carries by design is not a fact it repeats, whether it is a blockquote, a
// table row or prose (D314).
func templateBoilerplate(templates []string) map[string]bool {
	out := map[string]bool{}
	for _, body := range templates {
		// Both forms: a page that fills a template's code span with its own
		// value still carries the template's line.
		for _, e := range factEntries(body, nil) {
			out[e.key] = true
			out[e.masked] = true
		}
	}
	return out
}

// leadingLines are the factLines keys of a page's own status line, code spans
// intact: banner is the first blockquote line of the body above its first H2
// (the archival banner `> Archived YYYY-MM-DD: no durable lessons.` of kb-doctor
// step 5b, an index page's `> Index page. ...`), first the first line of the
// first paragraph above the first H2 that is neither a heading nor a
// blockquote (a closed task's "Closed without running it on <date> ..."). Either
// is "" when absent.
func leadingLines(body string) (banner, first string) {
	orig := strings.Split(body, "\n")
	decided := false // the first content line is seen: a plain paragraph line or not
	for i, line := range strings.Split(kb.MaskCodeSpans(body), "\n") {
		t := strings.Join(strings.Fields(line), " ")
		if strings.HasPrefix(t, "## ") {
			break
		}
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if i < len(orig) {
			t = strings.Join(strings.Fields(orig[i]), " ")
		}
		if strings.HasPrefix(t, ">") {
			if banner == "" {
				banner = t
			}
		} else if !decided {
			// Only a plain paragraph line records the outcome: a list item,
			// table row, code fence or HTML line is content and stays a fact.
			decided = true
			if !strings.HasPrefix(t, "|") && !strings.HasPrefix(t, "<") &&
				!strings.HasPrefix(t, "```") && !strings.HasPrefix(t, "~~~") && !listItemRe.MatchString(t) {
				first = t
			}
		}
	}
	return banner, first
}

// terminalOutcomes are finished states deliberately in no value family
// (docs/lint.md: distinct or KB-specific states), English and Italian.
var terminalOutcomes = map[string]bool{
	"cancelled": true, "canceled": true, "rejected": true, "abandoned": true, "wontfix": true, "merged": true,
	"annullato": true, "annullata": true, "scartato": true, "scartata": true, "rifiutato": true, "rifiutata": true,
}

// terminalStatus reports whether a page's status is a finished one: retired
// (kb.IsRetired), in the done, resolved or deprecated family (the map
// contract's value_synonyms extend the families), or one of terminalOutcomes.
// closedPhase has no terminal notion to reuse: it is the complement of
// openPhase for a contract's open field, which a status line does not read.
func terminalStatus(status string, contract *kb.MapContract) bool {
	n := NormValue(status)
	if kb.IsRetired(n) || terminalOutcomes[n] {
		return true
	}
	fam, ok := familiesFor(contract).member(n)
	return ok && (fam == "done" || fam == "resolved" || fam == "deprecated")
}

// statusLines are the factLines keys that record the page's own state and so
// are not facts the pages repeat (#2072, #1194): its leading blockquote
// whatever the status, and on a finished page also its first paragraph line
// above the first H2. The same line after an H2 is still a fact.
func statusLines(body, status string, contract *kb.MapContract) []string {
	banner, first := leadingLines(body)
	var out []string
	if banner != "" {
		out = append(out, banner)
	}
	if first != "" && terminalStatus(status, contract) {
		out = append(out, first)
	}
	return out
}

// conceptFactLines is factLines of one concept without its status lines.
func conceptFactLines(body, status string, contract *kb.MapContract, boilerplate map[string]bool) map[string]string {
	lines := factLines(body, boilerplate)
	for _, l := range statusLines(body, status, contract) {
		delete(lines, l)
	}
	return lines
}

// repeatedFactItems emits one repeated_fact per fact line found in at least
// the threshold number of concepts. A page of a map whose contract kind is
// journal is a per-run record and does not count (#1406).
func repeatedFactItems(concepts []*reviewConcept, templates []string, contracts map[string]kb.MapContract) []ReviewItem {
	boilerplate := templateBoilerplate(templates)
	owners := map[string][]string{}
	originals := map[string]string{} // first unmasked form seen of each key
	for _, c := range concepts {
		if contracts[c.mapName].Kind == "journal" || isIngestUnitFM(c.fm) {
			continue
		}
		for line, shown := range conceptFactLines(c.body, c.status, contractPtr(contracts, c.mapName), boilerplate) {
			owners[line] = append(owners[line], string(c.id))
			if _, ok := originals[line]; !ok {
				originals[line] = shown
			}
		}
	}
	var out []ReviewItem
	for line, ids := range owners {
		if len(ids) < repeatedFactMinConcepts {
			continue
		}
		sort.Strings(ids)
		out = append(out, ReviewItem{
			Kind:            ReviewRepeatedFact,
			Concepts:        ids,
			Evidence:        fmt.Sprintf("the same line in %d concepts: %q", len(ids), cutBytes(originals[line], repeatedFactEvidenceBytes)),
			SuggestedAction: "keep the fact in one concept (the one whose subject it is) and link to it from the others",
			Weight:          len(ids),
		})
	}
	return out
}

// cutBytes cuts s to at most n bytes at a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// hotspotAction never suggests a call that fails. concept_expand takes an id of
// exactly two segments in its direct form and refuses a concept already
// expanded; a page at kb.MaxConceptDepth cannot have children (services/ ids
// are exempt from that guard, not from concept_expand's two segments).
func hotspotAction(c *reviewConcept) string {
	segments := strings.Count(string(c.id), "/") + 1
	switch {
	case segments == 2 && !strings.HasSuffix(c.path, "/index.md"):
		return "split detail into satellites (concept_expand) and keep this page a short summary; or turn it into an index page"
	case segments == 2:
		return "move detail into child pages of this concept (it is already a directory) and keep this page a short summary; or trim it"
	case segments >= kb.MaxConceptDepth || kb.IsServicesID(c.id):
		return "split detail into sibling pages in the same map and link them from this page, keeping it a short summary; or trim it"
	}
	return "move detail into child pages of this concept and keep this page a short summary; or trim it"
}

// readHotspotItems emits one read_hotspot per concept with many inbound links
// and a large body. In-degree is a whole-graph number, so the item is hidden
// from a caller who cannot see the whole KB.
func readHotspotItems(concepts []*reviewConcept, links kb.Links) []ReviewItem {
	var out []ReviewItem
	for _, c := range concepts {
		minIn, minBytes := hotspotMinInDegree, hotspotMinBytes
		in := 0
		for src := range links.In[c.id] {
			if src != c.id {
				in++
			}
		}
		if in < minIn || len(c.body) < minBytes {
			continue
		}
		kib := len(c.body) / 1024
		out = append(out, ReviewItem{
			Kind:            ReviewReadHotspot,
			Concepts:        []string{string(c.id)},
			Evidence:        fmt.Sprintf("%d inbound links and a %d KB body: every path through it reads it whole", in, kib),
			SuggestedAction: hotspotAction(c),
			Weight:          in * kib,
			wholeGraph:      true,
		})
	}
	return out
}

// contractPtr is the map's contract, nil when it has none.
func contractPtr(contracts map[string]kb.MapContract, name string) *kb.MapContract {
	if c, ok := contracts[name]; ok {
		return &c
	}
	return nil
}
