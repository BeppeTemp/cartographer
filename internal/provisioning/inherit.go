package provisioning

import (
	"fmt"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// Chain is the ancestry of one pulled KB as the server reported it
// (`inheritance` of sync_pull): the KB itself and, for each ancestor it names,
// the entries that depend on it directly (the KB itself excluded). The client
// never walks depends_on: a chain is only what the server said.
type Chain struct {
	Self    string
	Parents map[string][]string
}

// Dominates reports whether x wins over y in this chain: only if y is an
// ancestor of x, that is, x depends on y through the chain (x may be the KB
// itself, which wins over every entry). Two KBs neither of which is the
// other's ancestor never dominate each other, whatever their depth, so
// unrelated KBs keep colliding (D171).
func (c Chain) Dominates(x, y string) bool {
	if x == y {
		return false
	}
	if _, ok := c.Parents[y]; !ok {
		return false
	}
	if x == c.Self {
		return true
	}
	seen := map[string]bool{y: true}
	stack := []string{y}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range c.Parents[cur] {
			if p == x {
				return true
			}
			if !seen[p] {
				seen[p] = true
				stack = append(stack, p)
			}
		}
	}
	return false
}

// Precedence is the union of the chains of the KBs a run pulled. A KB that
// dominates another does so in the lineage graph whichever pulled KB reported
// it, so one answer from any chain is enough. The zero value dominates nothing:
// an older server sends no chain, and D171 holds as it did.
type Precedence []Chain

// Dominates reports whether KB x wins over KB y (names, not sources).
func (p Precedence) Dominates(x, y string) bool {
	for _, c := range p {
		if c.Dominates(x, y) {
			return true
		}
	}
	return false
}

// Shadowed is an artifact a nearer KB's same-named artifact replaced.
type Shadowed struct {
	Kind, Name string
	// KB is the KB whose artifact was dropped, By the KB that won.
	KB, By string
}

