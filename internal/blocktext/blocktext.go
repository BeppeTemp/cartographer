// Package blocktext implements the marker-delimited "managed block" primitive.
// It is used by every Cartographer feature that must own a slice of a hand-curated
// user file (comments, ordering, everything else preserved) without parsing
// the file's own format: the Codex MCP server entry and per-hook
// registrations in config.toml (D58, TOML `#` comment markers). Callers pass
// their own marker strings — this package only ever does substring
// search/replace on raw text, never anything format-aware. (The similar,
// independently-implemented instructions block in internal/provisioning, D56,
// predates this package and uses HTML comment markers; it was left as-is —
// see D58 for why.)
package blocktext

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// Write creates or rewrites the block delimited by begin/end (each marker on
// its own line) in the file at path, with body as its content:
//   - file absent → created with just the block (parent dirs made as needed);
//   - file present with both markers → only the text between them (markers
//     included) is replaced; every other byte in the file is left untouched;
//   - file present without the markers (pre-existing, unrelated content) → the
//     block is appended at the end, separated from existing content by a
//     blank line.
//
// Idempotent: calling Write twice in a row with the same body produces the
// same file.
//
// baseDir is the client directory path lives under (home, or the project dir in
// workspace scope). Write refuses — with an error matching
// safewrite.ErrSymlinkDestination, before reading or writing anything — a path
// whose file, or any directory component below baseDir, is a symlink or
// otherwise not a plain file or directory. baseDir itself may be a link.
func Write(baseDir, path, begin, end, body string) error {
	return safewrite.RetryChanged(func() error { return writeOnce(baseDir, path, begin, end, body) })
}

// AfterRead is a test seam, run between the read of the file and its write.
var AfterRead = func() {}

func writeOnce(baseDir, path, begin, end, body string) error {
	if err := safewrite.CheckPath(baseDir, path); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	existed := !errors.Is(err, os.ErrNotExist)
	if existed && err != nil {
		return err
	}
	AfterRead()

	next, err := Merge(path, string(data), begin, end, body)
	if err != nil {
		return err
	}
	if !existed {
		// Unrecorded on purpose: a directory this creates is never removed
		// (docs/sync.md §Pruning); blocktext cannot import the configurator's ledger.
		if err := safewrite.MkdirAllNoFollow(baseDir, filepath.Dir(path), 0o755); err != nil {
			return err
		}
	} else if next == string(data) {
		return nil
	}
	_, err = safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(next), 0o644, data, existed)
	return err
}

// Merge is Write on content: the block replaced or appended, a corrupted one refused.
func Merge(path, content, begin, end, body string) (string, error) {
	block := begin + "\n" + strings.TrimRight(body, "\n") + "\n" + end + "\n"
	replaced, outcome := ReplaceBlock(content, begin, end, block)
	switch outcome {
	case Corrupted:
		return "", corruptedError(path)
	case Found:
		return replaced, nil
	}
	return appendBlock(content, block), nil
}

// Remove strips the block delimited by begin/end (markers included) from the
// file at path, if present. If that leaves the file empty or whitespace-only,
// the file itself is removed (covers a file dedicated to a single block).
// Returns whether a block was found (and, unless dryRun, removed); (false,
// nil) if the file doesn't exist or doesn't contain the markers. If dryRun is
// true, computes and returns what would happen without writing anything.
//
// baseDir and the refusal are those of Write, but the refusal applies only when
// a block was found: a file with nothing of ours in it is a no-op and never an
// error. A dry run refuses too when it would have changed something, so it
// reports what the real run would do.
func Remove(baseDir, path, begin, end string, dryRun bool) (removed bool, err error) {
	return RemoveAfter(baseDir, path, begin, end, dryRun, nil)
}

// RemoveAfter is Remove with the content of a found block's file passed through
// prepare first, so that what belongs to the block and sits outside it goes in
// the same write. prepare must leave the marker lines alone; its error stops the
// removal.
func RemoveAfter(baseDir, path, begin, end string, dryRun bool, prepare func(content string) (string, error)) (removed bool, err error) {
	return RemoveAfterKeepEmpty(baseDir, path, begin, end, dryRun, prepare, false)
}

// RemoveAfterKeepEmpty is RemoveAfter with keepEmpty: the caller's decision that a
// file the removal leaves empty stays, written with what is left, instead of going.
func RemoveAfterKeepEmpty(baseDir, path, begin, end string, dryRun bool, prepare func(content string) (string, error), keepEmpty bool) (removed bool, err error) {
	err = safewrite.RetryChanged(func() error {
		removed, err = removeOnce(baseDir, path, begin, end, dryRun, prepare, keepEmpty)
		return err
	})
	return removed, err
}

