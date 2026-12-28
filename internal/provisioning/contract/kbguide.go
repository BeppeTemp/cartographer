package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// routingSentence says that the KB exists and, on a routed connection, which
// value its `kb` argument takes (D187/D288: one endpoint, one copy of the
// tools, bare names; a connection bound to one KB has no `kb` argument, so the
// sentence names the value and says where it applies instead of requiring it;
// #1246/D1246 cut the clause to 105 bytes per KB, it is paid once per KB).
func routingSentence(kbName string, routed bool) string {
	s := fmt.Sprintf("The %q KB is served via MCP by the \"cartographer\" server.", kbName)
	if routed {
		s += fmt.Sprintf(" Its tools are not prefixed: where a tool takes a `kb` argument, pass `kb: %q`; it is never inferred.", kbName)
	}
	return s
}

// archivesSentence ends the routing paragraph. noneVisible distinguishes a KB
// that has no map from one whose maps the caller may not see. The word is
// "Maps", the one the tools use (map_create); the Go names keep "archive"
// (#1316). The block shares this text, so its hash moved once with the word.
func archivesSentence(archives []string, noneVisible bool) string {
	if len(archives) == 0 {
		if noneVisible {
			return " No maps are visible to this connection.\n\n"
		}
		return " No maps yet.\n\n"
	}
	names := make([]string, len(archives))
	for i, a := range archives {
		names[i] = a + "/"
	}
	return fmt.Sprintf(" Maps: %s.\n\n", strings.Join(names, ", "))
}

// archiveNotesList is the list kb_guide adds after archivesSentence: one line
// per Map of archives that has a note, in their order. Empty for no note.
func archiveNotesList(archives []string, notes map[string]string) string {
	var sb strings.Builder
	for _, a := range archives {
		if n := notes[a]; n != "" {
			fmt.Fprintf(&sb, "- %s/: %s\n", a, n)
		}
	}
	if sb.Len() == 0 {
		return ""
	}
	return "What each Map is for:\n" + sb.String() + "\n"
}

// MaxGuideKBs is how many KBs the operating guide and the managed block name:
// the first MaxGuideKBs by name, then one sentence for the rest (D2685).
// Fixed, not a setting: the agent's start must not grow with the number of
// mounted KBs. With this many KBs or fewer both texts are byte-identical to the
// ones without a cap.
const MaxGuideKBs = 50

// MoreKBsSentence is the one sentence that stands for the KBs past MaxGuideKBs
// (n > 0), shared by the guide and the managed block. It names no KB and says
// how to reach them: `kb_guide` with `kb` returns one KB's whole guide, and a
// routed call that names no `kb` is refused with every name it serves. It ends
// the paragraph (blank line included) like a KB's routing paragraph does.
func MoreKBsSentence(n int) string {
	return fmt.Sprintf("%d more KBs are mounted and not listed here: `kb_guide` with `kb: <name>` returns one KB's whole guide, and a tool called without `kb` is refused with the names of all the KBs it serves.\n\n", n)
}

// SearchMaxKBs is how many KBs one `search` with `lineage`, `subtree` or `wide`
// reads, the named one included (lineageSearchMaxKBs in internal/mcpserver is
// this value). It lives here because ReachSentence states it and this package
// cannot import the server: one number, never a copy in a sentence.
const SearchMaxKBs = 16

// Caps of ReachSentence: the line costs the same however many KBs are reached.
const (
	// maxReachNames and maxReachNameBytes bound the names the line carries,
	// whichever comes first; the rest is counted.
	maxReachNames     = maxHierarchyNames
	maxReachNameBytes = 300
	// MaxReachSentenceBytes is the most the whole line may weigh, blank line
	// included, whatever the number or the length of the names.
	MaxReachSentenceBytes = 700
)

// ReachPrefixPattern matches the start of a ReachSentence and captures the
// number of KBs it stands for: the size report finds the line in a block by
// it, so the wording of the first words is a contract with that reader.
var ReachPrefixPattern = regexp.MustCompile(`(\d+) KBs? (?:is|are) readable here, read-only`)

