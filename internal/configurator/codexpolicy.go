package configurator

// The person's keys of a config.toml server entry outlive the rewrite of the
// managed block (D-new-sync-keeps-entry-policy). Textual: no TOML parser (D58).

import (
	"fmt"
	"slices"
	"strings"
)

// codexOwnedKeys say where a server points and how it authenticates.
var codexOwnedKeys = []string{"url", "command", "args", "env", "env_vars", "bearer_token_env_var", "http_headers"}

// codexAssignment is one `key = value`: its table, its full key and its text.
type codexAssignment struct {
	table, key []string
	text       string
}

func codexAssignments(content string) []codexAssignment {
	var out []codexAssignment
	var table []string
	open := false // the last assignment takes the continuation lines
	for _, l := range codexLines(content) {
		line := strings.TrimRight(content[l.start:l.end], "\r\n")
		if l.cont {
			if open {
				out[len(out)-1].text += "\n" + line
			}
			continue
		}
		open = false
		if l.key != nil {
			table = l.key
			continue
		}
		text := strings.TrimSpace(line)
		eq := keyEnd(text)
		if l.comment || eq < 0 {
			continue
		}
		k, ok := splitTOMLKey(text[:eq])
		if !ok {
			continue
		}
		out = append(out, codexAssignment{table: table, key: append(slices.Clone(table), k...), text: line})
		open = true
	}
	return out
}

// codexServerNames lists the servers body declares a [mcp_servers.<name>] table for.
func codexServerNames(body string) []string {
	var names []string
	for _, key := range codexBodyHeaderKeys(body) {
		if len(key) == 2 && key[0] == "mcp_servers" {
			names = append(names, key[1])
		}
	}
	return names
}

// CodexEntryTarget hashes the url, command and args content gives the servers
// body declares.
func CodexEntryTarget(content, body string) string {
	var all [][]string
	for _, name := range codexServerNames(body) {
		all = append(all, codexTarget(content, name))
	}
	return TargetHash(all)
}

// codexTarget lists the decoded url, command and args of name's table.
func codexTarget(content, name string) []string {
	var out []string
	all := codexAssignments(content)
	for _, key := range []string{"url", "command", "args"} {
		full := []string{"mcp_servers", name, key}
		for _, a := range all {
			if len(a.table) == 2 && keysEqual(a.key, full) {
				out = append(append(out, key), codexStrings(a.text[strings.IndexByte(a.text, '=')+1:])...)
				break
			}
		}
	}
	return out
}

// codexStrings decodes, in order, every string of a value.
func codexStrings(value string) []string {
	var out []string
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c == '#':
			for i < len(value) && value[i] != '\n' {
				i++
			}
		case strings.HasPrefix(value[i:], `"""`) || strings.HasPrefix(value[i:], `'''`):
			s, _ := decodeTOMLStringValue(value[i:], []string{value[i:]}, 0)
			out = append(out, s)
			end := strings.Index(value[i+3:], value[i:i+3])
			if end < 0 {
				return out
			}
			i += end + 5
		case c == '"' || c == '\'':
			j := closingQuote(value, i)
			if j < 0 {
				return out
			}
			out = append(out, unquoteTOMLSegment(value[i+1:j], c))
			i = j
		}
	}
	return out
}

// KeepCodexPolicy returns body with the person's keys and sub-tables of its
// servers, found anywhere in content; with sameTarget false, body as it is.
func KeepCodexPolicy(content, body string, sameTarget bool) string {
	if !sameTarget {
		return body
	}
	for _, name := range codexServerNames(body) {
		root := []string{"mcp_servers", name}
		seen := map[string]bool{}
		for _, a := range codexAssignments(body) {
			seen[strings.Join(a.key, "\x00")] = true
		}
		var keys strings.Builder
		for _, a := range codexAssignments(content) {
			id := strings.Join(a.key, "\x00")
			if !keysEqual(a.table, root) || seen[id] || slices.Contains(codexOwnedKeys, a.key[2]) {
				continue
			}
			seen[id] = true
			keys.WriteString(a.text + "\n")
		}

		// Before the server's first sub-table, and before the next server.
		main, first, last := false, len(body), len(body)
		for _, l := range codexLines(body) {
			switch {
			case l.key == nil:
			case keysEqual(l.key, root):
				main = true
			case main:
				first = min(first, l.start)
				if !isSubKey(l.key, root) {
					last = min(last, l.start)
				}
			}
		}
		body = body[:first] + insertable(body[:first], keys.String()) + body[first:last] +
			insertable(body[:last], codexSubTables(content, root)) + body[last:]
	}
	return body
}

