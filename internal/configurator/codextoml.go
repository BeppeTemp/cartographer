package configurator

// Adoption of orphaned tables in Codex's config.toml (D99).
//
// Cartographer never parses/re-serializes config.toml (D58): it owns
// marker-delimited slices of it and merges them textually (internal/blocktext).
// Codex CLI, however, rewrites the whole file whenever it persists its own
// settings (trusted hook hashes, [tui], [projects.*], ...): tables are re-emitted
// in canonical form and every comment is dropped — our markers included — while
// the tables themselves survive. Without the step below, the next connect/sync
// would find no markers, append the managed block again and leave the file with
// the same table declared twice: a duplicate key, which stops Codex from
// starting.
//
// AdoptCodexOrphanTables restores idempotency: before a managed block is
// rewritten, the copies of the tables that block owns are removed from the rest
// of the file. Still purely textual — only the spans we own are touched, every
// other byte (comments, ordering, unrelated tables) survives.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// codexManagedMarker matches a Cartographer block marker line in config.toml
// ("# cartographer:<id>:begin — <display text>" / "# cartographer:<id>:end"),
// capturing the block id and the begin/end side. The display text after the
// begin marker is not part of the marker identity (see blocktext.ReplaceBetween).
var codexManagedMarker = regexp.MustCompile(`^#\s*cartographer:(\S+):(begin|end)\b`)

// AdoptCodexOrphanTables removes from the config.toml at path every top-level
// table (with its sub-tables) that owned recognizes as belonging to a
// Cartographer-managed block but that sits outside every such block — i.e. the
// marker-less copies Codex leaves behind when it rewrites the file. owned
// receives the table's key, split into unquoted segments, and the table's full
// text. Returns the keys removed (dotted, as segments joined) so the caller can
// tell the user why the file changed; no-op, with no error, if the file does
// not exist yet.
//
// The rewrite refuses a config.toml that is a symlink (safewrite.ErrSymlinkDestination);
// AdoptCodexOrphanTablesUnder also refuses one under a symlinked directory.
func AdoptCodexOrphanTables(path string, owned func(key []string, body string) bool) ([]string, error) {
	return AdoptCodexOrphanTablesUnder(filepath.Dir(path), path, owned)
}

