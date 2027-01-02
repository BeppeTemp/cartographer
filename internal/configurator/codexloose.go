package configurator

// Loose keys: a bare `key = value` below our end marker belongs, by TOML, to
// the last table above it, whatever comment or marker stands between them. So
// whoever rewrites or removes a block takes those lines along, or the key is
// declared twice, or lands in the table above (#3036).

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
)

// codexLooseKey is an assignment outside every managed block to a server table
// whose header is inside the block blockID. [start, end) covers its lines.
type codexLooseKey struct {
	codexAssignment
	blockID    string
	start, end int
	elem       int // tells the elements of an array of tables apart
}

// codexBlockKeys returns the loose keys of content, and the assignments made
// inside a block to a server table, each with its byte range.
func codexBlockKeys(content string) (loose, inside []codexLooseKey) {
	spans := codexManagedSpans(content)
	blockAt := func(off int) string {
		for _, s := range spans {
			if off >= s.start && off < s.end {
				return s.id
			}
		}
		return ""
	}
	var table []string
	var arrays [][]string     // the [[ headers so far
	elem := 0                 // those that are table or hold it
	header := ""              // the block holding the last header
	var last *[]codexLooseKey // takes the continuation lines
	for _, l := range codexLines(content) {
		line := strings.TrimRight(content[l.start:l.end], "\r\n")
		if l.cont {
			if last != nil {
				a := &(*last)[len(*last)-1]
				a.text += "\n" + line
				a.end = l.end
			}
			continue
		}
		last = nil
		if l.key != nil {
			table, header = l.key, blockAt(l.start)
			if strings.HasPrefix(strings.TrimSpace(line), "[[") {
				arrays = append(arrays, table)
			}
			elem = 0
			for _, a := range arrays {
				if keysEqual(table, a) || isSubKey(table, a) {
					elem++
				}
			}
			continue
		}
		text := strings.TrimSpace(line)
		eq := keyEnd(text)
		if l.comment || eq < 0 || header == "" || len(table) < 2 || table[0] != "mcp_servers" {
			continue
		}
		k, ok := splitTOMLKey(text[:eq])
		if !ok {
			continue
		}
		last = &loose
		if blockAt(l.start) != "" {
			last = &inside
		}
		*last = append(*last, codexLooseKey{
			codexAssignment: codexAssignment{table: table, key: append(slices.Clone(table), k...), text: line},
			blockID:         header, start: l.start, end: l.end, elem: elem,
		})
	}
	return loose, inside
}

// repeatsKey reports whether keys holds k, in the same element.
func repeatsKey(keys []codexLooseKey, k codexLooseKey) bool {
	return slices.ContainsFunc(keys, func(o codexLooseKey) bool { return o.elem == k.elem && keysEqual(o.key, k.key) })
}

// cutCodexKeys removes the lines of keys, which are in file order.
func cutCodexKeys(content string, keys []codexLooseKey) string {
	for i := len(keys) - 1; i >= 0; i-- {
		content = content[:keys[i].start] + content[keys[i].end:]
	}
	return content
}

// dropCodexLooseKeys cuts the loose keys claim accepts, for a removal of
// their table.
func dropCodexLooseKeys(content string, claim func(codexLooseKey) bool) string {
	loose, _ := codexBlockKeys(content)
	return cutCodexKeys(content, slices.DeleteFunc(loose, func(k codexLooseKey) bool { return !claim(k) }))
}

// FoldCodexLooseKeys moves into their table, inside its block, the loose keys
// of the servers body declares, and of any server where one repeats a key of
// the block (the file is broken then). The loose line, written last, wins; an
// owned key is only cut, since ours is the one that counts. A line that is the
// person's (personsKey) stays where it is, and only a copy of it inside a block
// is cut.
func FoldCodexLooseKeys(content, body string) string {
	loose, inside := codexBlockKeys(content)
	names := codexServerNames(body)
	for _, k := range loose {
		if repeatsKey(inside, k) {
			names = append(names, k.key[1])
		}
	}
	ours := codexAssignments(body)
	blocks := slices.Clone(ours) // and what the blocks in the file declare
	for _, k := range inside {
		blocks = append(blocks, k.codexAssignment)
	}
	var stays []codexLooseKey // the person's, below the block
	loose = slices.DeleteFunc(loose, func(k codexLooseKey) bool {
		if !slices.Contains(names, k.key[1]) {
			return true
		}
		if personsKey(k.codexAssignment, ours, blocks) {
			stays = append(stays, k)
			return true
		}
		return false
	})
	if len(loose) == 0 && len(stays) == 0 {
		return content
	}
	moved := slices.DeleteFunc(slices.Clone(loose), func(k codexLooseKey) bool { return slices.Contains(codexOwnedKeys, k.key[2]) })
	// A key written twice below the block is not ours to choose from: it stays,
	// and the write is refused.
	for i, k := range moved {
		if repeatsKey(moved[:i], k) {
			return content
		}
	}
	content = cutCodexKeys(content, loose)
	_, inside = codexBlockKeys(content)
	content = cutCodexKeys(content, slices.DeleteFunc(inside, func(in codexLooseKey) bool {
		return !repeatsKey(moved, in) && !repeatsKey(stays, in)
	}))

	for len(moved) > 0 {
		table := moved[0].table
		var text strings.Builder
		moved = slices.DeleteFunc(moved, func(k codexLooseKey) bool {
			if !keysEqual(k.table, table) {
				return false
			}
			text.WriteString(k.text + "\n")
			return true
		})
		at := codexTableEnd(content, table)
		content = content[:at] + insertable(content[:at], text.String()) + content[at:]
	}
	return content
}

