// Package okf implements the Open Knowledge Format primitives for the Agentic Wiki.
// Handles concept IDs, raw frontmatter, section extraction, and normalized content-hash.
package okf

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"strings"
)

// Exported errors used by other packages.
var (
	ErrNotFound       = errors.New("concept not found")
	ErrStaleWrite     = errors.New("stale write: content-hash mismatch")
	ErrInvalidPath    = errors.New("invalid path")
	ErrInvalidConcept = errors.New("invalid concept")
)

// ServicesNamespace is the first ID segment of the service-descriptor
// namespace. Unlike every map, it is rooted at kb.Root, not DataRoot():
// ResolvePath is the one place that picks the root, and every operation that
// turns a concept ID into a physical path must go through it — a direct
// filepath.Join(kb.DataRoot(), id) lands in data/services/, which no read
// ever looks at (D269). For the same reason it is not a valid map or journal
// name (see CreateMapWithContract).
const ServicesNamespace = "services"

// ReservedMapNames is the one set of map names map_create and ScaffoldMap
// refuse (#1316); only ServicesNamespace today. The refusal text, the
// map_create description and the cold-start section of the initialize guide
// all read it, so the messages cannot drift. TRAP: `skills`, `agents`, `hooks`
// are filtered out of the maps list but are not refused here, on purpose.
var ReservedMapNames = []string{ServicesNamespace}

// ConceptID identifies a concept as a path relative to the KB root without the .md extension.
type ConceptID string

// reserved names at every hierarchy level.
var reservedNames = map[string]bool{
	"index.md":    true,
	"log.md":      true,
	"_map.md":     true,
	"_archive.md": true, // legacy Map descriptor (D77 WP1), still read-compat
	"AGENTS.md":   true,
}

// IsReserved returns true if the file name is reserved (index.md, log.md, _map.md, _archive.md, AGENTS.md).
func IsReserved(name string) bool {
	return reservedNames[name]
}

// ReservedIDFile returns the reserved file a ConceptID's last segment names,
// whatever its case: "log", "infra/Log" and "LOG" all name log.md, which a
// case-insensitive filesystem opens through any of them. ok is false for an id
// that names no reserved file. The lowercase segment "agents" is a concept id,
// not AGENTS.md.
func ReservedIDFile(id string) (file string, ok bool) {
	seg := strings.ReplaceAll(id, "\\", "/")
	if i := strings.LastIndex(seg, "/"); i >= 0 {
		seg = seg[i+1:]
	}
	for name := range reservedNames {
		if !strings.EqualFold(seg+".md", name) {
			continue
		}
		// AGENTS.md is reserved by its exact name only: the kebab-case id
		// "agents" ("team/agents") is a legal concept that was always writable.
		if seg+".md" != name && seg == strings.ToLower(seg) && name == "AGENTS.md" {
			continue
		}
		return name, true
	}
	return "", false
}

// isKebabSegment checks that a single path segment is valid kebab-case.
// Allowed characters: lowercase letters, digits, hyphens, dots (for extensions),
// underscores (for _archive.md), and the "." prefix for hidden directories.
func isKebabSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for _, r := range seg {
		if (r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '.' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// PathToID converts a relative path (e.g. "maintenance/cert-rotation.md")
// to the corresponding ConceptID (e.g. "maintenance/cert-rotation").
// Returns ErrInvalidPath if the path contains non-kebab-case segments.
func PathToID(relPath string) (ConceptID, error) {
	relPath = path.Clean(relPath)
	if strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, "..") {
		return "", ErrInvalidPath
	}

	id := strings.TrimSuffix(relPath, ".md")
	segments := strings.Split(id, "/")
	for _, seg := range segments {
		if !isKebabSegment(seg) {
			return "", fmt.Errorf("%w: non-kebab-case segment %q", ErrInvalidPath, seg)
		}
	}
	return ConceptID(id), nil
}

// ValidateID reports whether id is a canonical concept id: non-empty, relative,
// slash-separated, equal to path.Clean of itself, with no empty, "." or ".."
// segment and no backslash. A non-canonical id is refused with ErrInvalidPath
// instead of being cleaned, so the id that is authorized is the id that is
// resolved to a file.
func ValidateID(id string) error {
	if id == "" || strings.ContainsAny(id, "\\\x00") || strings.HasPrefix(id, "/") || path.Clean(id) != id {
		return fmt.Errorf("%w: non-canonical concept id", ErrInvalidPath)
	}
	for _, seg := range strings.Split(id, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: non-canonical concept id", ErrInvalidPath)
		}
	}
	return nil
}