// AdoptCodexOrphanTablesUnder is AdoptCodexOrphanTables for a file under the
// client base dir baseDir: the rewrite, which only happens when there is a
// table to remove, is refused when the file or any directory between baseDir
// and it is a symlink or not a plain file or directory.
func AdoptCodexOrphanTablesUnder(baseDir, path string, owned func(key []string, body string) bool) (removed []string, err error) {
	err = editCodexConfig(baseDir, path, func(content string) (string, bool, error) {
		var stripped string
		stripped, removed = stripCodexOrphanTables(content, owned)
		if len(removed) == 0 {
			return "", false, nil
		}
		return stripped, true, checkTOMLFile(path, []byte(content))
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

var afterCodexRead = func() {}

// editCodexConfig is the guarded edit of an existing config.toml.
func editCodexConfig(baseDir, path string, edit func(content string) (string, bool, error)) error {
	return GuardedEdit(path, func() error {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		afterCodexRead()
		next, write, err := edit(string(data))
		if err != nil || !write {
			return err
		}
		_, err = safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(next), 0o644, data, true)
		return err
	})
}

// CodexBlockWrite says how WriteCodexBlock puts a managed block in config.toml.
type CodexBlockWrite struct {
	Begin, End, Body string
	// RepairLoneMarker drops a marker line left without its partner (D2474).
	RepairLoneMarker bool
	// EvictForeign moves the tables Body does not declare out of the block (D126).
	EvictForeign bool
	// CheckSyntax refuses a file that is not TOML (#2195).
	CheckSyntax bool
	// Check, when set, may refuse the file; it runs again on a retry.
	Check func() error
	// SameTarget compares CodexEntryTarget; nil keeps (Cartographer's own entry).
	SameTarget func(found, wanted string) bool
}

type CodexBlockResult struct {
	Repaired, Changed bool
	Reset             bool // the entries start as new: SameTarget said no
	Evicted, Adopted  []string
}

// WriteCodexBlock repairs, evicts, adopts (D99) and writes the block from one read.
func WriteCodexBlock(baseDir, path string, w CodexBlockWrite) (res CodexBlockResult, err error) {
	err = GuardedEdit(path, func() error {
		res, err = writeCodexBlockOnce(baseDir, path, w)
		return err
	})
	return res, err
}

func writeCodexBlockOnce(baseDir, path string, w CodexBlockWrite) (res CodexBlockResult, err error) {
	data, err := os.ReadFile(path)
	existed := !errors.Is(err, os.ErrNotExist)
	if existed && err != nil {
		return res, err
	}
	afterCodexRead()
	if w.CheckSyntax && existed {
		if err := checkTOMLFile(path, data); err != nil {
			return res, err
		}
	}
	content := string(data)
	if w.Check != nil {
		if err := w.Check(); err != nil {
			return res, err
		}
	}
	// Before anything cuts by line: a marker inside a string is not ours.
	if err := checkCodexServers(path, content, w.Body); err != nil {
		return res, err
	}
	if w.RepairLoneMarker {
		content, res.Repaired = repairLoneMarker(content, w.Begin, w.End)
	}
	// Read from the whole file, before eviction and adoption move or cut tables.
	res.Reset = w.SameTarget != nil && !w.SameTarget(CodexEntryTarget(content, w.Body), CodexEntryTarget(w.Body, w.Body))
	// A new entry takes none of the old one's loose keys.
	if res.Reset {
		names := codexServerNames(w.Body)
		content = dropCodexLooseKeys(content, func(k codexLooseKey) bool { return slices.Contains(names, k.key[1]) })
	}
	// Before anything moves or cuts a table from above its loose keys.
	unfolded := content
	content = FoldCodexLooseKeys(content, w.Body)
	body := KeepCodexPolicy(content, w.Body, !res.Reset)
	if _, err := blocktext.Merge(path, content, w.Begin, w.End, body); err != nil {
		return res, err
	}
	if w.EvictForeign {
		ownKeys := codexBodyHeaderKeys(body)
		content, res.Evicted = evictCodexTables(content, w.Begin, w.End, func(key []string) bool {
			return keyDeclaredIn(key, ownKeys)
		})
	}
	content, res.Adopted = stripCodexOrphanTables(content, CodexMCPTableOwner(body))
	// An eviction moved out and then adopted back as the server's own is one event, not two.
	if len(res.Evicted) > 0 && len(res.Adopted) > 0 {
		res.Evicted = slices.DeleteFunc(res.Evicted, func(key string) bool { return slices.Contains(res.Adopted, key) })
	}
	// A sub-table in a neighbour's block would be declared twice (D99 keeps mains).
	if id, ok := codexMarkerBlockID(w.Begin); ok {
		owned := CodexMCPTableOwner(body)
		content = cutCodexTables(content, func(other string) bool { return other != id },
			func(key []string) bool { return len(key) > 2 && owned(key, "") })
	}
	next, err := blocktext.Merge(path, content, w.Begin, w.End, body)
	if err != nil {
		return res, err
	}
	if err := checkCodexServers(path, next, body); err != nil {
		return res, err
	}
	// Before the no-change return: a symlinked path is refused (D148) even then.
	if err := safewrite.CheckPath(baseDir, path); err != nil {
		return res, err
	}
	if existed && next == string(data) {
		return res, nil
	}
	if w.CheckSyntax {
		if err := checkCodexResult(path, unfolded, next, body); err != nil {
			return res, err
		}
	}
	if !existed {
		if err := safewrite.MkdirAllNoFollow(baseDir, filepath.Dir(path), 0o755); err != nil {
			return res, err
		}
	}
	res.Changed, err = safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(next), 0o644, data, existed)
	if err != nil {
		return res, err
	}
	// The write found this state: record it, so a later removal leaves a person's empty file (AC-no-lost-data-7).
	if rel := LedgerRel(baseDir, path); rel != "" {
		if err := NoteEmpty(baseDir, rel, !existed, strings.TrimSpace(string(data)) == ""); err != nil {
			return res, err
		}
	}
	return res, nil
}

// checkCodexResult refuses to write a file Codex could not read.
func checkCodexResult(path, before, next, body string) error {
	text := string(stripBOM([]byte(next)))
	err := CheckTOMLSyntax(text)
	if err == nil {
		err = checkCodexDuplicateKeys(text)
	}
	if err == nil {
		err = checkCodexLeftKeys(before, text, body)
	}
	if err != nil {
		return newUnusableConfig(path, fmt.Sprintf("existing file %s cannot be rewritten: %v; nothing was written, fix the file by hand and retry", path, err))
	}
	return nil
}

// RemoveCodexServer cuts only server name's tables out of Cartographer's block.
func RemoveCodexServer(name, baseDir string, dryRun bool) (removed bool, err error) {
	path := filepath.Join(baseDir, ".codex", "config.toml")
	if !dryRun { // a refusal on the legacy file leaves config.toml as it is
		if _, err := removeLegacyCodexJSON(name, baseDir, true); err != nil {
			return false, err
		}
	}
	err = editCodexConfig(baseDir, path, func(content string) (string, bool, error) {
		removed = false
		if err := checkTOMLFile(path, []byte(content)); err != nil {
			return "", false, err
		}
		// A marker inside a string is not ours: nothing is cut by line then.
		if err := checkCodexServers(path, content, "[mcp_servers."+QuoteTOMLString(name)+"]\n"); err != nil {
			return "", false, err
		}
		id, _ := codexMarkerBlockID(codexMCPBlockBegin)
		next := dropCodexLooseKeys(content, func(k codexLooseKey) bool { return k.blockID == id && k.key[1] == name })
		next = cutCodexTables(next, func(other string) bool { return other == id },
			func(key []string) bool { return len(key) >= 2 && key[0] == "mcp_servers" && key[1] == name })
		if removed = next != content; !removed {
			return "", false, nil
		}
		return next, !dryRun, safewrite.CheckPath(baseDir, path)
	})
	if err != nil {
		return removed, err
	}
	// The legacy .codex/config.json goes too, as with Remove.
	legacy, err := removeLegacyCodexJSON(name, baseDir, dryRun)
	return removed || legacy, err
}

// CheckCodexBlockSyntax refuses a config.toml with a marker of ours that is not TOML.
func CheckCodexBlockSyntax(path, begin, end string) error {
	data, err := os.ReadFile(path)
	if err != nil || (!strings.Contains(string(data), begin) && !strings.Contains(string(data), end)) {
		return nil // the removal itself deals with a file it cannot read
	}
	return checkTOMLFile(path, data)
}

func checkTOMLFile(path string, data []byte) error {
	if synErr := CheckTOMLSyntax(string(stripBOM(data))); synErr != nil {
		return unusableTOML(path, synErr)
	}
	return nil
}

// WhereCodexMarkers says whether the begin and end lines of the block in the file at path sit
// inside a multi-line string, and returns the refusal for a file with one marker line quoted and
// another outside. It runs before blocktext looks for the block: a marker line inside a string is
// text a client wrote, and cutting by line would take it with the block.
func WhereCodexMarkers(path, content, begin, end string) (quoted bool, err error) {
	content = strings.TrimPrefix(content, "\ufeff") // it would hide the first line's key
	stable := codexBlockMarkerPrefix(begin)
	var inside, outside bool
	for _, l := range codexLines(content) {
		// l.end reaches past the "\n": the compared line is that, less the terminator and trailing blanks.
		line := strings.TrimRight(content[l.start:l.end], "\r\n \t")
		isBegin := strings.HasPrefix(line, stable) && (len(line) == len(stable) || line[len(stable)] == ' ' || line[len(stable)] == '\t')
		if !isBegin && line != end {
			continue
		}
		if l.inString {
			inside = true
		} else {
			outside = true
		}
	}
	if inside && outside {
		id, _ := codexMarkerBlockID(begin)
		return true, newUnusableConfig(path, fmt.Sprintf("existing file %s cannot be rewritten: a cartographer:%s marker line is inside a multi-line string and another is not, so the block cannot be cut; nothing was written, fix the file by hand and retry", path, id))
	}
	return inside, nil
}

// RepairCodexLoneMarker removes from Codex's config.toml at path the one
// marker line of the block begin/end when it has no partner (a begin without
// its end, an end without its begin) and reports whether it did. Only that
// exact line goes, never a range: the tables the block owned are found by key
// afterwards (AdoptCodexOrphanTablesUnder) and the block is written fresh.
// Codex's own rewrite leaves this shape (it drops the comments above each
// [mcp_servers.*] table and moves the tables, so an end marker stays alone
// below an unrelated table); it amends D1550 for this file only
// (D2474): any other corrupted shape, and every
// other file, is still refused. No-op when the file does not exist, and the
// path is checked only when there is a line to remove: a file with nothing to
// repair is never a refusal (blocktext.Remove's rule).
func RepairCodexLoneMarker(baseDir, path, begin, end string) (bool, error) {
	return DropCodexLoneMarkerAndTables(baseDir, path, begin, end, func([]string, string) bool { return false })
}

// DropCodexLoneMarkerAndTables removes a lone marker and the owned tables in one write.
func DropCodexLoneMarkerAndTables(baseDir, path, begin, end string, owned func(key []string, body string) bool) (dropped bool, err error) {
	err = editCodexConfig(baseDir, path, func(content string) (string, bool, error) {
		// Before the marker count below: a marker line inside a string is a client's text, not a block.
		quoted, whereErr := WhereCodexMarkers(path, content, begin, end)
		if whereErr != nil {
			return "", false, whereErr
		}
		if quoted {
			return "", false, nil
		}
		var next string
		next, dropped = repairLoneMarker(content, begin, end)
		if !dropped {
			return "", false, nil
		}
		next, _ = stripCodexOrphanTables(next, owned)
		return next, true, safewrite.CheckPath(baseDir, path)
	})
	if err != nil {
		return false, err
	}
	return dropped, nil
}

// repairLoneMarker drops the lone marker line of the block, if there is one.
func repairLoneMarker(content, begin, end string) (string, bool) {
	start, stop, ok := blocktext.LoneMarker(content, begin, end)
	if !ok {
		return content, false
	}
	return content[:start] + content[stop:], true
}

// CodexOrphanTables is the read-only half of AdoptCodexOrphanTables: it
// reports the keys of the tables outside Cartographer's managed blocks that
// owned claims, without touching the file. `cartographer doctor` (D143) is
// diagnosis only, so it can never call the adopting variant.
func CodexOrphanTables(path string, owned func(key []string, body string) bool) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, orphans := stripCodexOrphanTables(string(data), owned)
	return orphans, nil
}