// personsKey reports whether a is a key we do not emit and that would not
// survive inside the block, which is rewritten: one below env or http_headers,
// by sub-table or dotted key that body does not declare, or an inline env where
// neither body nor a block in the file has one.
func personsKey(a codexAssignment, body, blocks []codexAssignment) bool {
	if len(a.key) < 3 || a.key[0] != "mcp_servers" || !slices.Contains(codexOwnedKeys, a.key[2]) {
		return false
	}
	if len(a.key) > 3 {
		return !declaresKey(body, a.key)
	}
	return a.key[2] == "env" && !slices.ContainsFunc(blocks, func(d codexAssignment) bool {
		return keysEqual(d.key, a.key) || isSubKey(d.key, a.key)
	})
}

func declaresKey(all []codexAssignment, key []string) bool {
	return slices.ContainsFunc(all, func(a codexAssignment) bool { return keysEqual(a.key, key) })
}

// checkCodexLeftKeys refuses a rewrite that would carry a line FoldCodexLooseKeys
// left below content's block into another table.
func checkCodexLeftKeys(content, next, body string) error {
	loose, _ := codexBlockKeys(content)
	ours, after, names := codexAssignments(body), codexAssignments(next), codexServerNames(body)
	for _, k := range loose {
		if slices.Contains(names, k.key[1]) && personsKey(k.codexAssignment, ours, ours) && !declaresKey(after, k.key) {
			return fmt.Errorf("the key %q below the block would leave the table [%s]", strings.Join(k.key[len(k.table):], "."), strings.Join(k.table, "."))
		}
	}
	return nil
}

// cutTrailingKeys cuts the assignments below offset from, outside every managed
// block, that belong to the table above it, and returns their lines.
func cutTrailingKeys(content string, from int) (string, string) {
	spans := codexManagedSpans(content)
	var cut []codexLooseKey
	var text strings.Builder
	taking := false
	for _, l := range codexLines(content) {
		if l.start < from {
			continue
		}
		if l.key != nil {
			break
		}
		if !l.cont {
			t := strings.TrimSpace(content[l.start:l.end])
			taking = !l.comment && keyEnd(t) >= 0 &&
				!slices.ContainsFunc(spans, func(s span) bool { return l.start >= s.start && l.start < s.end })
		}
		if taking {
			cut = append(cut, codexLooseKey{start: l.start, end: l.end})
			text.WriteString(strings.TrimRight(content[l.start:l.end], "\r\n") + "\n")
		}
	}
	return cutCodexKeys(content, cut), text.String()
}

// codexTableEnd is where a new key of table goes: after the last line of the
// table inside its block that is neither blank nor a comment; in an array of
// tables, of its last element.
func codexTableEnd(content string, table []string) int {
	spans := codexManagedSpans(content)
	at, in := len(content), false
	for _, l := range codexLines(content) {
		switch {
		case l.key != nil:
			in = keysEqual(l.key, table) && slices.ContainsFunc(spans, func(s span) bool { return l.start >= s.start && l.start < s.end })
			if in {
				at = l.end
			}
		case in && !l.comment && (l.cont || strings.TrimSpace(content[l.start:l.end]) != ""):
			at = l.end
		}
	}
	return at
}