// IDToPath converts a ConceptID to the relative path of the corresponding .md file.
// ConceptReadSizeGuard is the body size (bytes) above which concept_read returns
// an outline instead of the whole body. It lives here because two packages need
// it: mcpserver enforces it, and lint derives its own "too big" threshold from it
// (D159) — before that they were unrelated numbers, so a concept between them was
// simultaneously "too big, split it" and "fine, here it is whole", with nothing
// explaining the relationship.
const ConceptReadSizeGuard = 60000

func IDToPath(id ConceptID) string {
	return string(id) + ".md"
}

// SplitFrontmatter separates the raw YAML frontmatter block from the markdown body.
// The frontmatter is delimited by "---" lines (first and second occurrence).
// The frontmatter is returned as RAW text without YAML parsing.
func SplitFrontmatter(content string) (frontmatterRaw string, body string, hasFrontmatter bool) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	// A UTF-8 byte order mark before the delimiter is not content: without
	// this the whole block was taken for body and the next write prepended a
	// second frontmatter (D1558).
	content = strings.TrimPrefix(content, "\ufeff")

	// A file of exactly "---" opened a block it never closed: it has no
	// frontmatter, and slicing past the delimiter below would panic on it.
	if !strings.HasPrefix(content, "---\n") {
		return "", content, false
	}

	// Find the closing delimiter after the first "---" line.
	rest := content[4:] // skip "---\n"
	// An empty block: the closing delimiter is the very next line, so the
	// "\n---\n" search below (which needs a line before it) cannot see it.
	if rest == "---" {
		return "", "", true
	}
	if strings.HasPrefix(rest, "---\n") {
		return "", rest[4:], true
	}
	idx := strings.Index(rest, "\n---\n")
	if idx == -1 {
		// Check if it ends with "\n---" without a trailing newline.
		if strings.HasSuffix(rest, "\n---") {
			fm := rest[:len(rest)-4]
			return fm, "", true
		}
		return "", content, false
	}

	fm := rest[:idx]
	body = rest[idx+5:] // skip "\n---\n"
	return fm, body, true
}

// ExtractSection extracts the content under a markdown heading (matched by exact text)
// up to the next heading of equal or higher level.
// Returns the extracted content and true if found.
func ExtractSection(body string, heading string) (string, bool) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")

	// Determine the level of the target heading (number of leading '#').
	targetLevel := 0
	targetTitle := ""
	for _, r := range heading {
		if r == '#' {
			targetLevel++
		} else {
			break
		}
	}
	if targetLevel == 0 {
		// heading without '#': match at any level
		targetTitle = strings.TrimSpace(heading)
	} else {
		targetTitle = strings.TrimSpace(heading[targetLevel:])
	}

	headingEligible := headingEligibleLines(lines)

	startIdx := -1
	foundLevel := 0
	for i, line := range lines {
		if !headingEligible[i] {
			continue
		}
		level, title := parseHeading(line)
		if level == 0 {
			continue
		}
		if startIdx == -1 {
			match := false
			if targetLevel == 0 {
				match = title == targetTitle
			} else {
				match = level == targetLevel && title == targetTitle
			}
			if match {
				startIdx = i + 1
				foundLevel = level
			}
		} else {
			// Stop at the next heading of equal or higher level.
			if level <= foundLevel {
				section := strings.Join(lines[startIdx:i], "\n")
				return strings.TrimSpace(section), true
			}
		}
	}

	if startIdx == -1 {
		return "", false
	}
	section := strings.Join(lines[startIdx:], "\n")
	return strings.TrimSpace(section), true
}