// CodexMCPTableOwner returns an owned-predicate (see AdoptCodexOrphanTables)
// matching the [mcp_servers.<name>] tables declared in blockBody, the body of a
// managed block about to be written: those, and only those, are the tables that
// block is the single source of truth for.
func CodexMCPTableOwner(blockBody string) func(key []string, body string) bool {
	names := codexServerNames(blockBody)
	return func(key []string, _ string) bool {
		if len(key) < 2 || key[0] != "mcp_servers" {
			return false
		}
		for _, name := range names {
			if key[1] == name {
				return true
			}
		}
		return false
	}
}

// CodexMCPTable returns the text of the [mcp_servers.<name>] table in a Codex
// config.toml, header included and its sub-tables left out, wherever it sits in
// the file. Read-only: it is how a caller learns what an entry says without
// parsing the user's TOML.
func CodexMCPTable(content, name string) (string, bool) {
	for _, g := range codexTableGroups(content) {
		if len(g.key) != 2 || g.key[0] != "mcp_servers" || g.key[1] != name {
			continue
		}
		table := content[g.start:g.end]
		for i, l := range codexLines(table) {
			if l.key != nil && i > 0 {
				return strings.TrimSuffix(table[:l.start], "\n"), true
			}
		}
		return table, true
	}
	return "", false
}