// ReachSentence is the one line that stands for the KBs a session reads
// read-only without binding them (a reach KB has no routing paragraph and no
// map, D2779), shared by the guide and the managed block like
// MoreKBsSentence. names are the reach KBs, total how many there are (at least
// len(names) once deduplicated). It names at most maxReachNames of them and
// maxReachNameBytes bytes of names, sorted and quoted, and counts the rest.
// Pure and a function of the set only, so every provider that shares a file
// writes the same text. Empty for no name. It ends the paragraph (blank line
// included).
func ReachSentence(names []string, total int) string {
	set := append([]string(nil), names...)
	sort.Strings(set)
	var out []string
	for _, n := range set {
		if n != "" && (len(out) == 0 || n != out[len(out)-1]) {
			out = append(out, n)
		}
	}
	set = out
	if len(set) == 0 {
		return ""
	}
	if total < len(set) {
		total = len(set)
	}
	var quoted []string
	used := 0
	for _, n := range set {
		q := fmt.Sprintf("%q", n)
		if len(quoted) == maxReachNames || used+len(q) > maxReachNameBytes {
			break
		}
		quoted = append(quoted, q)
		used += len(q) + 2
	}
	list := strings.Join(quoted, ", ")
	if rest := total - len(quoted); rest > 0 && len(quoted) > 0 {
		list += fmt.Sprintf(" and %d more", rest)
	}
	// One KB reads in the singular; ReachPrefixPattern matches both forms.
	head := fmt.Sprintf("%d KBs are readable here, read-only, with no routing paragraph", total)
	if total == 1 {
		head = "1 KB is readable here, read-only, with no routing paragraph"
	}
	if list != "" {
		head += ": " + list
	}
	return head + fmt.Sprintf(". `search` with `wide: true` reads them, up to %d KBs of the session, these included; `kb_guide` with `kb: <name>` returns one KB's guide, and a tool called without `kb` is refused with the names of all the KBs it serves.\n\n", SearchMaxKBs)
}

// maxSkillNames caps the skill catalog of one KB's brief section (D1182):
// without a cap one skill-rich KB defeats the budget of the block.
const maxSkillNames = 40

