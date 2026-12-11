// Package settingschema describes a settings file's keys once, in code (D747):
// that description is rendered as comments inside the YAML file.
//
// A Schema is a registry table, not struct tags: the server config has raw and
// public struct pairs plus env and flag overrides, so tags would have to be
// duplicated. The packages that own a file declare its table (internal/config,
// internal/clientconfig) and a test there keeps the table and the structs in
// sync. Everything that shows a key to a human (the comments in the file, the
// generated config.example.yaml, later the config view) reads the same table.
//
// A comment the schema wrote is told from a person's by its text, so the table
// remembers the text a key has had. Editing a Description means appending the old
// one to Key.Previous; taking a key out means recording its last Description (and
// its Previous) in the Removed entry that retires it. Without them a file written
// by an earlier release keeps that release's comment for good, and the comment of
// a retired key lands on the next key. TestDescriptionsAreRecordedWhenTheyChange
// fails, with the line to add, when either is forgotten.
package settingschema

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Scope says where a key lives. KB marks the per-KB keys that belong to the KB
// rather than to one server's machine.
type Scope string

const (
	ScopeServer Scope = "server"
	ScopeKB     Scope = "kb"
	ScopeClient Scope = "client"
	// ScopeSurveyor marks the keys of a surveyor config file (internal/surveyorconfig).
	ScopeSurveyor Scope = "surveyor"
)

// Marker opens the block of commented-out, unset keys at the end of a mapping.
// Files written by earlier versions open it with "# --- available settings ---":
// isMarker recognises both, and a realignment rewrites the divider to this one.
const Marker = "# --- available settings: uncomment a key to set it ---"

// markerPrefix is what every divider the block ever had starts with.
const markerPrefix = "# --- available settings"

// wrapWidth is the width the comment lines of a key are wrapped at.
const wrapWidth = 76

// isMarker reports whether line is the divider of an available-settings block,
// in the current wording or in an older one.
func isMarker(line string) bool {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), markerPrefix)
	return ok && (rest == " ---" || strings.HasPrefix(rest, ":") && strings.HasSuffix(rest, " ---"))
}

// Key describes one YAML key. Path is dotted ("git.autocommit"); a segment
// ending in "[]" is a list of mappings ("kbs[].remote"). A list of mappings has
// one Key of its own, with the plain path ("kbs"), for the list itself.
type Key struct {
	Path        string
	Scope       Scope
	Type        string // "string", "bool", "int", "duration", "list", "map", ...
	Values      string // accepted values, free text; empty when any value of the type goes
	Default     string // YAML literal of the default: `""`, `true`, `30s`, `[]`
	Description string // one sentence
	Env         string // environment variable that overrides it
	Flag        string // command-line flag that overrides it
	Restart     bool   // a running process only picks it up after a restart
	Secret      bool   // the value must be redacted on display
	// Hidden keeps the key out of everything that shows keys to a person: the
	// comments written into the file, the available-settings block, the example
	// file and the config views. The table still lists it, so the guard that
	// compares the table to the file's struct passes. Clear it to turn the key on.
	Hidden bool
	// Example is a YAML value that shows how the key is written. An unset key is
	// listed with it, commented out and ready to uncomment (a map or a list in
	// block style, indented under the key); without one the line shows Default.
	// A scalar Example is also the value the generated example file sets; a map
	// or a list is only ever shown commented, so that file never configures what
	// would change behaviour (a token, a role).
	Example string
	// Previous lists the descriptions the key had in earlier releases, oldest
	// first. A comment the schema wrote above the key is recognised, and rewritten
	// to the current one, by any of them: without the old text a file keeps the
	// comment of the release that wrote it for good, because a comment that is not
	// the current one is taken for a person's. Changing Description therefore
	// means appending the old text here (the guard test names the fix). The notes
	// line under the description (Values, Default, Env, ...) is not part of it:
	// it is recognised whatever it said.
	Previous []string
}

// Schema is the ordered key table of one settings file. The order is the order
// keys are rendered in.
type Schema struct {
	Keys []Key
}

// Lookup returns the key with the given path.
func (s Schema) Lookup(path string) (Key, bool) {
	for _, k := range s.Keys {
		if k.Path == path {
			return k, true
		}
	}
	return Key{}, false
}

// Comment is the head comment of a set key: what it does, then one compact
// line with its values, default and how it can be overridden, as in
//
//	# Size after which the active log segment is rotated.
//	# Values: bytes; 0 keeps the default · Default: 67108864 · needs a restart
//
// The default is left out where it says nothing (an empty map or list). Each
// line starts with "# ".
func Comment(k Key) []string {
	return prefixed(describe(k, false))
}

// blockComment is the comment of a key listed in the available-settings block,
// without the leading "# ". The commented assignment under it shows the value to
// uncomment (assignLines), so the default is stated only when that line shows
// something else.
func blockComment(k Key) []string {
	return describe(k, k.Example == "" || sameValue(k.Example, k.Default))
}

func prefixed(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "# " + l
	}
	return out
}