// codexTableGroup is the byte range [start, end) of a top-level table header
// plus its body and its sub-tables, keyed by the header's segments.
type codexTableGroup struct {
	key        []string
	start, end int
}

// stripCodexOrphanTables returns content without the table groups owned
// recognizes outside every Cartographer-managed block, plus their keys.
func stripCodexOrphanTables(content string, owned func(key []string, body string) bool) (string, []string) {
	managed := codexManagedSpans(content)

	var removed []string
	kept := make([]string, 0, 2)
	last := 0
	for _, g := range codexTableGroups(content) {
		if overlapsAny(g, managed) || !owned(g.key, content[g.start:g.end]) {
			continue
		}
		kept = append(kept, content[last:g.start])
		last = g.end
		removed = append(removed, strings.Join(g.key, "."))
	}
	if len(removed) == 0 {
		return content, nil
	}
	kept = append(kept, content[last:])

	out := kept[0]
	for _, chunk := range kept[1:] {
		out = joinSeam(out, chunk)
	}
	return out, removed
}

// joinSeam concatenates the two sides of a removed span, keeping at most one
// blank line between them: the span may have taken its own trailing blank line
// with it while the previous one is still there, and the result must not
// accumulate blank lines at every removal.
func joinSeam(before, after string) string {
	head := strings.TrimRight(before, "\n")
	tail := strings.TrimLeft(after, "\n")
	if head == "" {
		return tail
	}
	if tail == "" {
		return head + "\n"
	}
	separators := len(before) - len(head) + len(after) - len(tail)
	if separators > 2 {
		separators = 2
	}
	return head + strings.Repeat("\n", separators) + tail
}

// codexLine is one line of config.toml: its byte range, the table key it
// declares (nil if no header) and whether it is a comment. A line going on with
// an earlier value is cont, and neither; inString inside a multi-line string.
type codexLine struct {
	start, end     int
	key            []string
	comment        bool
	cont, inString bool
}

