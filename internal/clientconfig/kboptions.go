package clientconfig

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// KBOption is the per-KB settings entry of `kb_options` (#1408). Every field
// is optional and a pointer where the zero value would differ from "unset":
// an absent key is the default, an explicit false is a choice. A new option is
// a new field here plus its own accessor and a line in isZero, so the entry
// stays open for it.
type KBOption struct {
	// Artifacts false stops sync from provisioning the KB's skills, subagents,
	// hooks and MCP descriptors, and removes the ones already installed. Absent
	// is true: artifacts are synced. Read it through Config.KBArtifacts.
	Artifacts *bool `yaml:"artifacts,omitempty"`
	// Access is "" or "write" (read-write, the default) or "read": the KB is
	// connected read-only on every provider that receives it (#1409). A scope
	// filter, not a security boundary. Read it through Config.KBAccess.
	Access string `yaml:"access,omitempty"`
	// Transversal true makes the KB's instructions and read access reach every
	// session of a provider in workspace scope, wherever the folder is bound;
	// its artifacts stay tied to a binding. Absent is false. Only the grouped
	// knowledge_bases layout carries it (yaml:"-": the flat kb_options layout is
	// a migration input and does not accept it). Read it through
	// Config.KBTransversal and Config.TransversalKBs.
	Transversal bool `yaml:"-"`
	// Trade true declares the KB the person's trade: what they bring to every
	// folder, below the place. Like a transversal KB its instructions and read
	// access reach every session of a provider in workspace scope, and unlike
	// one its artifacts reach every folder projection too, at the lowest rank (a
	// KB of the place wins a name they share). Exclusive with Transversal. Only
	// the grouped layout carries it. Read it through Config.KBTrade and
	// Config.TradeKBs.
	Trade bool `yaml:"-"`
	// TransversalOff and TradeOff are an explicit false, stored when the other
	// spelling of the KB sets the flag (option).
	TransversalOff bool `yaml:"-"`
	TradeOff       bool `yaml:"-"`
}

// The two values of KBOption.Access. Absent equals KBAccessWrite.
const (
	KBAccessRead  = "read"
	KBAccessWrite = "write"
)

// isZero reports whether the entry sets nothing, so it can be dropped.
func (o KBOption) isZero() bool {
	return o.Artifacts == nil && (o.Access == "" || o.Access == KBAccessWrite) && !o.Transversal && !o.Trade
}

// option is kb's entry as it applies with several servers: what the entry under
// kb leaves unset comes from the other spelling of the same KB, so an option
// survives a collision that starts or ends. For a bare name one server serves,
// the qualified entry wins where it sets the key: it was set for that server.
// With one server listed the two are one KB, and the stricter value wins: read,
// artifacts off, an explicit false of transversal or trade.
func (c *Config) option(kb string) KBOption {
	if bare, qualified, ok := c.twin(kb); ok {
		o, q := c.KBOptions[bare], c.KBOptions[qualified]
		m := o
		m.fill(q)
		if q.Access == KBAccessRead {
			m.Access = q.Access
		}
		if q.Artifacts != nil && !*q.Artifacts {
			m.Artifacts = q.Artifacts
		}
		m.Transversal = m.Transversal && !o.TransversalOff && !q.TransversalOff
		m.Trade = m.Trade && !o.TradeOff && !q.TradeOff
		return m
	}
	o := c.KBOptions[kb]
	if q, ok := c.winner(kb); ok {
		o = c.KBOptions[q]
		o.fill(c.KBOptions[kb])
		return o
	}
	o.fill(c.inherited(kb))
	return o
}

// winner is the qualified entry that wins over the bare kb's.
func (c *Config) winner(kb string) (string, bool) {
	if bare, qualified, ok := c.twin(kb); ok {
		return qualified, bare == kb
	}
	if _, _, ok := SplitQualified(kb); ok || len(c.Servers) < 2 {
		return "", false
	}
	if s := c.serversOf(kb); len(s) == 1 {
		return QualifiedName(s[0], kb), true
	}
	return "", false
}

// unset drops a key from the entry that wins over kb's, so that setting it on
// the bare name takes effect.
func (c *Config) unset(kb string, clear func(*KBOption)) {
	if q, ok := c.winner(kb); ok {
		if o, ok := c.KBOptions[q]; ok {
			clear(&o)
			c.setKBOption(q, o)
		}
	}
}