// insertable is text ready to follow before: on a line of its own.
func insertable(before, text string) string {
	if text != "" && !strings.HasSuffix(before, "\n") {
		return "\n" + text
	}
	return text
}

// codexSubTables returns root's sub-tables but those of an owned key, each once
// (arrays of tables: every element), without our markers and trailing comments.
func codexSubTables(content string, root []string) string {
	var out strings.Builder
	lines := codexLines(content)
	seen := map[string]bool{}
	var arrays [][]string
	for i := 0; i < len(lines); i++ {
		key := lines[i].key
		if key == nil || !isSubKey(key, root) || slices.Contains(codexOwnedKeys, key[len(root)]) {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(content[lines[i].start:lines[i].end]), "[[") {
			arrays = append(arrays, key)
		}
		repeats := slices.ContainsFunc(arrays, func(a []string) bool { return keysEqual(key, a) || isSubKey(key, a) })
		if !repeats && seen[strings.Join(key, "\x00")] {
			continue
		}
		seen[strings.Join(key, "\x00")] = true
		end := i + 1
		for end < len(lines) && lines[end].key == nil {
			end++
		}
		for ; end > i+1; end-- {
			l := lines[end-1]
			if !l.comment && (l.cont || strings.TrimSpace(content[l.start:l.end]) != "") {
				break
			}
		}
		for _, l := range lines[i:end] {
			line := strings.TrimRight(content[l.start:l.end], "\r\n")
			if l.comment && codexManagedMarker.MatchString(strings.TrimSpace(line)) {
				continue
			}
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// checkCodexServers refuses our marker inside a multi-line string, and an inline
// or dotted mcp_servers or server of body: a table would declare it twice.
func checkCodexServers(path, content, body string) error {
	refuse := func(what string) error {
		return newUnusableConfig(path, fmt.Sprintf("existing file %s %s, which cartographer cannot edit; write the servers as [mcp_servers.<name>] tables and keep cartographer markers out of strings, or move the file aside (it is not deleted for you)", path, what))
	}
	content = strings.TrimPrefix(content, "\ufeff") // it would hide the first line's key
	for _, l := range codexLines(content) {
		if l.inString && codexManagedMarker.MatchString(strings.TrimSpace(content[l.start:l.end])) {
			return refuse("holds a cartographer marker inside a multi-line string")
		}
	}
	names := codexServerNames(body)
	for _, a := range codexAssignments(content) {
		if a.key[0] == "mcp_servers" && len(a.table) < 2 && (len(a.key) == 1 || slices.Contains(names, a.key[1])) {
			return refuse("gives mcp_servers, or one of its entries, as an inline table or dotted keys")
		}
	}
	return nil
}

// cutCodexTables cuts the tables cut claims out of the managed blocks in claims.
func cutCodexTables(content string, in func(id string) bool, cut func(key []string) bool) string {
	spans := codexManagedSpans(content)
	for i := len(spans) - 1; i >= 0; i-- {
		if !in(spans[i].id) {
			continue
		}
		groups := codexTableGroupsInRange(content, span{start: spans[i].bodyStart, end: spans[i].bodyEnd})
		for j := len(groups) - 1; j >= 0; j-- {
			if g := groups[j]; cut(g.key) {
				content = content[:g.start] + content[g.end:]
			}
		}
	}
	return content
}
