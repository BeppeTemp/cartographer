package mcpserver

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// transferLogHead matches the heading line of a server-generated cross-KB log
// entry ("concept_transfer (2 concept(s) from kb-a):", "artifact_move (1
// artifact(s) to kb-b):"), written by concept_transfer and artifact_move; the
// third group is the other KB. Its body is one "- " line per moved page naming
// that KB and an id in it.
var transferLogHead = regexp.MustCompile(`^(concept_transfer|artifact_move) \(\d+ (?:concept|artifact)\(s\) (?:from|to) (.+)\):$`)

// redactLogText cuts every server-generated cross-KB entry of a log.md text to
// its tool name when the caller cannot reach the KB it names: the same rule as
// the commit history (redactForeign), so the log tells no more than the
// history of the same write. Text that is no such entry is returned as it is.
func redactLogText(ctx requestContext, text string) string {
	if !strings.Contains(text, "concept_transfer (") && !strings.Contains(text, "artifact_move (") {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		m := transferLogHead.FindStringSubmatch(strings.TrimRight(lines[i], "\r"))
		if m == nil || reachesKB(ctx, m[2]) {
			out = append(out, lines[i])
			continue
		}
		out = append(out, m[1]+":")
		for i+1 < len(lines) && strings.HasPrefix(lines[i+1], "- ") {
			i++
		}
	}
	return strings.Join(out, "\n")
}

// redactCutLogText cuts a text read from a file called "log.md" that stopped in
// the middle of a line (a truncated diff side) at its last whole line first, so
// a cut heading is not left half-written for the redaction to miss.
func redactCutLogText(ctx requestContext, text string, cut bool) string {
	if cut {
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			text = text[:i+1]
		} else {
			text = ""
		}
	}
	return redactLogText(ctx, text)
}

// isLogConcept reports whether id resolves to a log.md file (the root one or a
// map's), the one reserved file concept_read and the Atlas serve whose text the
// server generates. The file name is compared without regard to case: a
// case-insensitive filesystem opens log.md through "LOG" or "infra/Log". An
// expanded concept "infra/log" resolves to infra/log/index.md, a page.
func isLogConcept(k *kb.KB, id string) bool {
	rel, _ := k.ConceptRelPath(okf.ConceptID(id))
	return strings.EqualFold(path.Base(strings.ReplaceAll(rel, "\\", "/")), "log.md")
}

// reservedIDRefusal is the answer of a write tool to an id that resolves to a
// reserved file (log.md, index.md, _map.md, _archive.md, AGENTS.md): the one
// error the write itself gives, returned before the file is read, so the
// answer, a hint or a hash never depends on its content. An expanded concept
// whose folder carries a reserved name is a page (its body is <id>/index.md)
// and is not refused here.
func reservedIDRefusal(k *kb.KB, tool, id string) (ToolResult, bool) {
	file, ok := okf.ReservedIDFile(id)
	if !ok {
		return ToolResult{}, false
	}
	if _, expanded := k.ConceptRelPath(okf.ConceptID(id)); expanded {
		return ToolResult{}, false
	}
	return errorResult(fmt.Sprintf("%s %q: %v", tool, id, fmt.Errorf("%w: %s is a reserved file", okf.ErrInvalidConcept, file))), true
}

// redactLogData returns data with the cross-KB entries of its text redacted for
// the caller; the content hash is the file's unless something was cut.
func redactLogData(ctx requestContext, data *kb.ConceptData) *kb.ConceptData {
	c := *data
	c.Content = redactLogText(ctx, data.Content)
	c.Body = redactLogText(ctx, data.Body)
	c.FrontmatterRaw = redactLogText(ctx, data.FrontmatterRaw)
	if c.Content != data.Content {
		// The hash of the text the caller holds, not of the file: it must
		// not tell whether, or how much of, the entry was cut.
		c.ContentHash = okf.ContentHash(c.Content)
	}
	return &c
}