// inherited is what the other spellings of kb set.
func (c *Config) inherited(kb string) KBOption {
	var o KBOption
	if len(c.Servers) < 2 || len(c.KBOptions) == 0 {
		return o
	}
	var others []string
	if _, bare, ok := SplitQualified(kb); ok {
		others = []string{bare}
	} else {
		for _, s := range c.serversOf(kb) {
			others = append(others, QualifiedName(s, kb))
		}
	}
	for _, name := range others {
		o.fill(c.KBOptions[name])
	}
	return o
}

// fill takes from from what o leaves unset.
func (o *KBOption) fill(from KBOption) {
	if o.Artifacts == nil {
		o.Artifacts = from.Artifacts
	}
	if o.Access == "" {
		o.Access = from.Access
	}
	if !o.Transversal && !o.Trade {
		o.Transversal, o.Trade = from.Transversal && !o.TransversalOff, from.Trade && !o.TradeOff
	}
}

// KnownOf is the bare KB names server is known by.
func (c *Config) KnownOf(server string) []string {
	if c.serves != nil {
		return c.serves[server]
	}
	return c.serverCaches()[server].KnownKBs
}

// serversOf are the servers known to serve the bare name kb, or to hand it down.
func (c *Config) serversOf(kb string) []string {
	var out []string
	for _, s := range c.ServerNames() {
		if containsString(c.KnownOf(s), kb) || containsString(c.AncestorsOf(s), kb) {
			out = append(out, s)
		}
	}
	return out
}