// skillsSentence is the catalog line of a KB's brief section: the names of its
// skills, sorted, and nothing else (descriptions come from kb_guide). Empty
// when the KB has no skill. Shared with kb_guide's tests, stable imprinting:
// names only, no counts but the overflow (D65).
func skillsSentence(names []string) string {
	if len(names) == 0 {
		return ""
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	more := 0
	if len(sorted) > maxSkillNames {
		more = len(sorted) - maxSkillNames
		sorted = sorted[:maxSkillNames]
	}
	line := "Skills: " + strings.Join(sorted, ", ")
	if more > 0 {
		line += fmt.Sprintf(", +%d more (kb_guide)", more)
	}
	return line + ".\n"
}

const // D780: graph_context is named here because agents choose the tools this
// line names; nothing else in the session says when to use it.
OrientationBullet = "- consult it autonomously when you need historical or architectural context: `search` (keyword) or `atlas_overview` to orient yourself, `concept_read` to read; when the answer spans several linked pages, `graph_context` ranks them in one call instead of reading page by page and following links;\n"

const WriteBullet = "- write or update a page with `concept_write` when you discover something relevant; close relevant sessions with `log_append`;\n"

const // D907: the write gate is always on and nothing accepts a finding.
RefusedWriteBullet = "- a write that would introduce an avoidable finding (broken link, missing index entry, orphan) is refused with each finding's fix and nothing is committed: write the target, the index entry and the link in the same `concept_batch`;\n"

const // D321: one meaning for `active`, said once, true for every KB.
StatusBullet = "- status convention: `active` means the page is valid and current, not that work is open; open work uses `open` (accepted or queued, not started), `in-progress` or `blocked`: when you start executing an `open` item, set `in-progress` in the same `concept_patch` or `concept_batch` that records the first progress; when progress cannot continue, set `blocked` and declare `waiting_on` and `review_after`; a finished task is `done`;\n"

const CommitBullet = "- every write is a git commit, revertible.\n"

const // Guide-only bullets (D1097): the block's reader has them from its other
// directives or its client; a generic connection has only this text.
findingsBullet = "- act on the `findings` every write returns before moving on: they name what to fix;\n"

const placeholderBullet = "- `{{repo:<key>}}` and `{{path:<name>}}` in a page or a directive are machine-local path placeholders: keep them verbatim, never resolve or rewrite them;\n"

// Feedback modes as the served instructions know them (feedback.destination;
// this package cannot import internal/feedback). A missing or unknown mode is
// github.
const (
	FeedbackGitHub = "github"
	FeedbackCustom = "custom"
	FeedbackOff    = "off"
)

const feedbackBullet = "- on a likely defect in Cartographer (an internal error, behaviour that contradicts the docs, a limit you must work around, a user complaint), offer once per problem and per session, if the user agrees, a report via the `cartographer-feedback` skill, or without it, a draft with placeholders for real names, for github.com/BeppeTemp/cartographer/issues/new; never file or offer silently;\n"

const feedbackBulletCustom = "- on a likely defect in Cartographer (an internal error, behaviour that contradicts the docs, a limit you must work around, a user complaint), offer once per problem and per session, if the user agrees, a report via the `cartographer-feedback` skill; never file or offer silently; it goes to the operator's tracker: use the link `cartographer feedback` prints (no shell: no link);\n"

// FeedbackBullet is the operational bullet that says when to offer a report
// (D1925). It is one line, client-neutral, and empty when the
// operator switched feedback off: the offer lines and the internal-error hint
// go together.
func FeedbackBullet(mode string) string {
	switch mode {
	case FeedbackOff:
		return ""
	case FeedbackCustom:
		return feedbackBulletCustom
	}
	return feedbackBullet
}

const conflictBullet = "- a write blocked by a git conflict is settled with `conflicts_list` and `git_conflict_resolve` (git conflicts only, it does not close a Contradiction).\n"

const // #1316: the last line of the guide. The managed block does not carry any of
// it; kb_guide {} stays whole for a host that drops `initialize` (D1100).
wholeGuideBullet = "- these instructions are the whole guide: `kb_guide` without arguments repeats them, plus what each Map is for and how a gap is settled;\n"

// A read-only kb_guide says nothing of gaps, so neither does this line.
const wholeGuideReadOnlyBullet = "- these instructions are the whole guide: `kb_guide` without arguments repeats them, plus what each Map is for;\n"

const readOnlyBullet = "- this connection is read-only: write tools are not listed and are refused.\n"

const // preambleNoneComment is what a brief section of a KB that opted out of the
// generated operational text (`preamble: none`) keeps as its first line, so
// the client can tell without the curated text (D1182).
PreambleNoneComment = "<!-- cartographer: preamble: none -->"

// RulesLockedComment is what the brief section of a KB whose rules are locked
// (`rules: locked`) keeps as one of its first lines, so the client can tell
// without the curated text: a descendant may not override one of its keyed
// directives.
const RulesLockedComment = "<!-- cartographer: rules: locked -->"

// InstructionsLocked reports whether a KB's generated instructions carry the
// lock marker in their generated head: after an optional region begin marker
// (a wrapped section starts with one), only the opt-out comment may come
// before it, so the curated text, which follows the routing sentence, cannot
// forge it. The generated artifact and the wrapped section it ends up in agree.
func InstructionsLocked(content string) bool {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "<!-- cartographer:kb:") && strings.HasSuffix(strings.TrimSpace(lines[0]), ":begin -->") {
		lines = lines[1:]
	}
	for _, l := range lines {
		switch strings.TrimSpace(l) {
		case RulesLockedComment:
			return true
		case PreambleNoneComment:
		default:
			return false
		}
	}
	return false
}

