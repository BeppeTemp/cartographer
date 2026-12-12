package lint

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/BeppeTemp/cartographer/internal/personaldata"
)

// personal_data: an email address, an IBAN or an Italian fiscal code in a
// concept's body or frontmatter. The matcher is the leaf package
// internal/personaldata, which returns a kind and a line and never the value;
// keep it that way: the message below names the kind, the location and a
// count, and nothing of the matched text reaches Message, Path or Fix.
//
// Body: everything outside fenced code blocks. Frontmatter: every raw line, so
// a nested block and a line the parser drops are covered by the one sweep.

// PersonalDataDetailMark separates the stable head of a personal_data message
// (kind and location) from its detail (count and lines). The detail changes
// when an edit shifts a line or adds a value; the head does not.
const PersonalDataDetailMark = " | "

// PersonalDataHead is the message up to PersonalDataDetailMark: kind and
// location, without the count and the lines.
func PersonalDataHead(message string) string {
	head, _, _ := strings.Cut(message, PersonalDataDetailMark)
	return head
}

// extraPersonalData are the kinds a server installed at start from its pinned
// plugins (SetExtraPersonalData). Nil in a lint run without the server's
// config (`cartographer lint`): a plugin pin is the server's.
var extraPersonalData atomic.Pointer[[]personaldata.Extra]

// SetExtraPersonalData installs the extra kinds of the personal_data check,
// replacing any earlier set; nil removes them. The server calls it once at
// start, before a KB is mounted.
func SetExtraPersonalData(extra []personaldata.Extra) {
	if len(extra) == 0 {
		extraPersonalData.Store(nil)
		return
	}
	extraPersonalData.Store(&extra)
}

func installedPersonalData() []personaldata.Extra {
	if p := extraPersonalData.Load(); p != nil {
		return *p
	}
	return nil
}

const personalDataAdvice = "; remove it, replace it with a placeholder, or keep it elsewhere than a concept"

// maxPersonalDataLines caps the body lines a message lists.
const maxPersonalDataLines = 10

// safeFieldKeyRE: a top-level key that is a plain name. Any other key is
// reported by line, because a key can itself be the value (a map keyed by an
// address).
var safeFieldKeyRE = regexp.MustCompile(`^[a-z0-9_]+$`)

type personalDataGroup struct {
	kind, where string
	count       int
	lines       []int // body lines, in order
}

func personalDataFindings(in conceptInput) []Finding {
	var groups []*personalDataGroup
	index := map[[2]string]*personalDataGroup{}
	add := func(kind, where string, line int, body bool) {
		g := index[[2]string{kind, where}]
		if g == nil {
			g = &personalDataGroup{kind: kind, where: where}
			index[[2]string{kind, where}] = g
			groups = append(groups, g)
		}
		g.count++
		if body && (len(g.lines) == 0 || g.lines[len(g.lines)-1] != line) {
			g.lines = append(g.lines, line)
		}
	}
	extras := installedPersonalData()
	for _, m := range personaldata.Find(in.Body, extras...) {
		add(m.Kind, "body", m.Line, true)
	}
	rawKeys := rawLineKeys(in.FrontmatterRaw)
	for _, m := range personaldata.FindRaw(in.FrontmatterRaw, extras...) {
		where := "frontmatter line " + strconv.Itoa(m.Line)
		if k := rawKeys[m.Line-1]; safeFieldKeyRE.MatchString(k) {
			where = fmt.Sprintf("frontmatter field %q", k)
		}
		add(m.Kind, where, m.Line, false)
	}
	var out []Finding
	for _, g := range groups {
		detail := strconv.Itoa(g.count) + " found"
		if len(g.lines) > 0 {
			ls := g.lines
			more := ""
			if len(ls) > maxPersonalDataLines {
				ls, more = ls[:maxPersonalDataLines], ", …"
			}
			strs := make([]string, len(ls))
			for i, l := range ls {
				strs[i] = strconv.Itoa(l)
			}
			noun := "lines"
			if len(g.lines) == 1 {
				noun = "line"
			}
			detail += ", body " + noun + " " + strings.Join(strs, ", ") + more
		}
		out = append(out, newFinding("personal_data", Finding{
			Path:    in.RelPath,
			Message: "personal data: " + g.kind + " in " + g.where + PersonalDataDetailMark + detail + personalDataAdvice + "; this KB's settings.yaml personal_data key sets whether it blocks the write",
			Count:   g.count,
		}))
	}
	return out
}