// ResolveInheritance drops, for each kind+name that several KBs claim, every
// claimant a nearer KB dominates (prec), and returns what is left in its order
// with the list of what it dropped. Only KB sources take part: a bundled or
// plugin artifact is never dropped here (DropPluginCollisions owns those), and
// two claimants neither of which dominates the other stay, so the strict merge
// still refuses them. Only skills are shadowed: an agent, a hook or an MCP
// descriptor claimed by two KBs of a lineage stays a collision, because nothing
// that runs code is replaced silently. It runs after dropKBArtifacts (an opted-out KB shadows
// nothing) and before the merge.
func ResolveInheritance(arts []contract.Artifact, prec Precedence) (kept []contract.Artifact, shadowed []Shadowed) {
	if len(prec) == 0 {
		return arts, nil
	}
	type key struct{ kind, name string }
	claimants := map[key][]string{}
	for _, a := range arts {
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok {
			k := key{a.Kind, a.Name}
			if !containsString(claimants[k], kb) {
				claimants[k] = append(claimants[k], kb)
			}
		}
	}
	dominator := func(k key, kb string) string {
		var by []string
		for _, other := range claimants[k] {
			if other != kb && prec.Dominates(other, kb) {
				by = append(by, other)
			}
		}
		sort.Strings(by)
		if len(by) == 0 {
			return ""
		}
		return by[0]
	}
	reported := map[Shadowed]bool{}
	for _, a := range arts {
		kb, ok := strings.CutPrefix(a.Source, "kb:")
		if !ok || a.Kind != "skill" || len(claimants[key{a.Kind, a.Name}]) < 2 {
			kept = append(kept, a)
			continue
		}
		by := dominator(key{a.Kind, a.Name}, kb)
		if by == "" {
			kept = append(kept, a)
			continue
		}
		s := Shadowed{Kind: a.Kind, Name: a.Name, KB: kb, By: by}
		if !reported[s] {
			reported[s] = true
			shadowed = append(shadowed, s)
		}
	}
	return kept, shadowed
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// LockedViolation is a keyed directive of a locked KB that a KB depending on it
// declares with another value.
type LockedViolation struct {
	Key                   string
	LockedBy, LockedValue string
	Other, OtherValue     string
}

// directiveSources returns, per directive key, the value each KB source of
// kind instructions declares, and which of those sources are locked.
func directiveSources(artifacts []contract.Artifact) (map[string]map[string]string, map[string]bool) {
	by := map[string]map[string]string{}
	locked := map[string]bool{}
	for _, a := range artifacts {
		if a.Kind != "instructions" || !strings.HasPrefix(a.Source, "kb:") || len(a.Files) == 0 {
			continue
		}
		content := string(a.Files[0].Content)
		if contract.InstructionsLocked(content) {
			locked[a.Source] = true
		}
		for key, value := range extractDirectives(content) {
			if by[key] == nil {
				by[key] = map[string]string{}
			}
			by[key][a.Source] = value
		}
	}
	return by, locked
}

// MergeArtifactsPrecedence is MergeArtifactsStrict for a run that knows the
// lineage (MergeArtifactsStrict stays as D171 and D183 wrote it): a directive
// key that two KBs declare with different values is settled when one KB depends
// on the other, and the nearer value stays; the loser's line is recorded in the
// manifest's DirectiveDrops for the client to remove after verification. Unless
// the loser is locked: a keyed directive of a locked KB that a descendant
// contradicts is an error naming both KBs, as is a pair no lineage settles. The
// structural collision (kind+name) is judged as before, so a caller runs
// ResolveInheritance first.
func MergeArtifactsPrecedence(artifacts []contract.Artifact, prec Precedence) (contract.Manifest, error) {
	collisions := DetectCollisions(artifacts)
	by, locked := directiveSources(artifacts)
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var drops []contract.DirectiveDrop
	var violations []LockedViolation
	var directives []DirectiveCollision
	kbName := func(source string) string { return strings.TrimPrefix(source, "kb:") }
	for _, key := range keys {
		bySrc := by[key]
		sources := make([]string, 0, len(bySrc))
		values := map[string]bool{}
		for src, v := range bySrc {
			sources = append(sources, src)
			values[v] = true
		}
		if len(values) < 2 {
			continue
		}
		sort.Strings(sources)
		yielded := map[string]bool{}
		for _, y := range sources {
			for _, x := range sources {
				if x == y || bySrc[x] == bySrc[y] || !prec.Dominates(kbName(x), kbName(y)) {
					continue
				}
				if locked[y] {
					violations = append(violations, LockedViolation{Key: key, LockedBy: y, LockedValue: bySrc[y], Other: x, OtherValue: bySrc[x]})
					yielded[y] = true
					continue
				}
				// One drop per (loser, winner): the client keeps the line only
				// when every winner's region is withheld from the file.
				drops = append(drops, contract.DirectiveDrop{Key: key, Source: y, By: x})
				yielded[y] = true
			}
		}
		var left []DirectiveValue
		remaining := map[string]bool{}
		for _, src := range sources {
			if !yielded[src] {
				left = append(left, DirectiveValue{Value: bySrc[src], Source: src})
				remaining[bySrc[src]] = true
			}
		}
		if len(remaining) > 1 {
			directives = append(directives, DirectiveCollision{Key: key, Values: left})
		}
	}
	if len(collisions) > 0 || len(directives) > 0 || len(violations) > 0 {
		return contract.Manifest{}, &CollisionError{Collisions: collisions, Directives: directives, Locked: violations}
	}
	m := contract.MergeArtifacts(artifacts)
	m.DirectiveDrops = drops
	return m, nil
}

// WithoutDirectiveLines removes from the instructions of m the directive lines
// the merge dropped, and rehashes them. It runs AFTER VerifiedManifest, like
// WithoutSkillsLine: the signature covers the original hash and Apply trusts the
// Signed flag, so the rewrite keeps what verification left.
func WithoutDirectiveLines(m contract.Manifest, drops []contract.DirectiveDrop) contract.Manifest {
	if len(drops) == 0 {
		return m
	}
	keysBy := map[string]map[string]bool{}
	for _, d := range drops {
		if keysBy[d.Source] == nil {
			keysBy[d.Source] = map[string]bool{}
		}
		keysBy[d.Source][d.Key] = true
	}
	arts := append([]contract.Artifact(nil), m.Artifacts...)
	for i, a := range arts {
		keys := keysBy[a.Source]
		if a.Kind != "instructions" || len(keys) == 0 || len(a.Files) != 1 {
			continue
		}
		content := string(a.Files[0].Content)
		lines := strings.Split(content, "\n")
		drop := map[int]bool{}
		walkDirectives(content, func(line int, key, _ string) {
			if keys[key] {
				drop[line] = true
			}
		})
		if len(drop) == 0 {
			continue
		}
		kept := make([]string, 0, len(lines))
		for n, l := range lines {
			if !drop[n] {
				kept = append(kept, l)
			}
		}
		f := a.Files[0]
		f.Content = []byte(strings.Join(kept, "\n"))
		a.Files = []contract.ArtifactFile{f}
		a.ContentHash = contract.HashArtifactFiles(a.Files)
		a.ApprovalHash = contract.ApprovalHashFiles(a.Kind, a.Files)
		arts[i] = a
	}
	m.Artifacts = arts
	return m
}

// AncestorsAmong is, for each of names, the others among names it depends on.
func AncestorsAmong(names []string, prec Precedence) map[string][]string {
	var out map[string][]string
	for _, x := range names {
		for _, y := range names {
			if x != y && prec.Dominates(x, y) {
				if out == nil {
					out = map[string][]string{}
				}
				out[x] = append(out[x], y)
			}
		}
	}
	return out
}

// OrderSections is the one rule for the order of the KB regions of a block,
// applied wherever one is built or several are merged: the order given (binding
// order, else alphabetical), except that the regions of locked KBs come first
// (they hold over everything below them, unrelated KBs included) and that a
// KB's region always comes after its ancestors', which it overrides: the later,
// nearer text reads as the more specific. A region is locked when its text
// carries the lock marker, which a held KB's region on disk does too.
func OrderSections(secs []InstructionsSection, ancestors map[string][]string) []InstructionsSection {
	locked := false
	for _, s := range secs {
		locked = locked || contract.InstructionsLocked(s.Text)
	}
	if len(ancestors) == 0 && !locked {
		return secs
	}
	present := map[string]bool{}
	byName := map[string]InstructionsSection{}
	for _, s := range secs {
		present[s.Name] = true
		byName[s.Name] = s
	}
	out := make([]InstructionsSection, 0, len(secs))
	placed := map[string]bool{}
	var place func(s InstructionsSection)
	place = func(s InstructionsSection) {
		if placed[s.Name] {
			return
		}
		placed[s.Name] = true
		for _, a := range ancestors[s.Name] {
			if present[a] {
				place(byName[a])
			}
		}
		out = append(out, s)
	}
	for _, s := range secs {
		if contract.InstructionsLocked(s.Text) {
			place(s)
		}
	}
	for _, s := range secs {
		place(s)
	}
	return out
}

// InheritedSkillNamesMax caps the skill names the regions of the KBs a block
// holds by inheritance share, in all (decision 7 of kb-inheritance): without it
// five levels of 40 names would put 200 in one block, which is paid on every
// model call. Raised only by a measure.
const InheritedSkillNamesMax = 40

// WithInheritedSkillNames rewrites the `Skills:` line of the instructions of
// the inherited KBs (in the order given) to the names of the skills the
// manifest holds for each, sharing max names between them; what does not fit is
// counted as "+N more (kb_guide)" on the region that ran out, and a region with
// no skill loses the line. Like WithoutSkillsLine it runs AFTER VerifiedManifest
// and rehashes the content: the signature covers the original hash and Apply
// trusts the Signed flag.
func WithInheritedSkillNames(m contract.Manifest, inherited []string, max int) contract.Manifest {
	if len(inherited) == 0 {
		return m
	}
	names := map[string][]string{}
	for _, a := range m.Artifacts {
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok && a.Kind == "skill" {
			names[kb] = append(names[kb], a.Name)
		}
	}
	// The names come from the artifacts the client holds, never from the line the
	// server wrote (its own "+N more" counted skills this client may have dropped
	// as unmarked), so the overflow below is the only count the line carries.
	arts := append([]contract.Artifact(nil), m.Artifacts...)
	left := max
	for _, kb := range inherited {
		list := names[kb]
		sort.Strings(list)
		take := list
		more := 0
		if len(take) > left {
			more = len(take) - left
			take = take[:left]
		}
		left -= len(take)
		line := ""
		if len(take) > 0 || more > 0 {
			line = "Skills: " + strings.Join(take, ", ")
			if more > 0 {
				if len(take) > 0 {
					line += ", "
				}
				line += fmt.Sprintf("+%d more (kb_guide)", more)
			}
			line += ".\n"
		}
		for i, a := range arts {
			if a.Kind == "instructions" && a.Source == "kb:"+kb {
				arts[i] = withSkillsLine(a, line)
			}
		}
	}
	m.Artifacts = arts
	return m
}

// withSkillsLine replaces the `Skills:` line of a generated instructions
// artifact (the paragraph after the first blank line, as WithoutSkillsLine
// finds it) with line, or removes it when line is empty.
func withSkillsLine(a contract.Artifact, line string) contract.Artifact {
	if len(a.Files) != 1 {
		return a
	}
	text := string(a.Files[0].Content)
	head, rest, ok := strings.Cut(text, "\n\n")
	if !ok || !strings.HasPrefix(rest, "Skills: ") {
		return a
	}
	_, tail, ok := strings.Cut(rest, "\n")
	if !ok {
		return a
	}
	out := head + "\n\n" + line + tail
	if line == "" {
		out = head + "\n\n" + tail
	}
	f := a.Files[0]
	f.Content = []byte(out)
	a.Files = []contract.ArtifactFile{f}
	a.ContentHash = contract.HashArtifactFiles(a.Files)
	a.ApprovalHash = contract.ApprovalHashFiles(a.Kind, a.Files)
	return a
}

// NearestFirst orders KBs the way a shared budget is spent: a KB before every
// ancestor of it among names, then by name. The nearest KB of a lineage has the
// fewest KBs of it above it (prec.Dominates), whatever its name sorts like.
func NearestFirst(names []string, prec Precedence) []string {
	rank := make(map[string]int, len(names))
	for _, x := range names {
		for _, y := range names {
			if x != y && prec.Dominates(y, x) {
				rank[x]++
			}
		}
	}
	out := append([]string(nil), names...)
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i]] != rank[out[j]] {
			return rank[out[i]] < rank[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}