// checkCodexDuplicateKeys reports a table, or a key in one table, declared
// twice, or a key given a value and also extended by a dotted key or a table
// (`a = {}` with `a.b = 1`), which CheckTOMLSyntax does not look for.
func checkCodexDuplicateKeys(content string) error {
	// full key → its table; "\x01" marks a table header, "\x02" a table that a
	// dotted key created.
	seen := map[string][]string{}
	// extendsValue reports whether one of the first n parts of key has a value.
	extendsValue := func(key []string, n int) bool {
		for i := 1; i <= n; i++ {
			if _, ok := seen[strings.Join(key[:i], "\x00")]; ok {
				return true
			}
		}
		return false
	}
	var table []string
	for _, l := range codexLines(content) {
		if l.cont || l.comment {
			continue
		}
		text := strings.TrimSpace(content[l.start:l.end])
		if l.key != nil {
			table = l.key
			// Every element of an array of tables starts over.
			if strings.HasPrefix(text, "[[") {
				for id, t := range seen {
					if keysEqual(t, table) || isSubKey(t, table) {
						delete(seen, id)
					}
				}
			}
			if extendsValue(table, len(table)) {
				return fmt.Errorf("the table [%s] would extend a key that already has a value", strings.Join(table, "."))
			}
			if !strings.HasPrefix(text, "[[") {
				id := "\x01" + strings.Join(table, "\x00") // no key starts so
				if _, twice := seen[id]; twice {
					return fmt.Errorf("the table [%s] would be declared twice", strings.Join(table, "."))
				}
				seen[id] = table
			}
			continue
		}
		eq := keyEnd(text)
		if eq < 0 {
			continue
		}
		k, ok := splitTOMLKey(text[:eq])
		if !ok {
			continue
		}
		full := append(slices.Clone(table), k...)
		id := strings.Join(full, "\x00")
		_, parent := seen["\x02"+id]
		if _, twice := seen[id]; twice || parent || extendsValue(full, len(full)-1) {
			return fmt.Errorf("the key %q would be declared twice in the table [%s]", strings.Join(k, "."), strings.Join(table, "."))
		}
		seen[id] = table
		for i := len(table) + 1; i < len(full); i++ {
			seen["\x02"+strings.Join(full[:i], "\x00")] = table
		}
	}
	return nil
}

// RemoveCodexBlock is blocktext.Remove for a block of config.toml: the loose
// keys of its server tables go with it, in the same write. owns says which
// server names the block holds; every other table inside it moves out just
// before the block, with the keys below the block that belong to it (D126), so
// a removal never takes text Cartographer did not write. A result Codex could
// not read, or that gives a key another table, is refused. An empty config.toml
// the ledger holds is the person's: it stays, empty, when the block leaves (AC-no-lost-data-7).
func RemoveCodexBlock(baseDir, path, begin, end string, owns func(server string) bool, dryRun bool) (bool, error) {
	id, _ := codexMarkerBlockID(begin)
	if data, err := os.ReadFile(path); err == nil {
		// Before blocktext looks for the block: a marker line inside a string is a client's text.
		quoted, err := WhereCodexMarkers(path, string(data), begin, end)
		if err != nil {
			return false, err
		}
		if quoted {
			return false, nil
		}
	}
	rel := LedgerRel(baseDir, path)
	keepEmpty := rel != "" && WasEmpty(baseDir, rel)
	// The record is forgotten only once this removal leaves the file empty.
	var leftEmpty bool
	removed, err := blocktext.RemoveAfterKeepEmpty(baseDir, path, begin, end, dryRun, func(content string) (string, error) {
		content, _ = evictCodexTables(content, begin, end, func(key []string) bool {
			return len(key) >= 2 && key[0] == "mcp_servers" && owns(key[1])
		})
		content = dropCodexLooseKeys(content, func(k codexLooseKey) bool {
			return k.blockID == id && owns(k.key[1])
		})
		next, _ := blocktext.ReplaceBlock(content, begin, end, "")
		leftEmpty = strings.TrimSpace(next) == ""
		if err := checkCodexRemoval(content, id, string(stripBOM([]byte(next)))); err != nil {
			return "", newUnusableConfig(path, fmt.Sprintf("existing file %s cannot be rewritten: %v; nothing was written, fix the file by hand and retry", path, err))
		}
		return content, nil
	}, keepEmpty)
	if err == nil && keepEmpty && leftEmpty && !dryRun {
		if ferr := ForgetEmpty(baseDir, rel); ferr != nil {
			return removed, ferr
		}
	}
	return removed, err
}

// checkCodexRemoval checks next, content without the block id. The keys below a
// block that holds a table belong to it, and would move to the table above.
func checkCodexRemoval(content, id, next string) error {
	if s, ok := codexManagedSpanByID(content, id); ok && len(codexBodyHeaderKeys(content[s.start:s.end])) > 0 {
		_, below := cutTrailingKeys(content, s.end)
		if keys := codexAssignments(below); len(keys) > 0 {
			return fmt.Errorf("the key %q below the block would leave its table", strings.Join(keys[0].key, "."))
		}
	}
	if err := CheckTOMLSyntax(next); err != nil {
		return err
	}
	return checkCodexDuplicateKeys(next)
}