func removeOnce(baseDir, path, begin, end string, dryRun bool, prepare func(string) (string, error), keepEmpty bool) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	AfterRead()

	content := string(data)
	stripped, outcome := ReplaceBlock(content, begin, end, "")
	if outcome == Corrupted {
		return false, corruptedError(path)
	}
	if outcome != Found {
		return false, nil
	}
	if prepare != nil {
		prepared, err := prepare(content)
		if err != nil {
			return false, err
		}
		stripped, _ = ReplaceBlock(prepared, begin, end, "")
	}
	if err := safewrite.CheckPath(baseDir, path); err != nil {
		return false, err
	}
	if dryRun {
		return true, nil
	}
	if strings.TrimSpace(stripped) == "" && !keepEmpty {
		// A listed leaf link is never removed: the file is rewritten through it.
		if err := safewrite.RemoveIfUnchanged(baseDir, path, data); !errors.Is(err, safewrite.ErrLinkedLeaf) {
			return err == nil, err
		}
	}
	_, err = safewrite.WriteFileAtomicNoFollowIfUnchanged(baseDir, path, []byte(stripped), 0o644, data, true)
	return err == nil, err
}

// ErrCorruptedBlock is returned (wrapped, naming the file) by Write and Remove
// when the file does not hold exactly one begin line followed by one end line:
// a begin whose end was lost, a second begin before the end, an end before the
// begin. The file is left untouched: cutting from the first begin to the next
// end would delete the user's text in between, and appending a second block
// would duplicate the entries. `cartographer doctor` reports the malformed block.
var ErrCorruptedBlock = errors.New("marker block is corrupted (not exactly one begin followed by one end)")

func corruptedError(path string) error {
	return fmt.Errorf("%s: %w; left untouched, fix the markers by hand (`cartographer doctor` lists the file)", path, ErrCorruptedBlock)
}

// Outcome says what ReplaceBlock found.
type Outcome int

const (
	// Absent: neither marker appears on a line of its own.
	Absent Outcome = iota
	// Found: exactly one begin line followed by exactly one end line.
	Found
	// Corrupted: any other combination of marker lines.
	Corrupted
)

// BeginStable is the part of a begin marker that identifies it: everything up
// to the first " — " (em dash). The tail is display text, older versions wrote
// it in a different language.
func BeginStable(begin string) string {
	if i := strings.Index(begin, " — "); i != -1 {
		return begin[:i]
	}
	return begin
}

// ReplaceBlock is the integrity-checked form of ReplaceBetween (#1502). Markers
// are whole lines: a begin line starts (at column 0) with the stable prefix of
// begin, an end line is end, both ignoring trailing blanks and "\r". A marker
// quoted in the middle of a line is text. Exactly one begin followed by exactly
// one end is Found and the text from the begin line through the end line (plus
// its terminator) is replaced; no marker line at all is Absent; every other
// shape is Corrupted and content comes back unchanged.
func ReplaceBlock(content, begin, end, replacement string) (string, Outcome) {
	start, stop, outcome := BlockRange(content, begin, end)
	if outcome != Found {
		return content, outcome
	}
	return content[:start] + replacement + content[stop:], Found
}

// BlockRange is the locator ReplaceBlock replaces through: with the same rules
// (whole marker lines, exactly one begin followed by exactly one end), the byte
// range of a Found block, from the start of its begin line to just after the
// terminator of its end line. For any other outcome start and stop are 0.
func BlockRange(content, begin, end string) (start, stop int, outcome Outcome) {
	lines := markerLines(content, begin, end)
	if len(lines) == 0 {
		return 0, 0, Absent
	}
	if len(lines) != 2 || !lines[0].begin || lines[1].begin {
		return 0, 0, Corrupted
	}
	return lines[0].start, lines[1].stop, Found
}

// markerLine is one whole marker line of a block: its byte range, terminator
// included, and whether it is the begin side.
type markerLine struct {
	start, stop int
	begin       bool
}