// lockedScopeSentence is scopeSentence for a locked KB: its directives also hold
// over every KB that depends on it, which cannot change a keyed one.
func lockedScopeSentence(kbName string) string {
	return fmt.Sprintf(ScopeSentencePrefix+"%q KB's own and govern work in its perimeter, and they hold over every KB that depends on it: none of its keyed directives can be overridden; where they conflict with another KB's directives or with a repository's own instruction file, the more specific source wins.\n\n", kbName)
}

// scopeSentence precedes a KB's curated body (D182 WP1): the body is one KB's
// own prose, not a session-wide law, and it is what lets a model apply the
// ordinary "more specific source wins" rule when two KBs' curated directives
// (or a repository's own instruction file) disagree — D171 cannot catch that
// class of conflict (unique by construction), so provenance and precedence are
// declared instead of accidental. Emitted only when there IS curated content to
// scope; the opt-out marker only suppresses the operational bullets.
func scopeSentence(kbName string) string {
	return fmt.Sprintf(ScopeSentencePrefix+"%q KB's own and govern work in its perimeter; where they conflict with another KB's directives or with a repository's own instruction file, the more specific source wins.\n\n", kbName)
}

// ScopeSentencePrefix opens the scope sentence, which ends the generated head of
// a region (sharedSectionWanted looks no further).
const ScopeSentencePrefix = "The following directives are the "