// optionNames are the names an option may apply to: the keys of knowledge_bases,
// and with several servers the spelling each KB has now.
func (c *Config) optionNames() []string {
	seen := map[string]bool{}
	for key := range c.KBOptions {
		if key == "" {
			continue
		}
		seen[key] = true
		if len(c.Servers) < 2 {
			continue
		}
		if server, bare, ok := SplitQualified(key); ok {
			if s := c.serversOf(bare); len(s) == 1 && s[0] == server {
				seen[bare] = true
			}
		} else if s := c.serversOf(key); len(s) > 1 {
			for _, server := range s {
				seen[QualifiedName(server, key)] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// KBArtifacts reports whether kb's artifacts are synced. False only for an
// entry that says `artifacts: false`: a nil Config, an empty name, a missing
// entry and an absent key are all the default, true.
func (c *Config) KBArtifacts(kb string) bool {
	if c == nil || kb == "" {
		return true
	}
	o := c.option(kb)
	if o.Artifacts == nil {
		return true
	}
	return *o.Artifacts
}

// SetKBArtifacts sets kb's artifacts option. Turning it on removes the key, the
// entry once it holds nothing else and the map once empty, so the file stays
// clean and a sibling option in the same entry survives.
func (c *Config) SetKBArtifacts(kb string, on bool) {
	c.unset(kb, func(o *KBOption) { o.Artifacts = nil })
	o := c.KBOptions[kb]
	if on {
		o.Artifacts = nil
		if c.inherited(kb).Artifacts != nil {
			o.Artifacts = &on
		}
	} else {
		off := false
		o.Artifacts = &off
	}
	c.setKBOption(kb, o)
}

// KBAccess returns kb's access, KBAccessRead or KBAccessWrite (the default for
// a nil Config, an empty name, a missing entry and an absent key).
func (c *Config) KBAccess(kb string) string {
	if c == nil || kb == "" || c.option(kb).Access != KBAccessRead {
		return KBAccessWrite
	}
	return KBAccessRead
}

// SetKBAccess sets kb's access ("read" or "write"). Write removes the key, the
// entry once it holds nothing else and the map once empty.
func (c *Config) SetKBAccess(kb, access string) error {
	if access != KBAccessRead && access != KBAccessWrite {
		return fmt.Errorf("clientconfig: invalid access %q: want %q or %q", access, KBAccessRead, KBAccessWrite)
	}
	c.unset(kb, func(o *KBOption) { o.Access = "" })
	o := c.KBOptions[kb]
	o.Access = access
	if access == KBAccessWrite && c.inherited(kb).Access == "" {
		o.Access = ""
	}
	c.setKBOption(kb, o)
	return nil
}

// KBTransversal reports whether kb is declared transversal. False for a nil
// Config, an empty name, a missing entry and an absent key. It says nothing
// about a provider: TransversalKBs applies the scope rule.
func (c *Config) KBTransversal(kb string) bool {
	if c == nil || kb == "" {
		return false
	}
	return c.option(kb).Transversal
}

// SetKBTransversal sets kb's transversal flag. Off removes the key, the entry
// once it holds nothing else and the map once empty, so the file stays clean.
func (c *Config) SetKBTransversal(kb string, on bool) {
	c.unset(kb, func(o *KBOption) { o.Transversal, o.TransversalOff = false, false })
	o := c.KBOptions[kb]
	o.Transversal, o.TransversalOff = on, !on && c.inherited(kb).Transversal
	c.setKBOption(kb, o)
}

// KBTrade reports whether kb is declared a trade KB (see KBOption.Trade).
func (c *Config) KBTrade(kb string) bool {
	if c == nil || kb == "" {
		return false
	}
	return c.option(kb).Trade
}

// SetKBTrade sets kb's trade flag; off removes it like SetKBTransversal. It
// refuses a KB that is transversal: the two are exclusive.
func (c *Config) SetKBTrade(kb string, on bool) error {
	o := c.KBOptions[kb]
	if on && o.Transversal {
		return fmt.Errorf("clientconfig: %s is transversal: trade and transversal are exclusive (clear one first)", kb)
	}
	c.unset(kb, func(o *KBOption) { o.Trade, o.TradeOff = false, false })
	o.Trade, o.TradeOff = on, !on && c.inherited(kb).Trade
	c.setKBOption(kb, o)
	return nil
}

// DeclaredTradeKBs is the trade KBs provider declares, sorted, whatever the
// server mounts or holds; empty outside workspace scope.
func (c *Config) DeclaredTradeKBs(provider string) []string {
	if c == nil || c.WorkspaceScope(provider) != ScopeWorkspace {
		return nil
	}
	var flagged []string
	for _, kb := range c.optionNames() {
		if c.option(kb).Trade {
			flagged = append(flagged, kb)
		}
	}
	flagged = c.RunNames(flagged)
	sort.Strings(flagged)
	return flagged
}

// TradeKBs is DeclaredTradeKBs restricted to the KBs the server mounts and
// this run does not hold, as TransversalKBs does.
func (c *Config) TradeKBs(provider string) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, kb := range RoutedBinding(c.KnownKBs, c.DeclaredTradeKBs(provider)) {
		if !containsString(c.HeldKBs, kb) {
			out = append(out, kb)
		}
	}
	return out
}

// TransversalKBs returns the transversal KBs provider gets, sorted and
// deduplicated: none unless provider is in workspace scope (in provider scope
// the global catalogue already reaches every session, and providers.<p>.kbs is
// the person's own binding, which a flag must not widen), restricted to the KBs
// the server mounts when that list is known (RoutedBinding's rule) and without
// the ones this run holds (HeldKBs: the server could not mount them, so nothing
// is pulled for them). The single reader both the stdio bridge and sync use. A
// transversal KB is never added to a binding, and it is never an input of a
// lineage closure.
func (c *Config) TransversalKBs(provider string) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, kb := range RoutedBinding(c.KnownKBs, c.DeclaredTransversalKBs(provider)) {
		if !containsString(c.HeldKBs, kb) {
			out = append(out, kb)
		}
	}
	return out
}

// DeclaredTransversalKBs is TransversalKBs as the file says it, whatever the
// server mounts or holds: sorted, empty outside workspace scope. sync feeds it
// to heldKBs, which needs the KBs the server did not list.
func (c *Config) DeclaredTransversalKBs(provider string) []string {
	if c == nil || c.WorkspaceScope(provider) != ScopeWorkspace {
		return nil
	}
	var flagged []string
	for _, kb := range c.optionNames() {
		o := c.option(kb)
		// A trade KB reaches every session the way a transversal one does (its
		// instructions, its read access, its hold), and its artifacts too.
		if o.Transversal || o.Trade {
			flagged = append(flagged, kb)
		}
	}
	flagged = c.RunNames(flagged)
	sort.Strings(flagged)
	return flagged
}

// withoutExcluded is names minus the entries of exclude, order kept. A nil
// exclude returns names unchanged.
func withoutExcluded(names, exclude []string) []string {
	if len(exclude) == 0 {
		return names
	}
	var out []string
	for _, n := range names {
		if !containsString(exclude, n) {
			out = append(out, n)
		}
	}
	return out
}

// TransversalKBsFor is TransversalKBs minus the binding's Exclude: the KBs the
// folder of w gets. A trade KB is in it too (DeclaredTransversalKBs counts it).
// A nil w, and a derived binding (its Exclude is empty), change nothing.
func (c *Config) TransversalKBsFor(provider string, w *WorkspaceBinding) []string {
	if w == nil {
		return c.TransversalKBs(provider)
	}
	if w.Isolated {
		return nil
	}
	return withoutExcluded(c.TransversalKBs(provider), w.Exclude)
}

// TradeKBsFor is TradeKBs minus the binding's Exclude (see TransversalKBsFor).
func (c *Config) TradeKBsFor(provider string, w *WorkspaceBinding) []string {
	if w == nil {
		return c.TradeKBs(provider)
	}
	if w.Isolated {
		return nil
	}
	return withoutExcluded(c.TradeKBs(provider), w.Exclude)
}

// DeclaredTradeKBsFor is DeclaredTradeKBs minus the binding's Exclude, so a held
// trade KB the folder excludes keeps no file of the folder either.
func (c *Config) DeclaredTradeKBsFor(provider string, w *WorkspaceBinding) []string {
	if w == nil {
		return c.DeclaredTradeKBs(provider)
	}
	if w.Isolated {
		return nil
	}
	return withoutExcluded(c.DeclaredTradeKBs(provider), w.Exclude)
}

// ExcludedTradeOrTransversal are the entries of w.Exclude (in its order) that
// are, on this machine, a declared trade or transversal KB of provider: what the
// folder's override line names. Never a lineage name, never a name that matches
// nothing.
func (c *Config) ExcludedTradeOrTransversal(provider string, w WorkspaceBinding) []string {
	var out []string
	for _, x := range w.Exclude {
		if (containsString(c.DeclaredTradeKBs(provider), x) || containsString(c.DeclaredTransversalKBs(provider), x)) && !containsString(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// ExcludeMatches reports, for each entry of w.Exclude, whether it matches
// something this binding could receive: a KB of the stored closure or subtree of its
// own KBs (before Exclude is applied), a declared trade KB or a declared
// transversal KB. An entry that matches nothing is the person's typo or a
// leftover, and sync says so. The result is parallel to w.Exclude.
func (c *Config) ExcludeMatches(provider string, w WorkspaceBinding) []bool {
	out := make([]bool, len(w.Exclude))
	for i, x := range w.Exclude {
		switch {
		case containsString(c.DeclaredTradeKBs(provider), x), containsString(c.DeclaredTransversalKBs(provider), x):
			out[i] = true
		default:
			for _, own := range w.OwnKBs() {
				if containsString(c.Lineage(own).Closure, x) || (w.Subtree && containsString(c.derived.Subtree[own], x)) {
					out[i] = true
					break
				}
			}
		}
	}
	return out
}

// HeldTransversalKBs are the transversal KBs of provider that this run holds
// (HeldKBs): the ones whose region and lock entries sync carries forward.
func (c *Config) HeldTransversalKBs(provider string) []string {
	var out []string
	for _, kb := range c.DeclaredTransversalKBs(provider) {
		if containsString(c.HeldKBs, kb) {
			out = append(out, kb)
		}
	}
	return out
}

// RenameKBOption moves old's options (artifacts, access, transversal) to newName,
// as `kb rename` renames the KB. An entry newName already has wins and old's is
// dropped; with newName empty the entry is dropped, as `kb unmount` does. It
// reports whether old had an entry.
func (c *Config) RenameKBOption(old, newName string) bool {
	if c == nil || old == "" {
		return false
	}
	o, ok := c.KBOptions[old]
	if !ok {
		return false
	}
	_, taken := c.KBOptions[newName]
	c.setKBOption(old, KBOption{})
	if newName != "" && !taken {
		c.setKBOption(newName, o)
	}
	return true
}

// CopyKBOption gives to what from's entry sets and to's leaves unset.
func (c *Config) CopyKBOption(from, to string) {
	if o, ok := c.KBOptions[from]; ok {
		n := c.KBOptions[to]
		n.fill(o)
		c.setKBOption(to, n)
	}
}

// ReadOnlyKBs returns, sorted, the KBs whose access is "read".
func (c *Config) ReadOnlyKBs() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, k := range c.optionNames() {
		if c.option(k).Access == KBAccessRead {
			out = append(out, k)
		}
	}
	out = c.RunNames(out)
	sort.Strings(out)
	return out
}

// setKBOption stores o under kb, deleting an empty entry and an empty map.
func (c *Config) setKBOption(kb string, o KBOption) {
	// With several servers an explicit default is a choice.
	if o == (KBOption{}) || (len(c.Servers) < 2 && o.isZero()) {
		delete(c.KBOptions, kb)
		if len(c.KBOptions) == 0 {
			c.KBOptions = nil
		}
		return
	}
	if c.KBOptions == nil {
		c.KBOptions = map[string]KBOption{}
	}
	c.KBOptions[kb] = o
}

// validateKBOptions rejects an entry with no KB name. A name the server does
// not advertise is not an error: the KB may be mounted later (as Bind).
func (c *Config) validateKBOptions(path string) error {
	names := make([]string, 0, len(c.KBOptions))
	for k := range c.KBOptions {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if k == "" {
			return fmt.Errorf("clientconfig: %s: knowledge_bases has an entry with an empty KB name", path)
		}
		if c.KBOptions[k].Trade && c.KBOptions[k].Transversal {
			return fmt.Errorf("clientconfig: %s: knowledge_bases.%s sets both trade and transversal: they are exclusive, keep one", path, k)
		}
		if a := c.KBOptions[k].Access; a != "" && a != KBAccessRead && a != KBAccessWrite {
			return fmt.Errorf("clientconfig: %s: knowledge_bases.%s.access %q is not valid: the values are %q and %q (remove the key for %q)", path, k, a, KBAccessRead, KBAccessWrite, KBAccessWrite)
		}
	}
	return nil
}

// legacyTransversalWarnings names each `kb_options.<kb>.transversal` of the old
// flat layout: that layout does not carry the flag, so it is ignored, and the
// realignment drops it. A person who wrote it has nothing else telling them so.
func legacyTransversalWarnings(data []byte) []string {
	var doc struct {
		KBOptions map[string]map[string]yaml.Node `yaml:"kb_options"`
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return nil
	}
	var kbs []string
	for kb, o := range doc.KBOptions {
		if _, ok := o["transversal"]; ok {
			kbs = append(kbs, kb)
		}
	}
	sort.Strings(kbs)
	out := make([]string, len(kbs))
	for i, kb := range kbs {
		out[i] = fmt.Sprintf("kb_options.%s.transversal is ignored and the next sync drops it: the flag exists only under knowledge_bases.%s.transversal (set it with `cartographer client kb %s --transversal=true`)", kb, kb, kb)
	}
	return out
}

// legacyWarned remembers what Load already said in this process, so a command
// that loads the file several times says it once.
var legacyWarned sync.Map

// warnLegacyOnce prints the warnings of legacyTransversalWarnings to stderr, the
// one place every command that loads the client file passes through.
func warnLegacyOnce(path string, warnings []string) {
	for _, w := range warnings {
		line := "warning: " + path + ": " + strings.NewReplacer("\n", " ", "\r", " ").Replace(w)
		if _, dup := legacyWarned.LoadOrStore(line, true); !dup {
			fmt.Fprintln(os.Stderr, line)
		}
	}
}

// dropLegacyTransversal removes `transversal` from every entry of the flat
// `kb_options` map of root, in place, and returns the KB names it was on,
// sorted. The flat layout never accepted the flag; carrying it over with the
// move into knowledge_bases would activate it silently.
func dropLegacyTransversal(root *yaml.Node) []string {
	i := pairIndex(root, "kb_options")
	if i < 0 || root.Content[i+1].Kind != yaml.MappingNode {
		return nil
	}
	var done []string
	m := root.Content[i+1]
	for j := 0; j+1 < len(m.Content); j += 2 {
		e := m.Content[j+1]
		if e.Kind != yaml.MappingNode {
			continue
		}
		if k := pairIndex(e, "transversal"); k >= 0 {
			e.Content = append(e.Content[:k], e.Content[k+2:]...)
			done = append(done, m.Content[j].Value)
		}
	}
	sort.Strings(done)
	return done
}
