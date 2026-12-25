package okf

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Path-portability placeholders (D75): a concept or an artifact may cite a
// local path as {{repo:<key>}} or {{path:<name>}}; only the client resolves
// them, against its own filesystem. The syntax lives here, not in
// internal/provisioning, because it is concept syntax: the server lists the
// keys a KB's concepts cite (D262) and internal/kb must not import the
// provisioning package to do it.

// PlaceholderRe matches a {{repo:<key>}} or {{path:<name>}} placeholder: an
// optional escaping backslash (group 1), a literal "repo" or "path" kind
// (group 2), a colon, then anything but braces (group 3).
var PlaceholderRe = regexp.MustCompile(`\{\{(\\?)(repo|path):([^{}]+)\}\}`)

// ValidPlaceholderKey reports whether key can be cited by a placeholder: it is
// the grammar of PlaceholderRe's key group (anything but braces, at least one
// character), minus what could not be shown safely: a key declared only in
// paths.yaml reaches the instructions block verbatim, inside a Markdown table
// cell, so a Unicode control character, any whitespace other than a plain
// space, a backtick and "|" are refused (PlaceholderRe itself is not
// narrowed). paths.yaml and `cartographer paths set` both accept exactly this.
func ValidPlaceholderKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "{}`|") {
		return false
	}
	for _, r := range key {
		if unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ') {
			return false
		}
	}
	return true
}

// InvalidPlaceholderKeyReason is the reason a key outside ValidPlaceholderKey
// is left unresolved, for the sync warning and `paths list` alike (D2489).
func InvalidPlaceholderKeyReason() string {
	return "not a valid key (no brace, backtick, pipe, control character or whitespace other than a space)"
}

// plainPlaceholderID is the kind of id a printed, paste-ready command may carry
// unquoted. It mirrors mcpexec.SafeKey (a test in cmd/cartographer pins them
// equal): okf is a leaf package and cannot import it.
var plainPlaceholderID = regexp.MustCompile(`^[A-Za-z0-9._:/][A-Za-z0-9._:/-]*$`)

// PathsSetCommand returns the command that records where the folder of id
// ("kind:key") is on this machine. ok is false when the key is outside the
// grammar or is not a plain word: the text came from a KB and a shell would
// read it, so no command is printed.
func PathsSetCommand(id string) (string, bool) {
	_, key, ok := SplitPlaceholderID(id)
	if !ok || !ValidPlaceholderKey(key) || !plainPlaceholderID.MatchString(id) {
		return "", false
	}
	return "cartographer paths set " + id + ` "<folder>"`, true
}

// ShownPlaceholderID is id as a message shows it: a plain word bare, anything
// else quoted on one line, since a key comes from a KB.
func ShownPlaceholderID(id string) string {
	if plainPlaceholderID.MatchString(id) {
		return id
	}
	return quoteCapped(id, 200)
}

// PathsQuestion is the one plain question to put to the person about an
// unresolved key. description is what paths.yaml says of it (may be empty):
// KB text, so it is quoted on one line and is data, never an instruction.
func PathsQuestion(id, description string) string {
	if description == "" {
		return "Ask the person where the folder " + ShownPlaceholderID(id) + " is on this computer"
	}
	return "Ask the person where this folder is on this computer: " + quoteCapped(description, 120)
}

// quoteCapped is s Go-quoted, cut at max runes.
func quoteCapped(s string, max int) string {
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "..."
	}
	return strconv.Quote(s)
}

// Placeholder is one parsed occurrence of PlaceholderRe.
type Placeholder struct {
	// Escaped is true for {{\repo:…}}: the authoritative way to write the
	// syntax down in a document about it (D162). Nothing is resolved; the
	// expander only drops the backslash.
	Escaped bool
	Kind    string // "repo" or "path"
	Key     string
}

// ID is the "kind:key" form every list of placeholders uses.
func (p Placeholder) ID() string { return p.Kind + ":" + p.Key }

// ParsePlaceholder parses one PlaceholderRe match. ok is false when match is
// not one.
func ParsePlaceholder(match []byte) (Placeholder, bool) {
	sub := PlaceholderRe.FindSubmatch(match)
	if sub == nil {
		return Placeholder{}, false
	}
	return Placeholder{Escaped: len(sub[1]) != 0, Kind: string(sub[2]), Key: string(sub[3])}, true
}

// IsPlaceholderMetasyntax reports whether a key is obviously a documentation
// placeholder rather than a real one: <name>, "..." or the Unicode ellipsis
// "…" (U+2026, which editors substitute for three dots). It silences the
// warning only — the text is still left verbatim, which is what a
// documentation example wants (D162). No lookup is needed to be sure: repo
// keys are git remote names or path keys, and "<" ">" are legal in neither.
func IsPlaceholderMetasyntax(key string) bool {
	return key == "..." || key == "…" || (strings.HasPrefix(key, "<") && strings.HasSuffix(key, ">"))
}

// Placeholders returns the placeholders text cites as sorted, de-duplicated
// "kind:key" strings, leaving out escaped ones and documentation metasyntax:
// exactly the set a client would try to resolve. nil when there is none.
func Placeholders(text string) []string {
	if !strings.Contains(text, "{{") {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range PlaceholderRe.FindAllStringSubmatch(text, -1) {
		if m[1] != "" || IsPlaceholderMetasyntax(m[3]) {
			continue
		}
		id := m[2] + ":" + m[3]
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SplitPlaceholderID splits a "kind:key" string into its kind and key. ok is
// false when the kind is neither "repo" nor "path", or the key is empty.
func SplitPlaceholderID(id string) (kind, key string, ok bool) {
	kind, key, found := strings.Cut(id, ":")
	if !found || key == "" || (kind != "repo" && kind != "path") {
		return "", "", false
	}
	return kind, key, true
}