// codexLines splits content into lines, classifying each one.
func codexLines(content string) []codexLine {
	var lines []codexLine
	// A value's open brackets and string, as CheckTOMLSyntax follows them.
	depth, multi := 0, ""
	for off := 0; off < len(content); {
		end := len(content)
		if i := strings.IndexByte(content[off:], '\n'); i >= 0 {
			end = off + i + 1
		}
		l := codexLine{start: off, end: end}
		raw := strings.TrimRight(content[off:end], "\r\n")
		text := strings.TrimSpace(raw)
		switch {
		case multi != "":
			l.cont, l.inString = true, true
			if rest, ok := skipMultiline(raw, multi); ok {
				depth, multi, _ = scanValue(rest, depth)
			}
		case depth > 0:
			l.cont = true
			depth, multi, _ = scanValue(raw, depth)
		case strings.HasPrefix(text, "#"):
			l.comment = true
		default:
			if l.key, _ = codexTableHeaderKey(text); l.key == nil {
				if eq := keyEnd(text); eq >= 0 {
					depth, multi, _ = scanValue(text[eq+1:], 0)
				}
			}
		}
		lines = append(lines, l)
		off = end
	}
	return lines
}

// codexTableHeaderKey returns the key segments declared by line if it is a
// table or array-of-tables header, unquoted so a bare and a quoted spelling of
// the same name compare equal.
func codexTableHeaderKey(line string) ([]string, bool) {
	text := strings.TrimSpace(line)
	if !strings.HasPrefix(text, "[") {
		return nil, false
	}
	key, err := parseTOMLHeader(text)
	return key, err == nil
}

// splitTOMLKey splits a dotted TOML key into its segments, unquoting the quoted
// ones — which may contain dots themselves (hooks.state."…/config.toml:…"), so
// a plain split on "." would not do. Returns false for anything that is not a
// well-formed dotted key, so a line that merely looks like a header (a
// multi-line array's "[...]" continuation) is not mistaken for one.
func splitTOMLKey(key string) ([]string, bool) {
	var segments []string
	rest := strings.TrimSpace(key)
	for {
		var segment string
		switch {
		case strings.HasPrefix(rest, `"`), strings.HasPrefix(rest, `'`):
			quote := rest[0]
			end := -1
			for i := 1; i < len(rest); i++ {
				if rest[i] == '\\' && quote == '"' {
					i++
					continue
				}
				if rest[i] == quote {
					end = i
					break
				}
			}
			if end < 0 {
				return nil, false
			}
			segment = unquoteTOMLSegment(rest[1:end], quote)
			rest = rest[end+1:]
		default:
			end := strings.IndexFunc(rest, func(r rune) bool { return !isBareKeyRune(r) })
			if end == 0 {
				return nil, false
			}
			if end < 0 {
				end = len(rest)
			}
			segment = rest[:end]
			rest = rest[end:]
		}
		segments = append(segments, segment)

		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			return segments, true
		}
		if rest[0] != '.' {
			return nil, false
		}
		rest = strings.TrimLeft(rest[1:], " \t")
	}
}

// unquoteTOMLSegment undoes the escaping QuoteTOMLString applies, for basic
// (double-quoted) strings; literal (single-quoted) strings have no escapes.
func unquoteTOMLSegment(s string, quote byte) string {
	if quote != '"' || !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n", `\r`, "\r", `\t`, "\t")
	return r.Replace(s)
}

// CodexTableStringValue returns the decoded value of the first top-level
// `key = <string>` assignment in body — a table's text as produced by
// codexTableGroups (or any string containing one) — and whether one was
// found. Handles the four TOML string forms: basic `"…"` (with the escapes
// QuoteTOMLString produces), literal `'…'`, multi-line literal (opened and
// closed with three single quotes — what Codex emits when it re-serializes
// a value we wrote as a basic string) and multi-line basic `"""…"""`
// (QuoteTOMLMultiline's own form). A
// multi-line form whose opening delimiter is immediately followed by a
// newline drops that first newline, per the TOML spec. Returns false — never
// a guess — for a missing key or a non-string value (bool, number, array,
// ...); the caller decides what a non-match means (D127).
func CodexTableStringValue(body, key string) (string, bool) {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, key) {
			continue
		}
		rest := strings.TrimSpace(trimmed[len(key):])
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		return decodeTOMLStringValue(strings.TrimSpace(rest[1:]), lines, i)
	}
	return "", false
}

// decodeTOMLStringValue decodes rest — the text of an assignment's value,
// starting at the opening delimiter — dispatching on which of the four TOML
// string forms it opens. lines/lineIdx let a multi-line form keep consuming
// lines of body past the assignment's own line until its closing delimiter.
func decodeTOMLStringValue(rest string, lines []string, lineIdx int) (string, bool) {
	switch {
	case strings.HasPrefix(rest, `"""`):
		return decodeMultilineTOMLString(rest[3:], lines, lineIdx, `"""`, true)
	case strings.HasPrefix(rest, `'''`):
		return decodeMultilineTOMLString(rest[3:], lines, lineIdx, `'''`, false)
	case strings.HasPrefix(rest, `"`):
		return decodeQuotedTOMLValue(rest, '"')
	case strings.HasPrefix(rest, `'`):
		return decodeQuotedTOMLValue(rest, '\'')
	default:
		return "", false
	}
}