// describe is the comment of a key without the leading "# ": the description,
// then the values and the notes on one line. defaultShown says the assignment
// line next to the comment already is the default.
func describe(k Key, defaultShown bool) []string {
	out := wrap(k.Description, wrapWidth)
	var notes []string
	if d := defaultText(k); d != "" && !defaultShown {
		notes = append(notes, "Default: "+d)
	}
	if k.Env != "" {
		notes = append(notes, "Env "+k.Env)
	}
	if k.Flag != "" {
		notes = append(notes, "flag "+k.Flag)
	}
	if k.Restart {
		notes = append(notes, "needs a restart")
	}
	if k.Secret {
		notes = append(notes, "secret: keep it out of version control")
	}
	// A note is never split across lines, and the " ·" that follows it stays with
	// it: \x01 is a space the wrapper does not break at.
	glue := strings.NewReplacer(" ", "\x01")
	var line string
	if k.Values != "" {
		line = "Values: " + k.Values
		if len(notes) > 0 {
			line += "\x01·"
		}
	}
	for i, n := range notes {
		if i == 0 && k.Values == "" {
			n = strings.ToUpper(n[:1]) + n[1:]
		}
		n = glue.Replace(n)
		if i < len(notes)-1 {
			n += "\x01·"
		}
		if line != "" {
			line += " "
		}
		line += n
	}
	if line == "" {
		return out
	}
	for _, l := range wrap(line, wrapWidth) {
		out = append(out, strings.ReplaceAll(l, "\x01", " "))
	}
	return out
}

// defaultText is the default as a person reads it: "none" for an empty string,
// nothing for an empty map or list (a key that is unset is simply absent), the
// YAML literal otherwise.
func defaultText(k Key) string {
	switch d := strings.TrimSpace(k.Default); d {
	case `""`:
		return "none"
	case "{}", "[]":
		return ""
	default:
		return d
	}
}

