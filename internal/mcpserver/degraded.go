package mcpserver

import (
	"fmt"
	"os"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// degradation is what a full rewrite loses against the page it replaces.
type degradation struct {
	OldBytes, NewBytes int
	Sections           []string // `##` headings lost, as written in the old body
	SizeLoss           bool     // the new body has at most half of the old bytes
}

// degradedRewrite judges a full rewrite (concept_write, a batch write) of an
// existing page, on the bodies alone: it loses at least half of the old bytes,
// or drops a `##` section the old body had. Headings are the level-2 lines
// outside code (kb.H2Lines), equal when lint.FoldHeading is, counted as a
// multiset; a renamed heading is a drop of the old name; a reorder drops
// nothing. scaffold, when not nil, is the folded `##` list of the template the
// old page still follows exactly: then the section rule is skipped (the
// template checks judge the result) and the size rule alone applies.
func degradedRewrite(oldBody, newBody string, scaffold []string) (degradation, bool) {
	d := degradation{OldBytes: len(oldBody), NewBytes: len(newBody)}
	d.SizeLoss = len(oldBody) > 0 && len(newBody)*2 <= len(oldBody)
	if scaffold == nil {
		kept := map[string]int{}
		for _, h := range kb.H2Lines(newBody) {
			kept[lint.FoldHeading(h.Text)]++
		}
		for _, h := range kb.H2Lines(oldBody) {
			key := lint.FoldHeading(h.Text)
			if kept[key] > 0 {
				kept[key]--
				continue
			}
			d.Sections = append(d.Sections, h.Text)
		}
	}
	return d, d.SizeLoss || len(d.Sections) > 0
}

// templateScaffoldHeadings returns the folded `##` list of the template the old
// page names in its `shape` field, when the old page still carries exactly
// those headings (a page just made by concept_new, before the agent fills it
// in); nil otherwise. The template variables are rendered into the body and not
// recorded, so "untouched scaffold" cannot be proven; this is its checkable form.
// A template whose headings hold {{var}}, a missing or unreadable template and
// any parse error mean no exemption (nil).
func templateScaffoldHeadings(k *kb.KB, oldFrontmatterRaw, oldBody string) []string {
	fm, err := okf.ParseFrontmatter(oldFrontmatterRaw)
	if err != nil {
		return nil
	}
	v, _ := fm.Get(kb.ShapeField)
	slug, _ := v.(string)
	if !kb.ValidTemplateSlug(slug) {
		return nil
	}
	rel := "templates/" + slug + ".md"
	if rejectArtifactSymlinks(k.Root, rel) != nil {
		return nil
	}
	path, err := k.ResolveRootPath(rel)
	if err != nil {
		return nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	_, tbody, _, err := validateTemplateArtifact(content)
	if err != nil {
		return nil
	}
	want := kb.H2Headings(kb.TemplatePageBody(tbody))
	if len(want) == 0 {
		return nil
	}
	for _, h := range want {
		if strings.Contains(h, "{{") {
			return nil
		}
	}
	have := kb.H2Headings(oldBody)
	if len(have) != len(want) {
		return nil
	}
	folded := make([]string, len(want))
	for i := range want {
		folded[i] = lint.FoldHeading(want[i])
		if lint.FoldHeading(have[i]) != folded[i] {
			return nil
		}
	}
	return folded
}

// checkDegradedRewrite runs the guard for a write over the existing page. It returns the
// degradation found and true when the write must be refused; false means it
// may go on. An unreadable page is not judged (the write may be
// repairing it).
func checkDegradedRewrite(k *kb.KB, existing *kb.ConceptData, newBody string) (degradation, bool) {
	if existing == nil {
		return degradation{}, false
	}
	scaffold := templateScaffoldHeadings(k, existing.FrontmatterRaw, existing.Body)
	return degradedRewrite(existing.Body, newBody, scaffold)
}

// degradedRewriteError is the refusal text: it starts with the error name,
// names what was lost, says nothing was written and how to go on.
func degradedRewriteError(label string, d degradation) string {
	var lost []string
	if d.SizeLoss {
		lost = append(lost, fmt.Sprintf("the new body has %d bytes against %d (%d%% lost)", d.NewBytes, d.OldBytes, 100-d.NewBytes*100/d.OldBytes))
	}
	if n := len(d.Sections); n > 0 {
		shown := d.Sections
		if n > 10 {
			shown = shown[:10]
		}
		q := make([]string, len(shown))
		for i, s := range shown {
			q[i] = fmt.Sprintf("%q", s)
		}
		s := "drops section(s) " + strings.Join(q, ", ")
		if n > 10 {
			s += fmt.Sprintf(" and %d more", n-10)
		}
		lost = append(lost, s)
	}
	return fmt.Sprintf("degraded_rewrite: %s: %s; nothing was written. Use concept_patch (or a batch patch with edits) for a targeted change, or resend with force: true when the rewrite is meant (a renamed heading counts as a dropped one)", label, strings.Join(lost, "; "))
}