// decodeQuotedTOMLValue decodes a single-line basic (`"…"`, quote is `"`) or
// literal (`'…'`, quote is `'`) string value starting at rest[0]. Basic
// strings have their backslash escapes undone (unquoteTOMLSegment); literal
// strings have none.
func decodeQuotedTOMLValue(rest string, quote byte) (string, bool) {
	end := -1
	for i := 1; i < len(rest); i++ {
		if rest[i] == '\\' && quote == '"' {
			i++
			continue
		}
		if rest[i] == quote {
			end = i
			break
		}
	}
	if end < 0 {
		return "", false
	}
	return unquoteTOMLSegment(rest[1:end], quote), true
}

// decodeMultilineTOMLString decodes a multi-line string value whose opening
// delimiter (delim, already stripped from rest) sits on lines[lineIdx];
// consumes further lines of lines until delim closes it. basic strings get
// their backslash escapes undone (unquoteTOMLSegment), literal strings none —
// same distinction as decodeQuotedTOMLValue, just spanning lines. The first
// newline right after the opening delimiter, if any, is not part of the
// value (TOML spec).
func decodeMultilineTOMLString(rest string, lines []string, lineIdx int, delim string, basic bool) (string, bool) {
	text := rest
	for i := lineIdx + 1; ; i++ {
		if idx := strings.Index(text, delim); idx >= 0 {
			content := strings.TrimPrefix(text[:idx], "\n")
			if basic {
				content = unquoteTOMLSegment(content, '"')
			}
			return content, true
		}
		if i >= len(lines) {
			return "", false
		}
		text += "\n" + lines[i]
	}
}