func sameValue(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// legacyComment is the head comment earlier versions generated: the description,
// the values, then one sentence per default, variable, flag and note. It is only
// recognised, never written: a realignment turns it into Comment.
func legacyComment(k Key) []string {
	var out []string
	out = append(out, wrap(k.Description, wrapWidth)...)
	if k.Values != "" {
		out = append(out, wrap("Values: "+k.Values, wrapWidth)...)
	}
	out = append(out, legacyMeta(k)...)
	return prefixed(out)
}

func legacyMeta(k Key) []string {
	meta := []string{"Default: " + k.Default + "."}
	if k.Env != "" {
		meta = append(meta, "Env: "+k.Env+".")
	}
	if k.Flag != "" {
		meta = append(meta, "Flag: "+k.Flag+".")
	}
	if k.Restart {
		meta = append(meta, "Needs a restart.")
	}
	if k.Secret {
		meta = append(meta, "Secret: keep it out of version control.")
	}
	return wrap(strings.Join(meta, " "), wrapWidth)
}

// isGenerated reports whether c, a head comment as the parser hands it over,
// is the one the schema writes for k, in the current wording or an earlier one.
// A leading blank line is not part of it (Render adds one; the parser drops it).
// The previous layout of the current description is recognised whatever its
// Values line said then: that text is the one the schema edits most, and a
// comment that differs only there is still the schema's. A description the key
// had in an earlier release (Previous) is recognised in either layout with
// whatever notes line it carried (wroteEarlier).
func isGenerated(c string, k Key) bool {
	c = strings.TrimLeft(c, "\n")
	if c == strings.Join(Comment(k), "\n") || c == strings.Join(legacyComment(k), "\n") {
		return true
	}
	lines := strings.Split(c, "\n")
	desc := prefixed(wrap(k.Description, wrapWidth))
	if len(lines) >= len(desc) && slices.Equal(lines[:len(desc)], desc) {
		rest := lines[len(desc):]
		if len(rest) > 0 && strings.HasPrefix(rest[0], "# Values: ") {
			i := 1
			for i < len(rest) && !strings.HasPrefix(rest[i], "# Default: ") {
				i++
			}
			if slices.Equal(rest[i:], prefixed(legacyMeta(k))) {
				return true
			}
		}
	}
	return wroteEarlier(lines, k.Previous)
}

// wording is the lines a description is written as above a key.
func wording(description string) []string { return prefixed(wrap(description, wrapWidth)) }

// wroteEarlier reports whether lines, a whole head comment, is what the schema
// wrote for a key that had one of descs as its description: those lines, then
// the notes line in either layout, as it was at the time. The notes are not
// compared with the key's current ones, because Values, Default, Env and flag
// change with the description (a default moves with the text that explains it);
// they only have to be notes: a line a person added is not.
func wroteEarlier(lines, descs []string) bool {
	for _, d := range descs {
		w := wording(d)
		if len(w) > 0 && len(lines) >= len(w) && slices.Equal(lines[:len(w)], w) && isNotes(lines[len(w):]) {
			return true
		}
	}
	return false
}

// valueExpr is a Default as the schema prints it: a YAML literal, which holds a
// space only between quotes or brackets.
const valueExpr = `(?:"[^"]*"|\[[^\]]*\]|\{[^}]*\}|\S+)`

var (
	// notesRe is one note of the compact layout (describe), the first one
	// capitalised when no Values precede it.
	notesRe = regexp.MustCompile(`^(?:[Dd]efault: ` + valueExpr + `|[Ee]nv \S+(?:, \S+)*|[Ff]lag \S+|[Nn]eeds a restart|[Ss]ecret: keep it out of version control)$`)
	// legacyNotesRe is the whole notes text of the first layout (legacyComment):
	// Values, then one sentence for each of default, variable, flag and notes.
	legacyNotesRe = regexp.MustCompile(`^(?:Values: \S.*? )?Default: ` + valueExpr + `\.(?: Env: \S+(?:, \S+)*\.)?(?: Flag: \S+\.)?(?: Needs a restart\.)?(?: Secret: keep it out of version control\.)?$`)
)

// isNotes reports whether lines, comment lines with their "# ", are what the
// schema writes under a description: nothing, the notes line of the current
// layout (Values, then notes joined by " · ") or the sentences of the first one.
// The lines are joined first: the wrapping only ever breaks at a space.
func isNotes(lines []string) bool {
	if len(lines) == 0 {
		return true
	}
	words := make([]string, len(lines))
	for i, l := range lines {
		w, ok := strings.CutPrefix(l, "# ")
		if !ok || strings.TrimSpace(w) == "" {
			return false
		}
		words[i] = strings.TrimSpace(w)
	}
	text := strings.Join(words, " ")
	if legacyNotesRe.MatchString(text) {
		return true
	}
	parts := strings.Split(text, " · ")
	for i, p := range parts {
		if i == 0 && strings.HasPrefix(p, "Values: ") && len(p) > len("Values: ") {
			continue
		}
		if !notesRe.MatchString(p) {
			return false
		}
	}
	return true
}

func wrap(text string, width int) []string {
	var lines []string
	cur := ""
	for _, w := range strings.Fields(text) {
		if cur != "" && len(cur)+1+len(w) > width {
			lines = append(lines, cur)
			cur = w
			continue
		}
		if cur != "" {
			cur += " "
		}
		cur += w
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

// node is the key table as a tree, to walk a YAML mapping against it.
type node struct {
	name   string
	key    *Key
	list   bool
	kids   []*node
	byName map[string]*node
}

func (n *node) child(name string) *node {
	if c, ok := n.byName[name]; ok {
		return c
	}
	c := &node{name: name, byName: map[string]*node{}}
	n.kids = append(n.kids, c)
	n.byName[name] = c
	return c
}

func (s Schema) tree() *node { return s.treeOf(false) }

// treeOf is the key table as a tree; withHidden also lists the Hidden keys,
// which a file may hold without being wrong (Unknown).
func (s Schema) treeOf(withHidden bool) *node {
	root := &node{byName: map[string]*node{}}
	for i := range s.Keys {
		if s.Keys[i].Hidden && !withHidden {
			continue
		}
		n := root
		for _, seg := range strings.Split(s.Keys[i].Path, ".") {
			list := strings.HasSuffix(seg, "[]")
			n = n.child(strings.TrimSuffix(seg, "[]"))
			n.list = n.list || list
		}
		n.key = &s.Keys[i]
	}
	return root
}

// Render completes the YAML document doc against the schema, in place:
//
//   - a known key that carries no comment yet gets its Comment as head comment;
//     a comment the user wrote is never touched;
//   - at the end of every mapping outside a list the keys that are not set are
//     listed, commented out and documented, under Marker. The block is rebuilt
//     from what it holds: lines the user edited stay as they are, a key that is
//     now set leaves the block, a new schema key joins it.
//
// Unknown keys are left alone. Rendering twice yields the same document.
func (s Schema) Render(doc *yaml.Node) {
	root := docMapping(doc)
	if root == nil {
		return
	}
	// Set apart by a blank line, a block above the first key is the head
	// comment of the document, not of the key.
	if doc.Kind == yaml.DocumentNode {
		var moved string
		doc.HeadComment, moved = cutBlock(doc.HeadComment)
		if moved != "" {
			doc.FootComment = joinComments(doc.FootComment, moved)
		}
	}
	liftHeadBlocks(doc, root)
	s.homeBlocks(doc)
	s.walk(doc, root, s.tree(), true)
	adoptTrailingNote(doc, root)
}

// liftHeadBlocks runs before homeBlocks. A person who writes a key below an
// available-settings block makes the parser read the block as that key's head
// comment, where homeBlocks does not look, and a second block was appended.
// From its first divider on, a head comment goes to the foot of the previous
// key of the mapping (the foot of the document when the key is the first), the
// place homeBlocks reads; the text before the divider stays as the key's note.
func liftHeadBlocks(doc, m *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		var moved string
		k.HeadComment, moved = cutBlock(k.HeadComment)
		if moved != "" {
			dst := &doc.FootComment
			if i > 0 {
				dst = &m.Content[i-2].FootComment
			}
			*dst = joinComments(*dst, moved)
		}
		switch v.Kind {
		case yaml.MappingNode:
			liftHeadBlocks(doc, v)
		case yaml.SequenceNode:
			for _, e := range v.Content {
				if e.Kind == yaml.MappingNode {
					liftHeadBlocks(doc, e)
				}
			}
		}
	}
}

// cutBlock splits a comment at its first divider: the text before it, and the
// block from the divider on. The cut starts at the divider: what is above it,
// glued or not, stays; a note glued below the block's last line goes with it.
func cutBlock(c string) (before, block string) {
	lines := strings.Split(c, "\n")
	at := slices.IndexFunc(lines, isMarker)
	if at < 0 {
		return c, ""
	}
	return strings.Trim(strings.Join(lines[:at], "\n"), "\n"), strings.Trim(strings.Join(lines[at:], "\n"), "\n")
}

// adoptTrailingNote moves a note that ends the file, right after a mapping that
// carries a block of unset settings, to the end of the document, where the next
// parse reads it. The parser hangs the note on the key of that mapping; the
// emitter writes it under the block with no blank line, and the next parse takes
// it for the text at the end of the document, which the emitter sets apart: the
// file changed on the second pass and was stable from the third.
func adoptTrailingNote(doc, root *yaml.Node) {
	n := len(root.Content)
	if n < 2 || doc.Kind != yaml.DocumentNode {
		return
	}
	key, val := root.Content[n-2], root.Content[n-1]
	note := strings.Trim(key.FootComment, "\n")
	if note == "" {
		return
	}
	held := false
	for _, t := range tailNodes(val) {
		_, _, ok := splitBlock(t.FootComment)
		held = held || ok
	}
	if !held {
		return
	}
	key.FootComment = ""
	if doc.FootComment == "" {
		doc.FootComment = note
		return
	}
	doc.FootComment = joinComments(note, doc.FootComment)
}

func docMapping(doc *yaml.Node) *yaml.Node {
	if doc.Kind == 0 {
		doc.Kind = yaml.DocumentNode
	}
	if doc.Kind != yaml.DocumentNode {
		return nil
	}
	if len(doc.Content) == 0 {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	return doc.Content[0]
}

func (s Schema) walk(doc, m *yaml.Node, t *node, block bool) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		c := t.byName[k.Value]
		if c == nil {
			continue
		}
		documentKey(m, i, c, !block)
		switch {
		case v.Kind == yaml.MappingNode && len(c.kids) > 0 && !c.list:
			s.walk(doc, v, c, true)
		case v.Kind == yaml.SequenceNode && c.list:
			for _, e := range v.Content {
				if e.Kind == yaml.MappingNode {
					s.walk(doc, e, c, false)
				}
			}
		}
	}
	if block {
		applyBlock(doc, m, t)
	}
}

// commentKey gives the i-th key of m its Comment, unless it already carries a
// comment of the user's. A comment the schema wrote in an earlier wording is
// rewritten to the current one. The comment above the first key of a list entry
// belongs to the entry: the parser hangs it on the mapping, above the dash.
func commentKey(m *yaml.Node, i int, c *node, entry bool) {
	k, v := m.Content[i], m.Content[i+1]
	if c.key == nil || k.LineComment != "" || v.LineComment != "" {
		return
	}
	head := &k.HeadComment
	if i == 0 && entry {
		head = &m.HeadComment
	}
	if *head == "" && k.HeadComment == "" || *head != "" && isGenerated(*head, *c.key) {
		*head = strings.Join(Comment(*c.key), "\n")
	}
}

// documentKey documents the i-th key of m and sets it apart from the one before.
func documentKey(m *yaml.Node, i int, c *node, entry bool) {
	commentKey(m, i, c, entry)
	spaceKey(m, i, c)
}

// spaceKey puts a blank line above the i-th key of m, and above its comment when
// it has one: every known key but the first of its mapping is set apart from the
// one before. The blank line is a leading newline in the head comment, which the
// emitter writes as an empty line; the parser drops it, so it is put back on
// every render. A key that only groups others carries no comment, and gets the
// bare newline. The text of a comment a person wrote is not touched.
func spaceKey(m *yaml.Node, i int, c *node) {
	if i == 0 {
		return
	}
	k := m.Content[i]
	switch {
	case k.HeadComment == "":
		if c.key == nil && len(c.kids) > 0 {
			k.HeadComment = "\n"
		}
	case !strings.HasPrefix(k.HeadComment, "\n"):
		k.HeadComment = "\n" + k.HeadComment
	}
}

// CommentEntry documents the keys of a list entry mapping m (an entry of the
// list at listPath, for example "kbs") that carry no comment yet. It is what a
// writer that appends one entry calls, without rendering the whole file.
func (s Schema) CommentEntry(m *yaml.Node, listPath string) {
	t := s.tree()
	for _, seg := range strings.Split(listPath, ".") {
		if t = t.byName[seg]; t == nil {
			return
		}
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if c := t.byName[m.Content[i].Value]; c != nil {
			documentKey(m, i, c, true)
		}
	}
}

// CommentKey documents the one key of mapping m named key, whose schema path is
// path ("kbs[].name"), when it carries no comment yet.
func (s Schema) CommentKey(m *yaml.Node, key, path string) {
	t := s.tree()
	for _, seg := range strings.Split(path, ".") {
		if t = t.byName[strings.TrimSuffix(seg, "[]")]; t == nil {
			return
		}
	}
	if i := pairIdx(m, key); i >= 0 {
		documentKey(m, i, t, false)
	}
}

func pairIdx(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

var entryRe = regexp.MustCompile(`^# ([A-Za-z_][A-Za-z0-9_]*):`)

// splitBlock cuts a foot comment at the divider, in either wording: what the
// user wrote before it, and the block lines after it.
func splitBlock(foot string) (user string, block []string, found bool) {
	lines := strings.Split(foot, "\n")
	for i, l := range lines {
		if isMarker(l) {
			return strings.TrimRight(strings.Join(lines[:i], "\n"), "\n"), lines[i+1:], true
		}
	}
	return foot, nil, false
}

// blockSeg is one available-settings block as a foot comment holds it: its
// divider line as written, and the lines after it up to the next divider.
type blockSeg struct {
	divider string
	lines   []string
}

// splitSegments cuts a foot comment at every divider: what precedes the first is
// the text of a person, each divider opens a block.
func splitSegments(foot string) (user string, segs []blockSeg) {
	var userLines []string
	for _, l := range strings.Split(foot, "\n") {
		switch {
		case isMarker(l):
			segs = append(segs, blockSeg{divider: l})
		case len(segs) == 0:
			userLines = append(userLines, l)
		default:
			segs[len(segs)-1].lines = append(segs[len(segs)-1].lines, l)
		}
	}
	return strings.Trim(strings.Join(userLines, "\n"), "\n"), segs
}

func joinSegs(user string, segs []blockSeg) string {
	var parts []string
	if user != "" {
		parts = append(parts, user)
	}
	for _, sg := range segs {
		parts = append(parts, strings.TrimRight(strings.Join(append([]string{sg.divider}, sg.lines...), "\n"), "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// blockOwner is a mapping that carries an available-settings block: the root,
// and every mapping of a known key that has keys of its own.
type blockOwner struct {
	t       *node
	root    bool
	home    *yaml.Node   // where applyBlock reads its block
	holders []*yaml.Node // where the parser may have left it
	claimed []blockSeg
	notes   []string // text that came with the blocks from another node
}

// homeBlocks moves every available-settings block to where applyBlock reads it:
// the foot of the last key of the mapping the block lists, the foot of the
// document for the root. The parser does not hand a comment back where the
// emitter wrote it. A block written under a key whose value is a block list or
// mapping comes back as the foot of the last node of that value (the last key of
// the last list entry), or of the document when nothing follows; read from the
// keys of the mapping alone, it was taken for the block of an outer mapping, or
// moved into the list entry on every render.
//
// Each block is given to one mapping: the innermost, among those whose end it
// can be the foot of, that lists its keys. A block that lists keys the inner
// mapping does not have, but another mapping does, is left for that one; the
// root takes whatever is left.
func (s Schema) homeBlocks(doc *yaml.Node) {
	root := docMapping(doc)
	if root == nil {
		return
	}
	t := s.tree()
	names := map[string]bool{}
	var collect func(n *node)
	collect = func(n *node) {
		for _, c := range n.kids {
			names[c.name] = true
			collect(c)
		}
	}
	collect(t)

	// The owners, inner ones first.
	tail := tailNodes(root)
	var owners []*blockOwner
	var walk func(m *yaml.Node, t *node, owner bool)
	walk = func(m *yaml.Node, t *node, owner bool) {
		for i := 0; i+1 < len(m.Content); i += 2 {
			c := t.byName[m.Content[i].Value]
			if c == nil {
				continue
			}
			switch v := m.Content[i+1]; {
			case v.Kind == yaml.MappingNode && len(c.kids) > 0 && !c.list:
				walk(v, c, true)
			case v.Kind == yaml.SequenceNode && c.list:
				for _, e := range v.Content {
					if e.Kind == yaml.MappingNode {
						walk(e, c, false)
					}
				}
			}
		}
		if !owner {
			return
		}
		o := &blockOwner{t: t, root: m == root, home: doc}
		if !o.root {
			if len(m.Content) < 2 {
				return
			}
			o.home = m.Content[len(m.Content)-2]
		}
		o.holders = blockHolders(doc, m, o.root || slices.Contains(tail, m))
		owners = append(owners, o)
	}
	walk(root, t, true)

	// Every block found at a holder is given to the first owner that takes it.
	type slot struct {
		user string
		segs []blockSeg
		to   []int // owner of each block, -1 while nobody has taken it
	}
	slots := map[*yaml.Node]*slot{}
	for oi, o := range owners {
		for _, h := range o.holders {
			sl := slots[h]
			if sl == nil {
				sl = &slot{}
				sl.user, sl.segs = splitSegments(h.FootComment)
				sl.to = make([]int, len(sl.segs))
				for i := range sl.to {
					sl.to[i] = -1
				}
				slots[h] = sl
			}
			for i, sg := range sl.segs {
				if sl.to[i] < 0 && (o.root || o.t.claims(sg, names)) {
					sl.to[i] = oi
				}
			}
		}
	}
	for oi, o := range owners {
		for _, h := range o.holders {
			sl := slots[h]
			for i, sg := range sl.segs {
				if sl.to[i] != oi {
					continue
				}
				o.claimed = append(o.claimed, sg)
				if i == 0 && sl.user != "" && h != o.home {
					// The text written above the block is the mapping's too: the two
					// were one comment, and move together.
					o.notes = append(o.notes, sl.user)
					sl.user = ""
				}
			}
		}
	}

	// What is not taken stays where it is. A holder is only rewritten when it
	// held a block that was taken.
	for h, sl := range slots {
		var keep []blockSeg
		taken := false
		for i, sg := range sl.segs {
			if sl.to[i] < 0 {
				keep = append(keep, sg)
			} else {
				taken = true
			}
		}
		if taken {
			h.FootComment = joinSegs(sl.user, keep)
		}
	}
	for _, o := range owners {
		if len(o.claimed) == 0 {
			continue
		}
		merged := blockSeg{divider: o.claimed[0].divider}
		for i, sg := range o.claimed {
			if i > 0 {
				merged.lines = append(merged.lines, "")
			}
			merged.lines = append(merged.lines, trimBlank(sg.lines)...)
		}
		foot := o.home.FootComment
		for _, n := range append(o.notes, joinSegs("", []blockSeg{merged})) {
			foot = joinComments(foot, n)
		}
		o.home.FootComment = foot
	}
}

// claims reports whether the block sg lists the keys of the mapping t: it names
// at least one of them, or names no key at all, or names only keys that no
// mapping of the schema has (a key the schema dropped).
func (t *node) claims(sg blockSeg, names map[string]bool) bool {
	listed, known := false, false
	for _, l := range sg.lines {
		m := entryRe.FindStringSubmatch(l)
		if m == nil || m[1][0] >= 'A' && m[1][0] <= 'Z' {
			// "# Values: ..." and the like are description lines, not keys.
			continue
		}
		if t.byName[m[1]] != nil {
			return true
		}
		known = known || names[m[1]]
		listed = true
	}
	return !listed || !known
}

// blockHolders lists, in the order they are written in the file, the nodes that
// can carry a block of the mapping m: its keys, the nodes along the end of the
// value of its last key, and the document when nothing follows m.
func blockHolders(doc, m *yaml.Node, withDoc bool) []*yaml.Node {
	var hs []*yaml.Node
	if n := len(m.Content); n >= 2 {
		for i := 0; i < n-2; i += 2 {
			hs = append(hs, m.Content[i])
		}
		tail := tailNodes(m.Content[n-1])
		for i := len(tail) - 1; i >= 0; i-- {
			hs = append(hs, tail[i])
		}
		hs = append(hs, m.Content[n-2])
	}
	if withDoc {
		hs = append(hs, doc)
	}
	return hs
}

// tailNodes lists, from the outside in, the nodes at the end of the value n: n,
// and for a block mapping its last key and its last value, for a block list its
// last entry, and so on down. A comment written after n is read back as the foot
// of one of them.
func tailNodes(n *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	for n != nil && n.Kind != yaml.AliasNode {
		out = append(out, n)
		if n.Style&yaml.FlowStyle != 0 {
			break
		}
		switch {
		case n.Kind == yaml.MappingNode && len(n.Content) >= 2:
			out = append(out, n.Content[len(n.Content)-2])
			n = n.Content[len(n.Content)-1]
		case n.Kind == yaml.SequenceNode && len(n.Content) > 0:
			n = n.Content[len(n.Content)-1]
		default:
			n = nil
		}
	}
	return out
}

// group is one key of an available-settings block as a file holds it: the
// description lines above its assignment, and the assignment (the line "# key:"
// and the indented lines that continue it).
type group struct {
	name string
	desc []string
	body []string
}

func applyBlock(doc, m *yaml.Node, t *node) {
	isRoot := doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 && doc.Content[0] == m

	// Take the block out of wherever the parser put it: the last key's foot
	// comment, or, at the root, the document's.
	var old []string
	take := func(n *yaml.Node) {
		if user, block, ok := splitBlock(n.FootComment); ok {
			n.FootComment = strings.TrimLeft(user, "\n")
			old = append(old, block...)
		}
	}
	for i := 0; i < len(m.Content); i += 2 {
		take(m.Content[i])
	}
	if isRoot {
		take(doc)
	}

	present := map[string]bool{}
	for i := 0; i < len(m.Content); i += 2 {
		present[m.Content[i].Value] = true
	}
	// A root key a person (or an earlier version) already wrote commented,
	// outside the block, is not listed in the block again (#2723).
	var outside map[string]bool
	if isRoot {
		outside = map[string]bool{}
		commentedKeys(doc, outside)
	}

	// Read the block back into groups. A blank line ends a group; an indented
	// comment line, or a bare "#", continues the one before it. What is not a
	// known key stays as it was, after the keys.
	var kept []group
	var pending []string
	cur := -1
	for _, l := range old {
		if strings.TrimSpace(l) == "" {
			cur = -1
			pending = append(pending, "")
			continue
		}
		if mm := entryRe.FindStringSubmatch(l); mm != nil && t.byName[mm[1]] != nil {
			kept = append(kept, group{name: mm[1], desc: trimBlank(pending), body: []string{l}})
			cur, pending = len(kept)-1, nil
			continue
		}
		if cur >= 0 && len(pending) == 0 && (strings.HasPrefix(l, "#  ") || strings.TrimRight(l, " ") == "#") {
			kept[cur].body = append(kept[cur].body, l)
			continue
		}
		pending = append(pending, l)
	}

	// One blank line between keys. A key as the schema would list it now is
	// listed that way (a file written by an earlier version gains the new
	// layout); one a person edited stays as written.
	var lines []string
	add := func(group []string) {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, group...)
	}
	seen := map[string]bool{}
	for _, g := range kept {
		if present[g.name] || seen[g.name] {
			continue
		}
		// A copy of a key that is also commented outside the block, as the
		// schema generates it, converges away; an edited copy stays.
		if outside[g.name] && sameLines(append(append([]string(nil), g.desc...), g.body...), unsetLines(t.byName[g.name], 0)) {
			continue
		}
		seen[g.name] = true
		add(settle(t.byName[g.name], g))
	}
	for _, c := range t.kids {
		if present[c.name] || seen[c.name] || outside[c.name] {
			continue
		}
		add(unsetLines(c, 0))
	}
	if rest := trimBlank(pending); len(rest) > 0 {
		add(rest)
	}
	if len(lines) == 0 {
		return
	}
	block := Marker + "\n\n" + strings.Join(lines, "\n")

	if isRoot {
		doc.FootComment = joinComments(doc.FootComment, block)
		return
	}
	if len(m.Content) == 0 {
		return
	}
	// The foot comment of the last key opens with a blank line, which sets the
	// block apart from the keys above it (the parser drops it, take rebuilds it).
	last := m.Content[len(m.Content)-2]
	last.FootComment = "\n" + joinComments(last.FootComment, block)
}

// commentedKeys collects into out the names of the keys the comments around the
// root mapping open as "# key:" at the left margin, leaving out what follows an
// available-settings divider (the block, not a person's text). The parser hands
// a comment back without its indentation, so a comment inside a nested mapping
// cannot be told from a root one: only the comments of the document, of the
// root keys, of their values and of the items of a list are read, which can
// miss a root comment that trails a nested mapping, never hide a key because of
// a nested line.
func commentedKeys(doc *yaml.Node, out map[string]bool) {
	scan := func(n *yaml.Node) {
		for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
			user, _, _ := splitBlock(c)
			for _, l := range strings.Split(user, "\n") {
				if mm := entryRe.FindStringSubmatch(l); mm != nil && mm[1][0] >= 'a' && mm[1][0] <= 'z' {
					out[mm[1]] = true
				}
			}
		}
	}
	scan(doc)
	m := docMapping(doc)
	if m == nil {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		scan(m.Content[i])
		v := m.Content[i+1]
		if v.Kind == yaml.AliasNode {
			continue
		}
		scan(v)
		if v.Kind == yaml.SequenceNode {
			for _, it := range v.Content {
				if it.Kind != yaml.AliasNode {
					scan(it)
				}
			}
		}
	}
}

// trimBlank drops the blank lines at both ends of lines.
func trimBlank(lines []string) []string {
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// settle decides how a key found in a block is listed again. When the person
// left it as a schema generated it, in this version's layout or an earlier one,
// it is listed as the schema generates it now. When the assignment was edited,
// the whole key stays as written.
func settle(c *node, g group) []string {
	user := append(append([]string(nil), g.desc...), g.body...)
	if sameLines(user, unsetLines(c, 0)) {
		return unsetLines(c, 0)
	}
	if leaf(c) {
		if sameLines(g.body, assignLines(c, "")) || sameLines(g.body, legacyAssignLines(c, "")) {
			return append(settleDesc(c, g.desc), assignLines(c, "")...)
		}
		return user
	}
	if sameLines(user, legacyUnsetLines(c, 0)) {
		return unsetLines(c, 0)
	}
	return user
}

// settleDesc is the text above an unedited assignment, listed again. The
// description the schema generated, in this wording or an older one, is written
// as the schema generates it now; every other line is a person's and stays where
// it is, above, below or inside it. When no generated description is found as it
// was written, the lines are a person's own (an edited description, a note on a
// key they left bare) and are kept whole.
func settleDesc(c *node, desc []string) []string {
	if c.key == nil {
		return desc
	}
	if len(trimBlank(desc)) == 0 {
		return prefixed(blockComment(*c.key))
	}
	if b, e, ok := generatedRun(desc, *c.key); ok {
		out := append([]string(nil), desc[:b]...)
		out = append(out, prefixed(blockComment(*c.key))...)
		return append(out, desc[e:]...)
	}
	return desc
}

// maxNotesLines bounds the lines generatedRun reads after an earlier
// description: the notes of a key are a few lines, never a paragraph.
const maxNotesLines = 12

// generatedRun finds the longest run desc[b:e] that isGeneratedBlock accepts,
// the earliest of equal length. It tries only the runs a generated description
// can form, from each line it can start at, never every run: settleDesc formats
// a posted client report and a KB's settings file at mount, and the search over
// every run was cubic in the length of the comment.
func generatedRun(desc []string, k Key) (b, e int, ok bool) {
	d := prefixed(wrap(k.Description, wrapWidth))
	meta := prefixed(legacyMeta(k))
	forms := [][]string{Comment(k), legacyComment(k), prefixed(blockComment(k))}
	consider := func(from, to int) {
		if to <= from || (ok && (to-from < e-b || (to-from == e-b && from >= b))) {
			return
		}
		if isGeneratedBlock(strings.Join(desc[from:to], "\n"), k) {
			b, e, ok = from, to, true
		}
	}
	for s := range desc {
		// isGenerated ignores the blank lines above a description, so the run
		// that also takes them in is the longer match.
		above := s
		for above > 0 && desc[above-1] == "" {
			above--
		}
		for _, f := range forms {
			if len(f) > 0 && s+len(f) <= len(desc) && slices.Equal(desc[s:s+len(f)], f) {
				consider(above, s+len(f))
				consider(s, s+len(f))
			}
		}
		// A description the key had in an earlier release, with the notes it
		// carried: the longest run the notes grammar accepts after it.
		for _, p := range k.Previous {
			w := wording(p)
			if len(w) == 0 || s+len(w) > len(desc) || !slices.Equal(desc[s:s+len(w)], w) {
				continue
			}
			for e := s + len(w); e <= len(desc) && e <= s+len(w)+maxNotesLines; e++ {
				consider(above, e)
				consider(s, e)
			}
		}
		// The older layout: the description, "# Values: " and its lines, then
		// the meta lines from the first "# Default: " on.
		v := s + len(d)
		if v >= len(desc) || !slices.Equal(desc[s:v], d) || !strings.HasPrefix(desc[v], "# Values: ") {
			continue
		}
		end := v + 1
		for end < len(desc) && !strings.HasPrefix(desc[end], "# Default: ") {
			end++
		}
		if len(meta) > 0 {
			end += len(meta)
		}
		if end <= len(desc) {
			consider(above, end)
			consider(s, end)
		}
	}
	return b, e, ok
}

// isGeneratedBlock reports whether c, comment lines with their "# ", is what the
// schema writes above k in the available-settings block, or anywhere else
// (isGenerated).
func isGeneratedBlock(c string, k Key) bool {
	return isGenerated(c, k) || c == strings.Join(prefixed(blockComment(k)), "\n")
}

// IsGenerated reports whether comment, the head comment of a key as the parser
// hands it over, is one the schema wrote for k, in the current wording or in the
// one of an earlier version. A comment a person wrote, or edited, is not.
func IsGenerated(comment string, k Key) bool { return isGenerated(comment, k) }

// leaf reports whether c is listed as one assignment: a key with nothing under
// it, or a list (whose entries the block never lists).
func leaf(c *node) bool { return len(c.kids) == 0 || c.list }

// sameLines compares lines the way a block is read: without trailing spaces,
// and without the bare "#" that separates the keys of a group.
func sameLines(a, b []string) bool {
	norm := func(ls []string) []string {
		var out []string
		for _, l := range ls {
			if l = strings.TrimRight(l, " "); l != "#" {
				out = append(out, l)
			}
		}
		return out
	}
	a, b = norm(a), norm(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func joinComments(user, block string) string {
	if user == "" {
		return block
	}
	return user + "\n\n" + block
}

// unsetLines is the commented-out form of a key that is not set: its
// description, then the key with the value to uncomment. A key that only groups
// others is shown as a commented mapping, its keys apart by a bare "#".
func unsetLines(c *node, depth int) []string {
	pad := strings.Repeat("  ", depth)
	var out []string
	if c.key != nil {
		for _, l := range blockComment(*c.key) {
			out = append(out, "# "+pad+l)
		}
	}
	if leaf(c) {
		return append(out, assignLines(c, pad)...)
	}
	out = append(out, fmt.Sprintf("# %s%s:", pad, c.name))
	for i, k := range c.kids {
		if i > 0 {
			out = append(out, "#")
		}
		out = append(out, unsetLines(k, depth+1)...)
	}
	return out
}

// assignLines is the commented assignment of a key that is not set: its Example
// when it has one, otherwise its Default. A map or a list in block style goes
// on the lines below the key, indented, so uncommenting the lines is enough.
func assignLines(c *node, pad string) []string {
	val := "[]"
	if c.key != nil {
		val = c.key.Default
		if c.key.Example != "" {
			val = c.key.Example
		}
	}
	return valueLines(c.name, pad, val)
}

func valueLines(name, pad, val string) []string {
	val = strings.TrimRight(val, "\n")
	if !blockValue(val) {
		return []string{fmt.Sprintf("# %s%s: %s", pad, name, val)}
	}
	out := []string{"# " + pad + name + ":"}
	for _, l := range strings.Split(val, "\n") {
		out = append(out, strings.TrimRight("# "+pad+"  "+l, " "))
	}
	return out
}

// blockValue reports whether a YAML value is written over several lines: it
// holds a newline, or it is a map or a list not in flow style.
func blockValue(val string) bool {
	if strings.Contains(val, "\n") {
		return true
	}
	var n yaml.Node
	if yaml.Unmarshal([]byte(val), &n) != nil || len(n.Content) == 0 {
		return false
	}
	v := n.Content[0]
	return (v.Kind == yaml.MappingNode || v.Kind == yaml.SequenceNode) && v.Style&yaml.FlowStyle == 0
}

// legacyUnsetLines is unsetLines as earlier versions wrote it. It is only used
// to recognise a key left as it was generated, and list it in the current form.
func legacyUnsetLines(c *node, depth int) []string {
	pad := strings.Repeat("  ", depth)
	var out []string
	if c.key != nil {
		for _, l := range legacyComment(*c.key) {
			out = append(out, "# "+pad+strings.TrimPrefix(l, "# "))
		}
	}
	if leaf(c) {
		return append(out, legacyAssignLines(c, pad)...)
	}
	out = append(out, fmt.Sprintf("# %s%s:", pad, c.name))
	for _, k := range c.kids {
		out = append(out, legacyUnsetLines(k, depth+1)...)
	}
	return out
}

func legacyAssignLines(c *node, pad string) []string {
	def := "[]"
	if c.key != nil {
		def = c.key.Default
	}
	return []string{fmt.Sprintf("# %s%s: %s", pad, c.name, def)}
}

// Encode serializes doc with the two-space indent the repository's YAML files use.
func Encode(doc *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(doc); err != nil {
		return nil, err
	}
	if err := e.Close(); err != nil {
		return nil, err
	}
	// A comment that opens with a blank line gets the indentation of its key on
	// that line. The emitter never writes a line of spaces inside a scalar (a
	// value with one is double-quoted), so these are all ours to clean.
	out := indentOnlyRe.ReplaceAll(b.Bytes(), nil)
	// A mapping with nothing set encodes as "{}": a file with no key set is
	// only its comments, which is valid YAML for an empty file.
	if rest, ok := bytes.CutPrefix(out, []byte("{}\n")); ok {
		return bytes.TrimLeft(rest, "\n"), nil
	}
	return out, nil
}

var indentOnlyRe = regexp.MustCompile(`(?m)^ +$`)

// Format parses data, renders it against the schema and serializes it again.
// Empty data yields a file with only the available-settings block.
func (s Schema) Format(data []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	s.Render(&doc)
	return Encode(&doc)
}

// Document builds the document of the keys that carry a scalar Example, in
// schema order. It is the starting point of the generated example file. An
// Example that is a map or a list only shows the shape of an unset key, and is
// left out: the example file must not configure a token, a role or a binding.
func (s Schema) Document() (*yaml.Node, error) {
	doc := &yaml.Node{Kind: yaml.DocumentNode}
	root := docMapping(doc)
	for _, k := range s.Keys {
		if k.Example == "" || k.Hidden {
			continue
		}
		var val yaml.Node
		if err := yaml.Unmarshal([]byte(k.Example), &val); err != nil || len(val.Content) == 0 {
			return nil, fmt.Errorf("settingschema: example of %s: %q is not YAML", k.Path, k.Example)
		}
		if kind := val.Content[0].Kind; kind == yaml.MappingNode || kind == yaml.SequenceNode {
			continue
		}
		setPath(root, strings.Split(k.Path, "."), val.Content[0])
	}
	return doc, nil
}

// Set puts val at the dotted path of doc, creating the mappings on the way (a
// "[]" segment is a one-entry list, as in Document). A key already there is
// left as it is. It builds the document of a set of effective values, which
// Render then documents.
func Set(doc *yaml.Node, path string, val *yaml.Node) {
	if m := docMapping(doc); m != nil {
		setPath(m, strings.Split(path, "."), val)
	}
}

func setPath(m *yaml.Node, segs []string, val *yaml.Node) {
	seg := strings.TrimSuffix(segs[0], "[]")
	list := strings.HasSuffix(segs[0], "[]")
	var v *yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == seg {
			v = m.Content[i+1]
		}
	}
	if len(segs) == 1 {
		if v == nil {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: seg}, val)
		}
		return
	}
	if v == nil {
		v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if list {
			v = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
		}
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: seg}, v)
	}
	if list {
		v = v.Content[0]
	}
	setPath(v, segs[1:], val)
}

// Example is the generated example file: the keys with an Example set, the
// others documented and commented out. header is prepended as comment lines.
func (s Schema) Example(header string) ([]byte, error) {
	doc, err := s.Document()
	if err != nil {
		return nil, err
	}
	s.Render(doc)
	body, err := Encode(doc)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(header, "\n"), "\n") {
		b.WriteString(strings.TrimRight("# "+l, " ") + "\n")
	}
	b.WriteString("\n")
	b.Write(body)
	return []byte(b.String()), nil
}