// markerLines returns the marker lines of the block begin/end in content, in
// order, with the rules of BlockRange.
func markerLines(content, begin, end string) []markerLine {
	stable := BeginStable(begin)
	var out []markerLine
	for off := 0; off < len(content); {
		nl := strings.IndexByte(content[off:], '\n')
		lineEnd := len(content)
		next := len(content)
		if nl >= 0 {
			lineEnd = off + nl
			next = lineEnd + 1
		}
		line := strings.TrimRight(content[off:lineEnd], " \t\r")
		switch {
		case isBeginLine(line, stable):
			out = append(out, markerLine{start: off, stop: next, begin: true})
		case line == end:
			out = append(out, markerLine{start: off, stop: next})
		}
		off = next
	}
	return out
}

// isBeginLine reports whether line is a begin marker of stable: the stable
// prefix, then the end of the line or a blank (the " — " display tail, an HTML
// comment's " -->"). A longer identifier is another marker:
// "# cartographer:mcp:beginner:begin" is a per-name block, not
// "# cartographer:mcp:begin".
func isBeginLine(line, stable string) bool {
	if !strings.HasPrefix(line, stable) {
		return false
	}
	rest := line[len(stable):]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t'
}

// LoneMarker reports the byte range of the only marker line of the block
// begin/end in content, terminator included, when the block is down to that
// one line: a begin whose end is gone, or an end whose begin is gone. Every
// other shape, sound or corrupted, is not lone. It locates and never edits:
// whether a lone line may be dropped is the caller's decision, taken for
// Codex's config.toml only (D2474).
func LoneMarker(content, begin, end string) (start, stop int, ok bool) {
	lines := markerLines(content, begin, end)
	if len(lines) != 1 {
		return 0, 0, false
	}
	return lines[0].start, lines[0].stop, true
}

// CheckFile reports ErrCorruptedBlock (wrapped) when the file at path holds a
// corrupted block, and nil when it is absent, unreadable, or sound. For a
// caller that must not edit the file before Write would refuse it anyway.
func CheckFile(path, begin, end string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if _, o := ReplaceBlock(string(data), begin, end, ""); o == Corrupted {
		return corruptedError(path)
	}
	return nil
}

// ReplaceBetween is the legacy locator with no integrity check (first begin,
// first end after it, anywhere in a line); new writers use ReplaceBlock. It
// returns content with the text between begin and end (markers
// included, plus one trailing newline if present right after end) replaced by
// replacement, and true — or content unchanged and false if begin/end don't
// both appear, in order.
//
// The begin marker is recognized by its stable prefix: everything up to the
// first " — " (em dash). The human-readable tail after the dash is display
// text, not marker identity — older versions wrote it in a different language,
// and matching the full current string would miss their blocks and duplicate
// the block on the next write.
func ReplaceBetween(content, begin, end, replacement string) (string, bool) {
	stable := begin
	if i := strings.Index(begin, " — "); i != -1 {
		stable = begin[:i]
	}
	beginIdx := strings.Index(content, stable)
	if beginIdx == -1 {
		return content, false
	}
	endMarkerIdx := strings.Index(content[beginIdx:], end)
	if endMarkerIdx == -1 {
		return content, false
	}
	endIdx := beginIdx + endMarkerIdx + len(end)
	// Consume a single trailing newline after the end marker so repeated
	// writes/removals don't accumulate blank lines.
	if endIdx < len(content) && content[endIdx] == '\n' {
		endIdx++
	}
	return content[:beginIdx] + replacement + content[endIdx:], true
}

// appendBlock appends block at the end of content, separated by a blank line.
// content's trailing newlines are normalized to none before the separator, so
// repeated appends stay idempotent regardless of the file's original trailing
// newline count.
func appendBlock(content, block string) string {
	trimmed := strings.TrimRight(content, "\n")
	if trimmed == "" {
		return block
	}
	return trimmed + "\n\n" + block
}

// Upsert puts block (the whole block, markers and a final newline included) into
// content: it replaces the one begin..end block when there is one, appends it
// when there is none, and returns ErrCorruptedBlock (content untouched) for any
// other shape. Unlike the file-based Write it adds no blank separator line: a
// missing trailing newline is added once and the block follows directly, so
// ReplaceBlock(..., "") restores the original text byte for byte when it ended
// with a newline (every crontab does). A text that did not gets that one
// newline: removal cannot know whether the newline was the user's or ours, and
// guessing would eat a user's own blank-line ending.
func Upsert(content, begin, end, block string) (string, error) {
	out, o := ReplaceBlock(content, begin, end, block)
	switch o {
	case Found:
		return out, nil
	case Corrupted:
		return content, ErrCorruptedBlock
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + block, nil
}
