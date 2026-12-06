package kb

import "gopkg.in/yaml.v3"

// Descent is what a KB lets its descendants' readers receive of it, as its
// settings.yaml `descent` says it: Full (the default) gives its rules and
// skills to whoever reads it, and nothing to whoever does not; Projected also
// gives its rules and its marked skills, never its pages, to a reader of a
// descendant who cannot read it. It is the ancestor's consent: whoever declares
// depends_on on a KB must not, by that alone, show its rules to non-readers.
type Descent string

const (
	DescentFull      Descent = "full"
	DescentProjected Descent = "projected"
)

// descentKey is the settings.yaml key that carries the descent.
const descentKey = "descent"

// Descent returns the descent the working copy's settings.yaml declares, Full
// when it declares none or a value it left out. It is for display; consumers
// read KB.Descent, which looks at the default branch only.
func (s Settings) Descent() Descent {
	if s.descent == "" {
		return DescentFull
	}
	return s.descent
}

// parseDescent checks the value of `descent`: a scalar, `full` or `projected`.
func parseDescent(v *yaml.Node) (Descent, string) {
	if v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
		switch Descent(v.Value) {
		case DescentFull, DescentProjected:
			return Descent(v.Value), ""
		}
	}
	return "", "must be full or projected; the key is ignored and the descent is full"
}

// DescentAt reads `descent` as committed on ref, like RelationsAt (the working
// copy is never read). An absent file or key, a value that is neither `full` nor
// `projected`, or a file that does not parse, is Full; a git failure is an
// error, never Full.
func (k *KB) DescentAt(ref string) (Descent, error) {
	r, err := k.relationsReadAt(ref)
	return r.descent, err
}

// Descent returns the KB's descent as committed on the remote's default branch
// (HEAD without a remote), memoized with Relations on the same commit. A git
// failure is an error, never Full: a caller that cannot tell must not project.
func (k *KB) Descent() (Descent, error) {
	r, err := k.relationsMemoized()
	return r.descent, err
}