// KBArchiveNames lists the top-level archives of the KB rooted at kbRoot: the
// direct subdirectories of <kbRoot>/data/ (where the concept .md pages live,
// see kb.DataRoot), sorted by name. The KB's infrastructure directories
// (skills/, agents/, hooks/, .cartographer/, .git/) live alongside data/, not
// inside it; their names are still filtered defensively in case they end up as
// subdirectories of data/. A dot-directory is never an archive: it is tool state
// an agent left in the clone (.omc/, #757), not a map. No error if data/ is
// missing or unreadable: nil. Names only, no page count (D65): the text is
// stable imprinting, not state.
func KBArchiveNames(kbRoot string) []string {
	entries, err := os.ReadDir(filepath.Join(kbRoot, "data"))
	if err != nil {
		return nil
	}
	infra := map[string]bool{
		"skills": true, "agents": true, "hooks": true, ".cartographer": true, ".git": true,
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || infra[e.Name()] || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// GuideKB is one KB of a connection, as RenderGuide needs it.
type GuideKB struct {
	Name string
	// Archives are the archive names the caller may see.
	Archives []string
	// ArchivesHidden is true when the KB has archives the caller may not see
	// (so an empty Archives is not "none yet").
	ArchivesHidden bool
	// ArchiveNotes is what each Map is for, by name, listed after the Map names.
	// Only kb_guide fills it (renderKBGuide): initialize and the managed block
	// are paid at every session start and name the Maps alone. A note of a name
	// that is not in Archives is not written.
	ArchiveNotes map[string]string
	// Curated is the body of the KB's instructions.md and SkipPreamble its
	// first-line `preamble: none` opt-out (see KBCuratedInstructions).
	Curated      string
	SkipPreamble bool
	// Inherited are the KBs this one depends on that the caller receives
	// something of (kb-inheritance): a readable one as a pointer to its own
	// guide, a projected one with its rules.
	Inherited []InheritedGuide
	// Under are the KBs that contain this one and Holds the KBs it contains,
	// only those the caller can read (kb_status's `contained_by` and
	// `contains`): one line in the front of the guide says where the KB sits.
	Under, Holds []string
	// Secrets is the secrets line of this caller's case on a KB that declares
	// secrets (SecretsNone: no line). The caller decides it from its policy.
	Secrets SecretsCase
}

// SecretsCase is which sentence a KB's guide says about its secrets to this
// caller. No case names a cause (D1894: a refusal never says why).
type SecretsCase int

const (
	// SecretsNone: the KB declares no secret, or the caller is told nothing.
	SecretsNone SecretsCase = iota
	// SecretsAuthority: the caller may resolve and set secrets.
	SecretsAuthority
	// SecretsRestrictedWhole: a writer without authority that reads the whole KB.
	SecretsRestrictedWhole
	// SecretsRestrictedScoped: a writer without authority that does not read
	// the whole KB, for whom secret_list refuses.
	SecretsRestrictedScoped
	// SecretsReadOnlyWhole: a read-only caller that reads the whole KB.
	SecretsReadOnlyWhole
)

// secretsSentence is the one line of a case, a paragraph of its own after the
// KB's routing paragraph. The authority line names `cartographer run` for every
// caller, stated as conditional on the client being installed (#2848).
func secretsSentence(c SecretsCase) string {
	switch c {
	case SecretsAuthority:
		return "This KB has secrets: secret_list shows which concepts declare them and their names; secret_resolve reads them (to use a value, run an approved skill script that declares it in `run_env` with `cartographer run` (with the Cartographer client installed); `reveal: true` prints it into the transcript, a last resort).\n\n"
	case SecretsRestrictedWhole:
		return "This KB has secrets your token holds no authority over: secret_resolve and secret_set refuse it; secret_list shows which concepts declare them.\n\n"
	case SecretsRestrictedScoped:
		return "This KB has secrets your token holds no authority over: secret_resolve and secret_set refuse it.\n\n"
	case SecretsReadOnlyWhole:
		return "This KB has secrets: secret_list shows which concepts declare them; reading their values needs a read-write token with secrets authority.\n\n"
	}
	return ""
}

// InheritedGuide is one ancestor in a KB's guide.
type InheritedGuide struct {
	Name string
	// Projected is true for an ancestor the caller cannot read, whose rules
	// (Curated) the guide carries; false for a readable one, named only.
	Projected bool
	Curated   string
	// Locked is the ancestor's `rules: locked`.
	Locked bool
	// Served is true when the connection serves the ancestor, so `kb_guide`
	// with its `kb` answers; a readable ancestor the connection does not serve
	// is named only.
	Served bool
}

// GuideOptions shapes the guide of one connection.
type GuideOptions struct {
	// Routed is true for the routed endpoint, whose tools take a `kb` argument.
	Routed bool
	// ReadOnly is true for a connection that cannot write.
	ReadOnly bool
	// Procedures are the procedures this server serves with their body, as
	// the caller builds them (pure here: no bundle I/O). Empty: no list.
	Procedures []ProcedureLine
	// Feedback is the feedback.destination mode ("github", "custom", "off"; ""
	// is github): it selects the bullet that says when to offer a report.
	Feedback string
	// CrossLinks is true when the connection serves two or more KBs the caller
	// reads: the guide then says how to link a page of another one. The caller
	// decides it (initialize and kb_guide must agree), never len(kbs): kb_guide
	// renders one KB of a connection that serves several.
	CrossLinks bool
	// Relations is true when a served KB declares a `depends_on` or a `contains`,
	// or is contained by a KB the caller reads: the guide then
	// says where to read the relations, on every connection kind. Like CrossLinks, initialize and kb_guide
	// must agree on it, so the caller decides it from the served KBs.
	Relations bool
	// More is the number of readable KBs past MaxGuideKBs that kbs does not
	// carry (the caller counts them without reading them): one sentence follows
	// the last KB's paragraph. Zero: the output is the one without a cap.
	More int
	// Reach are the readable KBs the session only reaches read-only (no
	// routing paragraph, no map, not in kbs): one line (ReachSentence) follows
	// the routing paragraphs, before what the KBs inherit. Written only with at
	// least one KB in kbs: the line needs an anchor, a guide of reach KBs alone
	// is the one without it. Empty: the output is the one without a line.
	Reach []string
}

// ProcedureLine is one served procedure in the guide's list (#1316).
type ProcedureLine struct{ Short, UseWhen string }

// coldStartSection is what an empty KB's guide adds after its routing
// paragraph (#1316): how to create the first map and what is reserved. Guide
// only, never the managed block (paid on every model call, D1182).
func coldStartSection() string {
	return fmt.Sprintf("This KB is empty. Create its first map with `map_create` (`name` kebab-case, `title`; `kind: journal` for a dated log of events or sources), then write pages with `concept_write`. Reserved map name: %s. Documented services are pages under `services/<id>`, not a map.\n\n",
		strings.Join(okf.ReservedMapNames, ", "))
}

// RenderGuide renders the operating guide the server sends in `initialize`
// (D1097): per KB its routing paragraph, then what the KBs inherit (pointers
// and projected rules, D2731), then the client-neutral
// operational bullets once, then each KB's curated directives behind the scope
// sentence. It
// leaves out what only makes sense with a Cartographer client (the update
// notice, `cartographer kb reauthor`, the ops skill, the git-in-the-clone rule;
// see generateKBInstructions). Pure: no I/O, no clock; KBs are rendered in the
// order given.
//
// `preamble: none` suppresses the bullets only when every KB opts out; with one
// KB that is exactly the block's rule (D154).
func RenderGuide(kbs []GuideKB, opts GuideOptions) string {
	if len(kbs) == 0 {
		return ""
	}
	var sb strings.Builder
	allOptOut := true
	for _, k := range kbs {
		sb.WriteString(routingSentence(k.Name, opts.Routed))
		sb.WriteString(archivesSentence(k.Archives, k.ArchivesHidden))
		sb.WriteString(archiveNotesList(k.Archives, k.ArchiveNotes))
		if len(k.Archives) == 0 && !k.ArchivesHidden && !opts.ReadOnly && !k.SkipPreamble {
			sb.WriteString(coldStartSection())
		}
		if !k.SkipPreamble {
			sb.WriteString(secretsSentence(k.Secrets))
		}
		allOptOut = allOptOut && k.SkipPreamble
	}
	if opts.More > 0 {
		sb.WriteString(MoreKBsSentence(opts.More))
	}
	sb.WriteString(ReachSentence(opts.Reach, len(opts.Reach)))
	// The rules the KBs inherit come first: the hierarchy is recoverable with
	// `kb_status`, the rules are not (and the block is capped).
	writeInherited(&sb, kbs, opts.Routed)
	writeHierarchy(&sb, kbs)
	if !allOptOut {
		sb.WriteString(GuideOperational(opts.ReadOnly, opts.Procedures, opts.Feedback))
		// ReachSentence already names `wide: true` for the reach KBs.
		if opts.CrossLinks && len(opts.Reach) == 0 {
			sb.WriteString(wideSearchBullet)
		}
		if opts.CrossLinks && !opts.ReadOnly {
			sb.WriteString(crossLinkBullet)
		}
		if opts.Relations {
			sb.WriteString(relationsBullet)
		}
	}
	for _, k := range kbs {
		if k.Curated == "" {
			continue
		}
		sb.WriteString("\n")
		sb.WriteString(scopeSentence(k.Name))
		sb.WriteString(k.Curated)
		sb.WriteString("\n")
	}
	return sb.String()
}

// inheritedEntry is one ancestor of the connection's KBs with the dependents
// that reach it, in the order they were met.
type inheritedEntry struct {
	InheritedGuide
	dependents []string
}

// inheritedEntries folds the ancestors of every KB into one entry per ancestor
// and kind (a pointer or a projection), locked ones first, then in the order
// met (the chain's).
func inheritedEntries(kbs []GuideKB) []inheritedEntry {
	var out []inheritedEntry
	for _, locked := range []bool{true, false} {
		for _, k := range kbs {
			for _, a := range k.Inherited {
				if a.Locked != locked || (a.Projected && a.Curated == "") {
					continue
				}
				found := false
				for i := range out {
					if out[i].Name == a.Name && out[i].Projected == a.Projected {
						out[i].dependents = append(out[i].dependents, k.Name)
						found = true
						break
					}
				}
				if !found {
					out = append(out, inheritedEntry{InheritedGuide: a, dependents: []string{k.Name}})
				}
			}
		}
	}
	return out
}

// dependentsPhrase names the dependents of an ancestor: `"a" depends on` or
// `"a", "b" depend on`.
func dependentsPhrase(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	verb := "depends"
	if len(names) > 1 {
		verb = "depend"
	}
	return strings.Join(q, ", ") + " " + verb + " on"
}

// writeInherited renders what the KBs inherit, right after the routing
// paragraphs and before the operational section (D2731): an
// agent whose host cuts `initialize.instructions` (4096 characters in Claude
// Code) must keep what it cannot recover itself. A readable ancestor is one
// line pointing to its guide, once however many KBs depend on it; a projected
// one brings its rules, attributed, once, since the caller can read nothing of
// it and `kb_guide` cannot return it. The KBs' own curated bodies come last.
func writeInherited(sb *strings.Builder, kbs []GuideKB, routed bool) {
	entries := inheritedEntries(kbs)
	pointers := false
	for _, a := range entries {
		if a.Projected {
			continue
		}
		pointers = true
		who := dependentsPhrase(a.dependents)
		if routed && a.Served {
			fmt.Fprintf(sb, "The %q KB, which %s, has rules of its own: read them with `kb_guide` `kb: %s`.\n", a.Name, who, a.Name)
		} else {
			fmt.Fprintf(sb, "The %q KB, which %s, has rules of its own.\n", a.Name, who)
		}
	}
	if pointers {
		sb.WriteString("\n")
	}
	for _, a := range entries {
		if !a.Projected {
			continue
		}
		hold := "where they conflict with the own rules of %s, the nearer KB wins"
		if a.Locked {
			hold = "they are locked: none of their keyed directives can be overridden, and where they conflict with the own prose of %s, they hold"
		}
		names := make([]string, len(a.dependents))
		for i, n := range a.dependents {
			names[i] = fmt.Sprintf("%q", n)
		}
		list := strings.Join(names, ", ")
		fmt.Fprintf(sb, "The following directives are the %q KB's, which %s depends on and you cannot read; "+hold+".\n\n", a.Name, list, list)
		sb.WriteString(strings.TrimRight(a.Curated, "\n"))
		sb.WriteString("\n\n")
	}
}

// wideSearchBullet is the guide line on a question across KBs (#2823), rendered
// with CrossLinks: agents ran one `search` per KB and never searched the KBs a
// capped wide search reported as left out.
const wideSearchBullet = "- a question across the KBs: one `search` with `wide: true`, not one per KB; when `lineage.truncated`, search the `lineage.left_out` KBs next\n"

// crossLinkBullet is the guide line on cross-KB links, rendered when the
// connection serves two or more KBs.
const crossLinkBullet = "- link a page of another mounted KB with `[[kb:<name>/<id>]]` (the mount name, then the id); it is a link only if that KB is readable and served on this connection, otherwise plain text; a link to this KB is written `[[<id>]]`\n"

// relationsBullet is the guide line that points at kb_status `relations`. Fixed
// text, no KB name (so it needs no per-caller filtering), at most 200 bytes.
const relationsBullet = "- `kb_status` `relations` lists `depends_on`, `dependents`, `contains` and `contained_by`: the first candidates for a `[[kb:<name>/<id>]]` link\n"

// maxHierarchyNames caps the KBs one hierarchy line names: the front of the
// guide is the part a host that cuts `initialize.instructions` keeps.
const maxHierarchyNames = 8

// maxHierarchyLines caps the hierarchy block: past it one line counts the rest,
// so 50 guided KBs in a tree never push the operational bullets out of the
// 4096 bytes a host keeps.
const maxHierarchyLines = 6

// maxHierarchyBytes caps the block in bytes, the closing line included (the
// blank separator is not counted): a KB name has no length limit, so the line
// and name counts alone do not bound it. A line that would pass the cap is not
// written and counts in the closing line.
const maxHierarchyBytes = 800

// hierarchyMoreLine is the closing line of the block.
func hierarchyMoreLine(n int) string {
	return fmt.Sprintf("%d more KBs sit in a hierarchy: read them with `kb_status` `relations`.\n", n)
}

// writeHierarchy says, per KB that has a readable parent or readable children,
// where it sits: `"kb" sits under "p"; it contains "a", "b"`, at most
// maxHierarchyLines lines, then one line counting the other KBs. The names are
// the caller's own (GuideKB filters them), so no unreadable KB is named.
func writeHierarchy(sb *strings.Builder, kbs []GuideKB) {
	var cands []string
	for _, k := range kbs {
		if len(k.Under) == 0 && len(k.Holds) == 0 {
			continue
		}
		var line strings.Builder
		fmt.Fprintf(&line, "%q", k.Name)
		if len(k.Under) > 0 {
			line.WriteString(" sits under " + quotedList(k.Under))
			if len(k.Holds) > 0 {
				line.WriteString("; it contains " + quotedList(k.Holds))
			}
		} else {
			line.WriteString(" contains " + quotedList(k.Holds))
		}
		line.WriteString(".\n")
		cands = append(cands, line.String())
	}
	// The closing line is reserved whenever it will be written: a KB was
	// already dropped, or one follows this line.
	reserve := len(hierarchyMoreLine(len(cands)))
	lines, more, size := 0, 0, 0
	for i, line := range cands {
		need := size + len(line)
		if more > 0 || i < len(cands)-1 {
			need += reserve
		}
		if lines == maxHierarchyLines || need > maxHierarchyBytes {
			more++
			continue
		}
		size += len(line)
		lines++
		sb.WriteString(line)
	}
	if more > 0 {
		sb.WriteString(hierarchyMoreLine(more))
	}
	if lines > 0 {
		sb.WriteString("\n")
	}
}

// quotedList is names quoted and comma-separated, past maxHierarchyNames the
// rest counted.
func quotedList(names []string) string {
	more := 0
	if len(names) > maxHierarchyNames {
		more = len(names) - maxHierarchyNames
		names = names[:maxHierarchyNames]
	}
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	out := strings.Join(q, ", ")
	if more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// procedureBullets renders the procedures list: a heading line, then one line
// per procedure. Nothing when none is served (never a dangling reference).
func procedureBullets(procs []ProcedureLine) string {
	if len(procs) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("- procedures, each opened with `kb_guide` `procedure: <name>`:\n")
	for _, p := range procs {
		fmt.Fprintf(&sb, "  - `%s`: %s;\n", p.Short, p.UseWhen)
	}
	return sb.String()
}

// GuideOperational is the guide's "Operational instructions" section alone.
func GuideOperational(readOnly bool, procs []ProcedureLine, feedbackMode string) string {
	var sb strings.Builder
	sb.WriteString("Operational instructions:\n")
	sb.WriteString(OrientationBullet)
	if readOnly {
		sb.WriteString(placeholderBullet)
		sb.WriteString(procedureBullets(procs))
		sb.WriteString(FeedbackBullet(feedbackMode))
		sb.WriteString(wholeGuideReadOnlyBullet)
		sb.WriteString(readOnlyBullet)
		return sb.String()
	}
	sb.WriteString(WriteBullet)
	sb.WriteString(RefusedWriteBullet)
	sb.WriteString(StatusBullet)
	sb.WriteString(CommitBullet)
	sb.WriteString(findingsBullet)
	sb.WriteString(placeholderBullet)
	sb.WriteString(procedureBullets(procs))
	sb.WriteString(FeedbackBullet(feedbackMode))
	sb.WriteString(wholeGuideBullet)
	sb.WriteString(conflictBullet)
	return sb.String()
}