// Heading describes one markdown heading found by ListHeadings, along with
// the byte size of the section it introduces.
type Heading struct {
	Level int
	Title string
	Bytes int
}

// ListHeadings returns every heading in body, in document order, with the
// byte size of each section — from the heading (excluded) up to the next
// heading of equal or higher level, or the end of the body. Same section
// boundary semantics as ExtractSection.
func ListHeadings(body string) []Heading {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")

	type raw struct {
		level    int
		title    string
		startIdx int // index into lines right after the heading line
	}
	headingEligible := headingEligibleLines(lines)

	var raws []raw
	for i, line := range lines {
		if !headingEligible[i] {
			continue
		}
		level, title := parseHeading(line)
		if level == 0 {
			continue
		}
		raws = append(raws, raw{level: level, title: title, startIdx: i + 1})
	}

	headings := make([]Heading, 0, len(raws))
	for i, r := range raws {
		endIdx := len(lines)
		for j := i + 1; j < len(raws); j++ {
			if raws[j].level <= r.level {
				endIdx = raws[j].startIdx - 1
				break
			}
		}
		section := strings.Join(lines[r.startIdx:endIdx], "\n")
		headings = append(headings, Heading{
			Level: r.level,
			Title: r.title,
			Bytes: len(section),
		})
	}
	return headings
}

// Section is one level-2 section of a body: search excerpts a large page's
// snippet from the best-matching one, and a hit does not name it (D1354).
type Section struct {
	// Heading is the heading line exactly as ExtractSection accepts it
	// ("## Title", level marks included).
	Heading string
	// Title is the heading text.
	Title string
	// Text is the section's content under its heading, including its ###
	// children, trimmed like ExtractSection's result.
	Text string
}

// Level2Sections returns the "##" sections of body in document order, with the
// same boundaries as ExtractSection and ListHeadings: CRLF is normalised, a
// heading inside a code fence is no heading, and a section runs to the next
// heading of level 2 or higher, so it contains its ### children. Text before
// the first "##" belongs to no section. A section whose title repeats an
// earlier one is dropped: ExtractSection returns the first match, so the later
// one could never be read back through its heading.
func Level2Sections(body string) []Section {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	eligible := headingEligibleLines(lines)

	type mark struct {
		idx   int
		level int
		title string
	}
	var marks []mark
	for i, line := range lines {
		if !eligible[i] {
			continue
		}
		if level, title := parseHeading(line); level > 0 {
			marks = append(marks, mark{i, level, title})
		}
	}
	var out []Section
	seen := map[string]bool{}
	for i, m := range marks {
		if m.level != 2 || m.title == "" || seen[m.title] {
			continue
		}
		seen[m.title] = true
		end := len(lines)
		for _, n := range marks[i+1:] {
			if n.level <= 2 {
				end = n.idx
				break
			}
		}
		out = append(out, Section{
			Heading: "## " + m.title,
			Title:   m.title,
			Text:    strings.TrimSpace(strings.Join(lines[m.idx+1:end], "\n")),
		})
	}
	return out
}

// headingEligibleLines returns, for each line, whether it may be parsed as a heading.
// Shared by ListHeadings, ExtractSection and SectionHashes so the three consumers agree
// on section boundaries, and on the fence rule of FenceKinds with the link and lint
// readers: a fence closes only on a run of its own character at least as long as the
// opener's, so a three-backtick line inside a four-backtick block is content. An
// unclosed fence extends to the end of the document.
func headingEligibleLines(lines []string) []bool {
	kinds := FenceKindsOf(lines)
	eligible := make([]bool, len(lines))
	for i, k := range kinds {
		eligible[i] = k == LineText
	}
	return eligible
}