func isBareKeyRune(r rune) bool {
	return r == '-' || r == '_' ||
		(r >= '0' && r <= '9') ||
		(r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z')
}

// codexTableGroups returns the top-level table groups of content, in order. A
// group is a table header plus everything up to the next header that is not one
// of its sub-tables — so [mcp_servers.x] carries [mcp_servers.x.env] with it,
// and [[hooks.E]] carries its [[hooks.E.hooks]]. Comment lines directly above
// the next header introduce it and are left out of the group, and a marker of
// ours ends it.
func codexTableGroups(content string) []codexTableGroup {
	lines := codexLines(content)
	var groups []codexTableGroup
	for i := 0; i < len(lines); i++ {
		if lines[i].key == nil {
			continue
		}
		g := codexTableGroup{key: lines[i].key, start: lines[i].start, end: len(content)}
		next := i + 1
		for ; next < len(lines); next++ {
			if lines[next].key != nil && !isSubKey(lines[next].key, g.key) {
				break
			}
			// A marker of ours ends a group too: a sub-table past an end marker
			// is outside the block its server is in, and is adopted by itself.
			if lines[next].comment && codexManagedMarker.MatchString(strings.TrimSpace(content[lines[next].start:lines[next].end])) {
				break
			}
		}
		if next < len(lines) {
			g.end = lines[next].start
			for k := next - 1; k > i && lines[k].comment; k-- {
				g.end = lines[k].start
			}
		}
		groups = append(groups, g)
		i = next - 1
	}
	return groups
}

// isSubKey reports whether key is a sub-table of root.
func isSubKey(key, root []string) bool {
	if len(key) <= len(root) {
		return false
	}
	for i, segment := range root {
		if key[i] != segment {
			return false
		}
	}
	return true
}

// span is a byte range [start, end) of a config.toml, covered by the
// Cartographer-managed block identified by id — the block id parsed from its
// marker ("# cartographer:<id>:begin" / ":end"). bodyStart/bodyEnd are the
// range strictly between the two marker lines (the marker lines themselves
// excluded): table-group discovery must stay inside it, or the last group in
// the block would absorb the end marker's own comment line.
type span struct {
	start, end         int
	bodyStart, bodyEnd int
	id                 string
}

// codexManagedSpans returns the byte ranges covered by the Cartographer-managed
// blocks of content, marker lines included — every block, not just the one
// being written: an orphan is by definition a table no managed block delimits,
// so a table another block owns (another hook, another MCP server) must never
// be adopted.
func codexManagedSpans(content string) []span {
	open := map[string]int{}
	openBody := map[string]int{}
	var spans []span
	for _, l := range codexLines(content) {
		if !l.comment {
			continue
		}
		m := codexManagedMarker.FindStringSubmatch(strings.TrimSpace(content[l.start:l.end]))
		if m == nil {
			continue
		}
		if m[2] == "begin" {
			open[m[1]] = l.start
			openBody[m[1]] = l.end
			continue
		}
		if start, ok := open[m[1]]; ok {
			spans = append(spans, span{start: start, end: l.end, bodyStart: openBody[m[1]], bodyEnd: l.start, id: m[1]})
			delete(open, m[1])
			delete(openBody, m[1])
		}
	}
	return spans
}

// codexManagedSpanByID returns content's Cartographer-managed span whose
// block id matches id, and whether one was found — false if the block is
// absent, or its begin marker has no matching end (codexManagedSpans only
// ever emits closed spans).
func codexManagedSpanByID(content, id string) (span, bool) {
	for _, s := range codexManagedSpans(content) {
		if s.id == id {
			return s, true
		}
	}
	return span{}, false
}

// codexMarkerBlockID extracts the block id a Cartographer marker line
// encodes ("# cartographer:<id>:begin" / ":end" — the display text after the
// begin marker's " — " is not part of it, same as ReplaceBetween's "stable"
// prefix), and whether marker is a well-formed one. Lets a caller holding
// just a begin/end marker string, not the whole file, find its own span among
// codexManagedSpans's.
func codexMarkerBlockID(marker string) (string, bool) {
	m := codexManagedMarker.FindStringSubmatch(strings.TrimSpace(marker))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// overlapsAny reports whether g overlaps any of the spans.
func overlapsAny(g codexTableGroup, spans []span) bool {
	for _, s := range spans {
		if g.start < s.end && s.start < g.end {
			return true
		}
	}
	return false
}

// codexTableGroupsInRange is codexTableGroups restricted to r: groups are
// computed against r's own text, so a group can never spill past r.end into
// content outside it (the same rule codexTableGroups applies at end-of-file
// applies here at end-of-span instead) — offsets are then translated back
// into content's coordinates.
func codexTableGroupsInRange(content string, r span) []codexTableGroup {
	groups := codexTableGroups(content[r.start:r.end])
	for i := range groups {
		groups[i].start += r.start
		groups[i].end += r.start
	}
	return groups
}

// codexBodyHeaderKeys returns the key of every table header declared in
// body, in the order they appear — the tables a managed block's next
// contents (about to replace the span) declares.
func codexBodyHeaderKeys(body string) [][]string {
	var keys [][]string
	for _, l := range codexLines(body) {
		if l.key != nil {
			keys = append(keys, l.key)
		}
	}
	return keys
}

// keyDeclaredIn reports whether key exactly matches one of keys, segment by
// segment — segments are already unquoted by splitTOMLKey, so a bare and a
// quoted spelling of the same key compare equal.
func keyDeclaredIn(key []string, keys [][]string) bool {
	for _, k := range keys {
		if keysEqual(key, k) {
			return true
		}
	}
	return false
}

func keysEqual(a, b []string) bool {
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

// EvictForeignTablesFromBlock moves out of the Cartographer-managed block
// delimited by begin/end, in the config.toml at path, every top-level table
// group that newBody — the block's next contents, about to replace the span
// via blocktext.Write — does not declare. Codex records its own bookkeeping
// (e.g. [hooks.state."…"] trusted-hash tables) positionally after the last
// table it finds in the file, which in a Cartographer-managed config.toml can
// land inside our span; blocktext.Write would otherwise destroy it along with
// the rest of the block on the next rewrite, silently losing state that is
// entirely Codex's own (D99's codexHookTableOwner deliberately leaves it
// alone for the same reason).
//
// Foreign groups are cut from the span, verbatim, and re-inserted, in file
// order, immediately before the begin marker line, separated from their
// neighbours by at most one blank line — never merged or reformatted (D58:
// config.toml is never parsed/re-serialized). A key declared both inside the
// span and in newBody is ours: it is left in the block for blocktext.Write to
// overwrite, never relocated.
//
// Returns the relocated keys (dotted, as segments joined) in file order, so
// the caller can warn; no-op with no error if the file or the block is
// absent, or nothing in the span is foreign.
func EvictForeignTablesFromBlock(path, begin, end, newBody string) ([]string, error) {
	ownKeys := codexBodyHeaderKeys(newBody)
	return EvictTablesFromBlock(path, begin, end, func(key []string) bool {
		return keyDeclaredIn(key, ownKeys)
	})
}

// EvictTablesFromBlock is EvictForeignTablesFromBlock with the ownership test
// passed in: every top-level table group inside the block for which ours is
// false is moved out, verbatim, to just before the begin marker. It serves a
// caller that is about to delete the block rather than rewrite it, and so has
// no next body to declare its keys (D58 hook blocks migrated out by D230: a
// table Codex placed inside one, such as [notice], belongs to the user and
// must outlive the block).
func EvictTablesFromBlock(path, begin, end string, ours func(key []string) bool) ([]string, error) {
	return EvictTablesFromBlockUnder(filepath.Dir(path), path, begin, end, ours)
}

// EvictTablesFromBlockUnder is EvictTablesFromBlock for a file under the client
// base dir baseDir, with the refusal of AdoptCodexOrphanTablesUnder.
func EvictTablesFromBlockUnder(baseDir, path, begin, end string, ours func(key []string) bool) (relocated []string, err error) {
	err = editCodexConfig(baseDir, path, func(content string) (string, bool, error) {
		var next string
		next, relocated = evictCodexTables(content, begin, end, ours)
		return next, len(relocated) > 0, nil
	})
	if err != nil {
		return nil, err
	}
	return relocated, nil
}

// evictCodexTables moves the tables not ours before the block, and returns their keys.
func evictCodexTables(content, begin, end string, ours func(key []string) bool) (string, []string) {
	beginID, ok := codexMarkerBlockID(begin)
	if !ok {
		return content, nil
	}
	if endID, ok := codexMarkerBlockID(end); !ok || endID != beginID {
		return content, nil
	}
	target, ok := codexManagedSpanByID(content, beginID)
	if !ok {
		return content, nil
	}

	var foreign []codexTableGroup
	for _, g := range codexTableGroupsInRange(content, span{start: target.bodyStart, end: target.bodyEnd}) {
		if !ours(g.key) {
			foreign = append(foreign, g)
		}
	}
	if len(foreign) == 0 {
		return content, nil
	}

	relocated := make([]string, len(foreign))
	for i, g := range foreign {
		relocated[i] = strings.Join(g.key, ".")
	}
	// The keys below the end marker are the last table's: they move with it.
	all := codexTableGroupsInRange(content, span{start: target.bodyStart, end: target.bodyEnd})
	below := ""
	if last := foreign[len(foreign)-1]; last.start == all[len(all)-1].start {
		content, below = cutTrailingKeys(content, target.end)
	}
	return evictGroupsFromSpan(content, target, foreign, below), relocated
}

// evictGroupsFromSpan cuts foreign (in file order, all within target) out of
// content and re-inserts their verbatim text, stitched together and onto
// their neighbours via joinSeam's blank-line accounting, immediately before
// target's start (the begin marker line). below follows the last group.
func evictGroupsFromSpan(content string, target span, foreign []codexTableGroup, below string) string {
	spanPieces := make([]string, 0, len(foreign)+1)
	removed := make([]string, 0, len(foreign))
	last := target.start
	for _, g := range foreign {
		spanPieces = append(spanPieces, content[last:g.start])
		removed = append(removed, content[g.start:g.end])
		last = g.end
	}
	spanPieces = append(spanPieces, content[last:target.end])
	if below != "" {
		group := removed[len(removed)-1]
		kept := strings.TrimRight(group, "\r\n")
		removed[len(removed)-1] = kept + "\n" + below + strings.TrimPrefix(group[len(kept):], "\n")
	}

	strippedSpan := spanPieces[0]
	for _, p := range spanPieces[1:] {
		strippedSpan = joinSeam(strippedSpan, p)
	}

	relocated := removed[0]
	for _, r := range removed[1:] {
		relocated = joinSeam(relocated, r)
	}

	before := joinSeam(joinSeam(content[:target.start], relocated), strippedSpan)
	return before + content[target.end:]
}

// CodexHasEntry reports whether Codex's config under baseDir holds an MCP entry
// called name that a removal would take out: a [mcp_servers.<name>] table inside
// the managed block, or the pre-D58 .codex/config.json entry. Remove reports the
// block as removed whenever it exists, whatever it holds, so a caller listing
// what a sync removes asks this first and names only entries that are there
// (#1267).
func CodexHasEntry(name, baseDir string) bool {
	if data, err := os.ReadFile(filepath.Join(baseDir, ".codex", "config.toml")); err == nil {
		content := string(data)
		if i := strings.Index(content, codexBlockMarkerPrefix(codexMCPBlockBegin)); i >= 0 {
			if j := strings.Index(content[i:], codexMCPBlockEnd); j >= 0 {
				for _, line := range strings.Split(content[i:i+j], "\n") {
					if key, ok := codexTableHeaderKey(line); ok && len(key) >= 2 && key[0] == "mcp_servers" && key[1] == name {
						return true
					}
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(baseDir, ".codex", "config.json")); err == nil {
		var root struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(stripBOM(data), &root) == nil {
			_, ok := root.Servers[name]
			return ok
		}
	}
	return false
}

// codexBlockMarkerPrefix is the stable part of a begin marker, up to the first
// " — ": the tail is display text that older versions wrote differently
// (blocktext.ReplaceBetween).
func codexBlockMarkerPrefix(begin string) string {
	prefix, _, _ := strings.Cut(begin, " — ")
	return prefix
}