// parseHeading parses a markdown line and returns the heading level (1-6) and title.
// Returns 0 if the line is not a heading.
func parseHeading(line string) (level int, title string) {
	if !strings.HasPrefix(line, "#") {
		return 0, ""
	}
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	if i > 6 {
		return 0, ""
	}
	if i >= len(line) || line[i] != ' ' {
		return 0, ""
	}
	return i, strings.TrimSpace(line[i+1:])
}

// ContentHash computes the sha256 (hex) of the content normalized per OKF rules:
//   - CRLF -> LF
//   - trailing spaces/tabs stripped per line
//   - trailing blank lines removed
//   - frontmatter: canonical key ordering (via ParseFrontmatter/CanonicalString),
//     falling back to raw frontmatter text if parsing fails
//   - frontmatter: "timestamp:" line always removed to avoid spurious stale_write errors
func ContentHash(content string) string {
	normalized := normalizeContent(content)
	sum := sha256.Sum256([]byte(normalized))
	return fmt.Sprintf("%x", sum)
}

// normalizeContent applies the normalizations described in ContentHash.
func normalizeContent(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")

	fm, body, hasFM := SplitFrontmatter(content)

	if hasFM {
		// Normalize frontmatter: use canonical ordering if parsing succeeds,
		// otherwise fall back to the raw text.
		var normalizedFM string
		if parsed, err := ParseFrontmatter(fm); err == nil {
			normalizedFM = parsed.CanonicalString()
		} else {
			normalizedFM = fm
		}
		normalizedFM = removeTimestampLine(normalizedFM)
		normalizedFM = trimTrailingWhitespaceLines(normalizedFM)
		body = trimTrailingWhitespaceLines(body)
		body = strings.TrimRight(body, "\n")
		normalizedFM = strings.TrimRight(normalizedFM, "\n")
		return "---\n" + normalizedFM + "\n---\n" + body
	}

	content = trimTrailingWhitespaceLines(content)
	content = strings.TrimRight(content, "\n")
	return content
}

// SectionHashes computes sha256 hashes (hex) for each heading section of the body.
// Returns a map of heading_text → hash. Also includes "_full" for the hash of the entire content.
// Only first- and second-level sections (# and ##) are considered.
func SectionHashes(content string) map[string]string {
	result := map[string]string{
		"_full": ContentHash(content),
	}

	_, body, _ := SplitFrontmatter(content)
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")

	type section struct {
		title   string
		level   int
		headIdx int // index of the heading line in lines
	}

	headingEligible := headingEligibleLines(lines)

	var sections []section
	for i, line := range lines {
		if !headingEligible[i] {
			continue
		}
		level, title := parseHeading(line)
		if level == 1 || level == 2 {
			sections = append(sections, section{title: title, level: level, headIdx: i})
		}
	}

	for i, s := range sections {
		// A section ends at the next heading of equal or higher level (numerically ≤).
		endIdx := len(lines)
		for j := i + 1; j < len(sections); j++ {
			if sections[j].level <= s.level {
				endIdx = sections[j].headIdx
				break
			}
		}
		contentLines := lines[s.headIdx+1 : endIdx]
		normalized := normalizeSectionContent(contentLines)
		sum := sha256.Sum256([]byte(normalized))
		result[s.title] = fmt.Sprintf("%x", sum)
	}

	return result
}

// normalizeSectionContent normalizes the lines of a section: strips trailing whitespace
// per line and removes trailing blank lines.
func normalizeSectionContent(lines []string) string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// removeTimestampLine removes all lines starting with "timestamp:" from the text.
func removeTimestampLine(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "timestamp:") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// trimTrailingWhitespaceLines strips spaces and tabs from the end of every line.
func trimTrailingWhitespaceLines(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.Join(lines, "\n")
}
