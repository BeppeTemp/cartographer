package mcpserver

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	gopath "path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

// --- atlas_overview ---

func toolAtlasOverview(k *kb.KB) Tool {
	return Tool{
		Name:        "atlas_overview",
		AlwaysLoad:  true,
		Description: "Root index.md plus the Maps and Journals with concept counts. structure: true adds the most central concepts and link-graph communities: where to start reading. How to work in this KB: kb_guide.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"structure":{"type":"boolean"}}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Structure bool `json:"structure"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}
			archives, err := k.ListArchives()
			if err != nil {
				return errorResult(fmt.Sprintf("list maps: %v", err)), nil
			}

			var sb strings.Builder
			if WholeVisible(ctx, k, false) {
				indexContent, err := k.ReadIndex("")
				if err != nil {
					return errorResult(fmt.Sprintf("read index.md: %v", relPathErr(err, k.Root))), nil
				}
				sb.WriteString(indexContent)
			}
			sb.WriteString("\n\n---\n\n## Maps & Journals\n\n")
			if len(archives) == 0 {
				sb.WriteString("No maps found.\n")
			} else {
				counts := visibleMapCounts(ctx, k)
				for _, a := range archives {
					if isReservedFolder(a) {
						continue
					}
					kind, description := "map", ""
					if meta, err := k.ReadArchiveMeta(a); err == nil {
						if v, ok := meta.Get("kind"); ok {
							kind, _ = v.(string)
						}
						description = mapDescriptionLine(meta)
					}
					if !VisibleCollection(ctx, k, a, kind) {
						continue
					}
					if description != "" {
						description = ": " + description
					}
					conceptCount, expandedCount := counts[a], 0
					if WholeVisible(ctx, k, false) {
						expandedCount, _ = k.ExpandedCount(a)
					}
					if expandedCount > 0 {
						sb.WriteString(fmt.Sprintf("- **%s** (%d concepts, %d expanded)%s\n", a, conceptCount, expandedCount, description))
					} else {
						sb.WriteString(fmt.Sprintf("- **%s** (%d concepts)%s\n", a, conceptCount, description))
					}
				}
			}
			if params.Structure {
				if err := writeAtlasStructure(&sb, ctx, k); err != nil {
					return errorResult(fmt.Sprintf("atlas structure: %v", err)), nil
				}
			}
			return textResult(sb.String()), nil
		},
	}
}

// mapDescriptionLine is a Map's `description` as a list of Maps shows it
// (atlas_overview, the kb_guide Map list, the UI overview): its first line,
// trimmed, cut at kb.MapDescriptionMax runes with "…". A write is refused past
// that, so only a hand edit is ever cut; map_list returns the value whole.
func mapDescriptionLine(meta *okf.Frontmatter) string {
	v, ok := meta.Get("description")
	if !ok {
		return ""
	}
	s, _ := v.(string)
	s = strings.TrimSpace(s)
	if i := strings.IndexFunc(s, isLineBreak); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > kb.MapDescriptionMax {
		s = string(r[:kb.MapDescriptionMax]) + "…"
	}
	return s
}

func isLineBreak(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029'
}

// --- index_get ---

// folderWithoutIndex reports whether dir names a folder of the KB's data,
// reached through no link, that holds no index.md. services/ is outside data.
func folderWithoutIndex(k *kb.KB, dir string) bool {
	rel := gopath.Clean(strings.Trim(dir, "/"))
	top, _, _ := strings.Cut(rel, "/")
	if !filepath.IsLocal(filepath.FromSlash(rel)) || top == kb.ServicesNamespace || k.RejectSymlinkedConceptPath(rel) != nil {
		return false
	}
	at := filepath.Join(k.DataRoot(), filepath.FromSlash(rel))
	if fi, err := os.Lstat(at); err != nil || !fi.IsDir() {
		return false
	}
	_, err := os.Lstat(filepath.Join(at, "index.md"))
	return errors.Is(err, fs.ErrNotExist)
}

func toolIndexGet(k *kb.KB) Tool {
	return Tool{
		Name:        "index_get",
		Description: "Reads a folder's index.md (root if empty). with_hash: {path, content, content_hash} (if_match for index_patch). Over 60 KB: outline unless full/with_hash; outline: true forces.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {
					"type": "string"
				},
				"with_hash": {
					"type": "boolean"
				},
				"outline": {
					"type": "boolean"
				},
				"full": {
					"type": "boolean"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path     string `json:"path"`
				WithHash bool   `json:"with_hash"`
				Outline  bool   `json:"outline"`
				Full     bool   `json:"full"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			if strings.HasSuffix(params.Path, ".md") {
				return errorResult(fmt.Sprintf("index_get %q: 'path' is the folder or map name (%q), not a file: the index.md of that folder is read for you; to read a page use concept_read with its id", params.Path, strings.TrimSuffix(gopath.Dir(params.Path), "."))), nil
			}
			content, err := k.ReadIndex(params.Path)
			if err != nil {
				if errors.Is(err, okf.ErrNotFound) && folderWithoutIndex(k, params.Path) {
					return errorResult(fmt.Sprintf("index_get %q: the folder exists and has no index page: concept_list with `scope` %q lists its pages", params.Path, strings.Trim(params.Path, "/"))), nil
				}
				if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, okf.ErrNotFound) {
					return errorResult(fmt.Sprintf("index_get %q: no such folder: 'path' is a map or folder name (e.g. \"tasks\"), and a page id is read with concept_read", params.Path)), nil
				}
				return errorResult(fmt.Sprintf("index_get %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}

			if params.Outline {
				result := map[string]interface{}{
					"path":          params.Path,
					"content_hash":  okf.ContentHash(content),
					"outline":       headingsToOutline(okf.ListHeadings(content)),
					"content_bytes": len(content),
				}
				return jsonResult(result), nil
			}

			// The guard measures the whole file, frontmatter included: a curated
			// index's frontmatter is three lines, and splitting it off would only
			// add a code path. Same threshold concept_read has used since D78 —
			// a third number would have to be reconciled with the lint one too.
			if !params.Full && !params.WithHash && len(content) > conceptReadSizeGuard {
				result := map[string]interface{}{
					"path":          params.Path,
					"content_hash":  okf.ContentHash(content),
					"outline":       headingsToOutline(okf.ListHeadings(content)),
					"content_bytes": len(content),
					"note": fmt.Sprintf("index is %d bytes (over the %d byte guard) — use the outline to "+
						"navigate, or 'full: true' to force the whole content", len(content), conceptReadSizeGuard),
				}
				return jsonResult(result), nil
			}

			if !params.WithHash {
				return textResult(content), nil
			}

			result := map[string]interface{}{
				"path":         params.Path,
				"content":      content,
				"content_hash": okf.ContentHash(content),
			}
			return jsonResult(result), nil
		},
	}
}

// --- concept_read ---

// conceptReadSizeGuard is the body size (bytes) above which concept_read
// returns an outline instead of the full content when neither 'section' nor
// 'outline' was requested — a 92 KB concept blew past a client's token
// budget and forced a workaround outside the MCP surface (D78). 'full: true'
// overrides the guard.
const conceptReadSizeGuard = okf.ConceptReadSizeGuard

// maxSectionNotFoundHeadings caps the heading list surfaced in a "section
// not found" error, so the agent sees the real outline instead of guessing.
const maxSectionNotFoundHeadings = 50

// headingsToOutline renders okf.Heading values into the JSON outline shape
// shared by the 'outline' param and the size-guard response.
func headingsToOutline(headings []okf.Heading) []map[string]interface{} {
	outline := make([]map[string]interface{}, 0, len(headings))
	for _, h := range headings {
		outline = append(outline, map[string]interface{}{
			"level": h.Level,
			"title": h.Title,
			"bytes": h.Bytes,
		})
	}
	return outline
}

// artifactReadHint answers a concept_read of a KB artifact, a file and not a
// concept, with the tool that reads it; a concept of that path wins. A skill
// named by its folder or without the extension is answered with its SKILL.md.
// Only a file that is there is named (#2936).
func artifactReadHint(k *kb.KB, id string) (string, bool) {
	file := id
	if skill, ok := skillFileNamedBy(id); ok {
		file = skill
	}
	if _, err := classifyArtifactPath(file); err != nil || rejectArtifactSymlinks(k.Root, file) != nil {
		return "", false
	}
	abs, err := k.ResolveRootPath(file)
	if err != nil {
		return "", false
	}
	if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	if _, err := k.ReadConcept(okf.ConceptID(strings.TrimSuffix(id, ".md"))); err == nil {
		return "", false
	}
	return fmt.Sprintf("concept_read %q: a KB artifact is not a concept: read it with artifact_read path %q", id, file), true
}

// skillFileNamedBy is the SKILL.md an id "skills/<name>" or
// "skills/<name>/SKILL" stands for.
func skillFileNamedBy(id string) (string, bool) {
	segs := strings.Split(id, "/")
	if len(segs) == 3 && segs[2] == "SKILL" {
		segs = segs[:2]
	}
	if len(segs) != 2 || segs[0] != "skills" || !artifactSlugPattern.MatchString(segs[1]) {
		return "", false
	}
	return "skills/" + segs[1] + "/SKILL.md", true
}

func toolConceptRead(k *kb.KB, reads *readAccessLog) Tool {
	return Tool{
		Name:        "concept_read",
		AlwaysLoad:  true,
		Description: "Reads a concept: content_hash, frontmatter (parsed; else frontmatter_raw), body. with_content: true returns content (exact bytes) instead of body. section: one section; outline: true: headings only; match greps lines.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string"
				},
				"section": {
					"type": "string",
					"description": "Heading, e.g. '# Schema'"
				},
				"outline": {
					"type": "boolean"
				},
				"full": {
					"type": "boolean",
					"description": "Force whole body over 60 KB"
				},
				"with_content": {
					"type": "boolean"
				},
				"match": {
					"type": "string",
					"description": "Grep lines, case-insensitive"
				},
				"context": {
					"type": "integer",
					"description": "Lines around a match (max 20)"
				},
				"rev": {
					"type": "string",
					"description": "Past version SHA"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID          string `json:"id"`
				Section     string `json:"section"`
				Outline     bool   `json:"outline"`
				Full        bool   `json:"full"`
				WithContent bool   `json:"with_content"`
				Rev         string `json:"rev"`
				Match       string `json:"match"`
				Context     int    `json:"context"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			var rawKeys map[string]json.RawMessage
			_ = json.Unmarshal(args, &rawKeys)
			_, hasMatch := rawKeys["match"]
			if hasMatch {
				if params.Match == "" {
					return errorResult("'match' must not be empty"), nil
				}
				// match now narrows a single section too (#835): only
				// outline and with_content stay exclusive, since both return a
				// different shape than a list of line matches.
				for _, pair := range []struct {
					name string
					set  bool
				}{{"outline", params.Outline}, {"with_content", params.WithContent}} {
					if pair.set {
						return errorResult(fmt.Sprintf("'match' is exclusive with '%s'", pair.name)), nil
					}
				}
			}

			if hint, ok := artifactReadHint(k, params.ID); ok {
				return errorResult(hint), nil
			}
			if strings.HasSuffix(params.ID, ".md") {
				return errorResult(fmt.Sprintf("concept_read %q: an id has no .md extension: use %q", params.ID, strings.TrimSuffix(params.ID, ".md"))), nil
			}
			var data *kb.ConceptData
			if params.Rev != "" {
				if !revPattern.MatchString(params.Rev) {
					return errorResult(fmt.Sprintf("concept_read %q: invalid rev %q: want a 7-40 hex commit SHA", params.ID, params.Rev)), nil
				}
				var msg string
				data, msg = readConceptAtRev(k, newHistoryGuard(ctx, k), params.ID, params.Rev)
				if data == nil {
					return errorResult(msg), nil
				}
			} else {
				var err error
				data, err = k.ReadConcept(okf.ConceptID(params.ID))
				if err != nil {
					if errors.Is(err, syscall.ENOTDIR) {
						return errorResult(fmt.Sprintf("concept_read %q: no such concept: an id is a path without .md (e.g. \"sensors/sens-01\"); a folder index is read with index_get", params.ID)), nil
					}
					return errorResult(fmt.Sprintf("concept_read %q: %v", params.ID, relPathErr(err, k.Root))), nil
				}
			}
			if isLogConcept(k, params.ID) {
				// The log carries the other KB of a cross-KB move: one the
				// caller cannot reach is cut to the tool name, as in the history.
				data = redactLogData(ctx, data)
			}
			reads.record(params.ID) // D322: the concept reached the agent
			withRev := func(m map[string]interface{}) map[string]interface{} {
				if params.Rev != "" {
					m["rev"] = params.Rev
				}
				return m
			}

			if hasMatch {
				// A section narrows match to that part of the page (#835): grep
				// one section of a large concept instead of the whole body.
				body := data.Body
				if params.Section != "" {
					section, found := okf.ExtractSection(data.Body, params.Section)
					if !found {
						return errorResult(sectionNotFoundMsg(data.Body, params.Section, params.ID)), nil
					}
					body = section
				}
				matches, omitted := matchBodyLines(body, params.Match, params.Context)
				result := withRev(map[string]interface{}{
					"id":           params.ID,
					"content_hash": data.ContentHash,
					"match":        params.Match,
					"matches":      matches,
				})
				if params.Section != "" {
					result["section"] = params.Section
				}
				if omitted > 0 {
					result["matches_omitted"] = omitted
				}
				addFrontmatter(result, data.FrontmatterRaw)
				return jsonResult(result), nil
			}

			if params.Outline {
				result := withRev(map[string]interface{}{
					"id":           params.ID,
					"content_hash": data.ContentHash,
					"outline":      headingsToOutline(okf.ListHeadings(data.Body)),
					"body_bytes":   len(data.Body),
				})
				addFrontmatter(result, data.FrontmatterRaw)
				return jsonResult(result), nil
			}

			if params.Section != "" {
				section, found := okf.ExtractSection(data.Body, params.Section)
				if !found {
					return errorResult(sectionNotFoundMsg(data.Body, params.Section, params.ID)), nil
				}
				result := withRev(map[string]interface{}{
					"id":           params.ID,
					"section":      params.Section,
					"content":      section,
					"content_hash": data.ContentHash,
				})
				addFrontmatter(result, data.FrontmatterRaw)
				return jsonResult(result), nil
			}

			if !params.Full && len(data.Body) > conceptReadSizeGuard {
				result := withRev(map[string]interface{}{
					"id":           params.ID,
					"content_hash": data.ContentHash,
					"outline":      headingsToOutline(okf.ListHeadings(data.Body)),
					"body_bytes":   len(data.Body),
					"note": fmt.Sprintf("body is %d bytes (over the %d byte guard) — use 'section' to read "+
						"a specific part, or 'full: true' to force the full content", len(data.Body), conceptReadSizeGuard),
				})
				addFrontmatter(result, data.FrontmatterRaw)
				return jsonResult(result), nil
			}

			// 'body' is what every caller consumes and what the size guard above
			// measures; 'content' is frontmatter+body, so returning both put the
			// concept in the response twice (measured 2.06x on a real read).
			// with_content (D342) therefore replaces 'body' with 'content', for a
			// caller that must re-write the exact bytes.
			result := withRev(map[string]interface{}{
				"id":           params.ID,
				"content_hash": data.ContentHash,
			})
			if params.WithContent {
				result["content"] = data.Content
			} else {
				result["body"] = data.Body
			}
			// The parsed form (D309) is the one frontmatter on the wire, so a
			// caller that rewrites it need not parse OKF YAML itself and the
			// text is not sent twice (D1185); the exact bytes are `content`
			// under with_content. When the raw text does not parse there is no
			// parsed form, and the raw text is the only way to see and repair
			// the page: it is sent then, as frontmatter_raw.
			if fm, err := okf.ParseFrontmatter(data.FrontmatterRaw); err == nil {
				result["frontmatter"] = frontmatterToMap(fm)
			} else {
				result["frontmatter_raw"] = data.FrontmatterRaw
			}
			return jsonResult(result), nil
		},
	}
}

// Caps of concept_read's match form (D342).
const (
	matchMaxContext = 20
	matchMaxEntries = 50
)

// sectionNotFoundMsg is the error a missing section yields: it lists the
// concept's available headings (capped) so a caller can correct the name. Used
// by both the section read and the match-within-section form (#835).
func sectionNotFoundMsg(body, section, id string) string {
	headings := okf.ListHeadings(body)
	if len(headings) > maxSectionNotFoundHeadings {
		headings = headings[:maxSectionNotFoundHeadings]
	}
	available := make([]string, 0, len(headings))
	for _, h := range headings {
		available = append(available, strings.Repeat("#", h.Level)+" "+h.Title)
	}
	msg := fmt.Sprintf("section %q not found in %q", section, id)
	if len(available) > 0 {
		msg += "; available headings: " + strings.Join(available, " | ")
	} else {
		msg += "; concept has no headings"
	}
	return msg
}

// addFrontmatter adds the parsed frontmatter to a partial-read response
// (outline, section, size-guard and match, #835), so reading a field of a
// large page no longer needs a second full read. Parsed (D309) like the full
// read's, omitted when the raw text does not parse. The raw form is not
// repeated here: these responses already omit the body to stay small.
func addFrontmatter(result map[string]interface{}, raw string) {
	if fm, err := okf.ParseFrontmatter(raw); err == nil {
		result["frontmatter"] = frontmatterToMap(fm)
	}
}

// matchEntry is one merged window of lines around a hit.
type matchEntry struct {
	Line  int    `json:"line"`
	Start int    `json:"start"`
	Text  string `json:"text"`
}

// matchBodyLines greps body for needle (case-insensitive substring) and
// returns the hit windows: context lines either side, windows that touch or
// overlap merged into one entry whose line is the first hit. At most
// matchMaxEntries entries; the rest is counted in omitted.
func matchBodyLines(body, needle string, context int) (entries []matchEntry, omitted int) {
	context = min(max(context, 0), matchMaxContext)
	lines := strings.Split(body, "\n")
	low := strings.ToLower(needle)
	type window struct{ hit, from, to int } // 0-based, inclusive
	var wins []window
	for i, l := range lines {
		if !strings.Contains(strings.ToLower(l), low) {
			continue
		}
		from, to := max(i-context, 0), min(i+context, len(lines)-1)
		if n := len(wins); n > 0 && from <= wins[n-1].to+1 {
			wins[n-1].to = to
			continue
		}
		wins = append(wins, window{i, from, to})
	}
	entries = []matchEntry{}
	for _, w := range wins {
		if len(entries) == matchMaxEntries {
			omitted++
			continue
		}
		entries = append(entries, matchEntry{Line: w.hit + 1, Start: w.from + 1, Text: strings.Join(lines[w.from:w.to+1], "\n")})
	}
	return entries, omitted
}

// frontmatterToMap converts parsed frontmatter to its JSON form: strings stay
// strings, []string becomes an array, nil null, and a nested Block its raw text.
func frontmatterToMap(fm *okf.Frontmatter) map[string]interface{} {
	out := map[string]interface{}{}
	for _, key := range fm.Keys() {
		v, _ := fm.Get(key)
		switch x := v.(type) {
		case okf.Block:
			out[key] = string(x)
		default:
			out[key] = x
		}
	}
	return out
}

// revPattern is the only shape of rev that reaches a git argument: a hex
// commit SHA. Branch names, HEAD~n and anything starting with '-' never match.
var revPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// conceptHistoryScan bounds how far readConceptAtRev walks a concept's history
// looking for the revision that was current at rev.
const conceptHistoryScan = 1000

// conceptGitPath is the concept's file relative to the repository root, as
// git wants it.
func conceptGitPath(k *kb.KB, id string) (string, error) {
	loc, err := k.LocateConcept(okf.ConceptID(id))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(k.Root, loc.File)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

// readConceptAtRev returns the concept as of commit rev, which must be in
// HEAD's history or a side of an open conflict. A caller of the whole KB gets
// what the commit holds under id; when it holds nothing there, and for a
// partial caller, the history names the page: the newest entry that is rev or
// one of its ancestors, unless that entry is a deletion. On failure it returns
// nil and the error message.
func readConceptAtRev(k *kb.KB, guard *historyGuard, id, rev string) (*kb.ConceptData, string) {
	notFound := fmt.Sprintf("concept_read %q: not found at rev %s", id, rev)
	// A partial reader learns nothing of a commit outside its view: the
	// same answer as for a sha that does not exist (#2591).
	if !guard.commitReadable(rev) {
		return nil, notFound
	}
	// The sides of a conflict are for the whole KB only, as conflicts_list is.
	side := ""
	if guard == nil {
		var err error
		if side, err = conflictSideSHA(k, rev); err != nil {
			return nil, fmt.Sprintf("concept_read %q: %v", id, relPathErr(err, k.Root))
		}
	}
	// The walk below would answer a rev that HEAD does not contain (the remote
	// side of a conflict) with the common base (#2909).
	// The whole-KB caller is told that such a rev is no page's absence: a side
	// moves when a sync records the conflict again (#2916). A partial one keeps
	// the one answer.
	if side == "" {
		onHead, err := gitx.IsAncestor(k.Root, rev, "HEAD")
		switch {
		case err == nil && onHead:
		case guard != nil:
			return nil, notFound
		default:
			// git fails on a sha it does not have: only that is absence.
			if err != nil {
				if has, herr := gitx.HasCommit(k.Root, rev); herr != nil || has {
					return nil, fmt.Sprintf("concept_read %q: cannot read rev %s: %v", id, rev, relPathErr(cmp.Or(herr, err), k.Root))
				}
			}
			return nil, fmt.Sprintf("concept_read %q: %s is not in this KB's history nor a side of an open conflict; "+
				"if it was, the remote has moved: call conflicts_list again", id, rev)
		}
	}
	// The commit's own tree first: the history of a path drops the side a
	// merge discarded, so after a resolution it too would answer with the base.
	if guard == nil {
		data, err := readConceptInCommit(k, id, cmp.Or(side, rev))
		if err != nil {
			return nil, fmt.Sprintf("concept_read %q: cannot read rev %s: %v", id, rev, relPathErr(err, k.Root))
		}
		if data != nil {
			return data, ""
		}
		if side != "" {
			return nil, notFound
		}
	}
	path, err := conceptGitPath(k, id)
	if err != nil {
		return nil, fmt.Sprintf("concept_read %q: %v", id, err)
	}
	revs, err := gitx.FileHistory(k.Root, path, conceptHistoryScan)
	if err != nil {
		return nil, fmt.Sprintf("concept_read %q: %v", id, err)
	}
	// One rev-list answers the ancestry of every revision (a process per
	// revision, up to conceptHistoryScan, before). An unknown rev is reported
	// by git as an error; to the caller it is the same as a revision without
	// the file.
	var paths []string
	seenPath := map[string]bool{}
	for _, r := range revs {
		if !seenPath[r.Path] {
			seenPath[r.Path] = true
			paths = append(paths, r.Path)
		}
	}
	ancestors, err := gitx.Ancestors(k.Root, rev, paths)
	if err != nil {
		return nil, notFound
	}
	// A caller limited to a perimeter reads only the revisions that lay
	// inside it: a page moved in from outside has no past behind the move.
	for _, r := range guard.revisions(revs) {
		if !ancestors[r.SHA] {
			continue
		}
		if r.Status == "D" {
			return nil, notFound
		}
		// The walk gives the page's name then, and the log may pick an entry
		// that is not what rev holds. The whole-KB caller takes the content
		// from rev itself; a partial one, whose guard judged the entry and
		// not rev, gets the entry only when rev holds the same file.
		at := r.SHA
		if guard == nil {
			at = rev
		} else if !sameFile(k.Root, rev, r.SHA, r.Path) {
			return nil, notFound
		}
		content, err := gitx.ShowFile(k.Root, at, r.Path)
		if err != nil {
			return nil, notFound
		}
		return conceptDataOf(content), ""
	}
	return nil, notFound
}

// sameFile reports whether commits a and b both hold path, with one blob. An
// error reads as false.
func sameFile(root, a, b, path string) bool {
	inA, errA := gitx.TreeBlobsUnder(root, a, []string{path})
	inB, errB := gitx.TreeBlobsUnder(root, b, []string{path})
	return errA == nil && errB == nil && len(inA) == 1 && len(inB) == 1 && inA[0].ID == inB[0].ID
}

func conceptDataOf(content string) *kb.ConceptData {
	fm, body, _ := okf.SplitFrontmatter(content)
	return &kb.ConceptData{Content: content, FrontmatterRaw: fm, Body: body, ContentHash: okf.ContentHash(content)}
}

// conflictSideSHA is the full sha of the local or remote side of an open
// conflict that rev names, "" when it names none.
func conflictSideSHA(k *kb.KB, rev string) (string, error) {
	conflicts, err := k.ListConflicts()
	if err != nil {
		return "", err
	}
	rev = strings.ToLower(rev)
	for _, c := range conflicts {
		for _, sha := range []string{c.LocalSHA, c.RemoteSHA} {
			if strings.HasPrefix(sha, rev) {
				return sha, nil
			}
		}
	}
	return "", nil
}

// readConceptInCommit reads the page in the tree of commit sha, in either of
// its two forms: the commit may hold the one the working tree does not. nil
// and no error when the commit has neither.
func readConceptInCommit(k *kb.KB, id, sha string) (*kb.ConceptData, error) {
	loc, err := k.LocateConcept(okf.ConceptID(id))
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Rel(k.Root, loc.Dir)
	if err != nil {
		return nil, err
	}
	dir = filepath.ToSlash(dir)
	for _, path := range []string{dir + ".md", dir + "/index.md"} {
		content, ok, err := gitx.ShowFileIfExists(k.Root, sha, path)
		if err != nil {
			return nil, err
		}
		if ok {
			return conceptDataOf(content), nil
		}
	}
	return nil, nil
}

// --- concept_history ---

const (
	conceptHistoryDefaultLimit = 20
	conceptHistoryMaxLimit     = 100
)

func toolConceptHistory(k *kb.KB) Tool {
	return Tool{
		Name:        "concept_history",
		Description: "Commits that changed a concept, newest first, following renames: {sha, at, author, subject, reason?, path}; truncated if more exist. A sha passed as rev to concept_read shows the concept then. No git history: no revisions.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string"
				},
				"limit": {
					"type": "integer"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID    string `json:"id"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}
			limit := params.Limit
			if limit <= 0 {
				limit = conceptHistoryDefaultLimit
			}
			if limit > conceptHistoryMaxLimit {
				limit = conceptHistoryMaxLimit
			}

			path, err := conceptGitPath(k, params.ID)
			if err != nil {
				return errorResult(fmt.Sprintf("concept_history %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			revisions := []map[string]interface{}{}
			result := map[string]interface{}{"id": params.ID, "revisions": revisions, "truncated": false}
			if !gitx.IsRepo(k.Root) {
				result["note"] = "no git history"
				return jsonResult(result), nil
			}
			revs, err := gitx.FileHistory(k.Root, path, limit+1) // one more than shown: tells a full page from a truncated one
			if err != nil {
				return errorResult(fmt.Sprintf("concept_history %q: %v", params.ID, relPathErr(err, k.Root))), nil
			}
			if len(revs) == 0 {
				if _, statErr := k.ReadConcept(okf.ConceptID(params.ID)); statErr != nil {
					if errors.Is(statErr, okf.ErrNotFound) {
						return errorResult(fmt.Sprintf("concept_history %q: not found", params.ID)), nil
					}
					return errorResult(fmt.Sprintf("concept_history %q: %v", params.ID, relPathErr(statErr, k.Root))), nil
				}
			}
			truncated := len(revs) > limit
			if truncated {
				revs = revs[:limit]
			}
			// A caller limited to a perimeter sees only the revisions inside
			// it, and the text of a commit that also touched outside it is
			// cut down to the tool name.
			guard := newHistoryGuard(ctx, k)
			if kept := guard.revisions(revs); len(kept) < len(revs) {
				revs, truncated = kept, false
			}
			for _, r := range revs {
				subject, reason, redacted := guard.redact(r.SHA, r.Subject, r.Reason)
				if !redacted {
					subject, reason, redacted = redactForeign(ctx, subject, reason, r.MovedTo, r.MovedFrom)
				}
				e := map[string]interface{}{
					"sha":     r.SHA,
					"at":      r.At.UTC().Format(time.RFC3339),
					"author":  r.Author,
					"subject": subject,
					"path":    r.Path,
				}
				if r.Agent != "" {
					e["agent"] = r.Agent
				}
				if r.MovedTo != "" && reachesKB(ctx, r.MovedTo) {
					e["moved_to"] = r.MovedTo
				}
				if r.MovedFrom != "" && reachesKB(ctx, r.MovedFrom) {
					e["moved_from"] = r.MovedFrom
				}
				if r.Token != "" {
					e["token"] = r.Token
				}
				if reason != "" {
					e["reason"] = reason
				}
				if len(r.AcceptedFindings) > 0 && !redacted {
					e["accepted_findings"] = r.AcceptedFindings
				}
				revisions = append(revisions, e)
			}
			result["revisions"] = revisions
			result["truncated"] = truncated
			return jsonResult(result), nil
		},
	}
}

// --- log_tail ---

func toolLogTail(k *kb.KB) Tool {
	return Tool{
		Name:        "log_tail",
		Description: "Last n entries (default 20) for path; empty = root log. A path filters root-log entries prefixed '[<path>] ' (plus any pre-existing <path>/log.md).",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"path": {
					"type": "string"
				},
				"n": {
					"type": "integer"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path string `json:"path"`
				N    int    `json:"n"`
			}
			if len(args) > 0 {
				if err := json.Unmarshal(args, &params); err != nil {
					return errorResult("invalid params: " + err.Error()), nil
				}
			}

			content, err := k.LogTail(params.Path, params.N)
			if err != nil {
				return errorResult(fmt.Sprintf("log_tail: %v", relPathErr(err, k.Root))), nil
			}
			if content == "" {
				note := map[string]interface{}{
					"entries": 0,
					"note":    fmt.Sprintf("no entries for path %q", params.Path),
				}
				return jsonResult(note), nil
			}
			return textResult(redactLogText(ctx, content)), nil
		},
	}
}

// --- changes_since ---

const (
	defaultChangesSinceWindow = 7 * 24 * time.Hour
	defaultChangesSinceLimit  = 100
	maxChangesSinceLimit      = 500
	// maxSurveyorRuns caps changesSinceConcept.SurveyorRuns.
	maxSurveyorRuns = 8
	// maxChangeTokens caps changesSinceConcept.Tokens.
	maxChangeTokens = 8
)

type changesSinceConcept struct {
	ID     string `json:"id"`
	Change string `json:"change"`
	LastAt string `json:"last_at"`
	// LastEditAt is the newest commit in the window that was not the
	// server's own upkeep (auto-repair): when the concept's content last
	// changed. Absent when only upkeep touched it.
	LastEditAt string `json:"last_edit_at,omitempty"`
	// LastAuthor is the author of the commit the row's time belongs to: the
	// one that set LastEditAt, or, when only upkeep touched the concept, the
	// newest commit's. Authors is the aggregate of the whole window.
	LastAuthor string `json:"last_author,omitempty"`
	// LastToken is the Cartographer-Token: trailer of the commit LastAuthor
	// belongs to. Attribution, never authorization.
	LastToken string `json:"last_token,omitempty"`
	// Added says the concept was created inside the window, whatever its
	// newest change was: over a long window most new concepts have been
	// edited since, and Change only reports that newest one.
	Added   bool     `json:"added,omitempty"`
	Authors []string `json:"authors"`
	// Tokens are the distinct Cartographer-Token: trailers of the commits that
	// touched the concept, newest first, at most 8. A caller of a partial view
	// gets none from behind the point where concept_history stops.
	Tokens []string `json:"tokens,omitempty"`
	// Agents are the distinct Agent: trailers (D718) of the commits that
	// touched the concept, newest first: which agent clients wrote here.
	Agents []string `json:"agents,omitempty"`
	// SurveyorRuns are the distinct Surveyor-Run: trailers of the commits of the
	// window that touched the concept, newest first, at most 8: the run ids a
	// Surveyor declared for those writes. A self-declared label, never
	// authorization; the Atlas also checks the commit's author.
	SurveyorRuns []string `json:"surveyor_runs,omitempty"`
	// Transfers are the Moved-To:/Moved-From: trailers (D760) of those commits
	// as "to <kb>" / "from <kb>": the concept left or arrived by concept_transfer.
	Transfers []string `json:"transfers,omitempty"`
	Ops       []string `json:"ops"`
	// Reasons are the distinct Reason: trailers of the commits that touched the
	// concept, newest first, at most 5 (D272).
	Reasons []string `json:"reasons,omitempty"`
	// AcceptedFindings are the distinct Accepted-Finding: trailers (D350) of
	// those commits, newest first, at most 5.
	AcceptedFindings []string `json:"accepted_findings,omitempty"`
}

// changesDay is one day of changes_since's ChangesByDay.
type changesDay struct {
	Work   int `json:"work"`
	Upkeep int `json:"upkeep,omitempty"`
}

type changesSinceResult struct {
	Since       string `json:"since"`
	Head        string `json:"head"`
	CommitCount int    `json:"commit_count"`
	// CommitsByAgent counts the window's commits per Agent: trailer (D718);
	// commits without one are not counted. Whole-KB figure, so filled under the
	// same WholeVisible rule as CommitCount.
	CommitsByAgent map[string]int `json:"commits_by_agent,omitempty"`
	// ChangesByDay counts, per UTC day ("2006-01-02"), the concept changes of
	// the window the caller can see: one per concept a commit touched, the
	// server's upkeep apart (D1057). Unlike Concepts, which keeps each concept
	// once at its newest change, it is the history of the whole window and is
	// never truncated.
	ChangesByDay map[string]changesDay `json:"changes_by_day,omitempty"`
	Concepts     []changesSinceConcept `json:"concepts"`
	OtherChanges int                   `json:"other_changes"`
	Truncated    bool                  `json:"truncated"`
	Note         string                `json:"note,omitempty"`
	// Links and LinksNote are set only by changes_since(links: true), D250.
	Links     *changesLinks `json:"links,omitempty"`
	LinksNote string        `json:"links_note,omitempty"`
}

func parseChangesSince(value string, now time.Time) (time.Time, error) {
	if value == "" {
		return now.UTC().Add(-defaultChangesSinceWindow), nil
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed, nil
	}
	if len(value) >= 2 {
		unit := value[len(value)-1]
		n, err := strconv.ParseInt(value[:len(value)-1], 10, 64)
		if err == nil && n >= 0 && (unit == 'd' || unit == 'h') {
			unitDuration := time.Hour
			if unit == 'd' {
				unitDuration *= 24
			}
			if n <= int64((time.Duration(1<<63-1))/unitDuration) {
				return now.UTC().Add(-time.Duration(n) * unitDuration), nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("invalid since %q; use an RFC3339 timestamp or duration shorthand <N>d/<N>h (for example 2d or 48h)", value)
}

func changeSinceStatus(status string) string {
	switch status {
	case "A":
		return "added"
	case "D":
		return "deleted"
	case "R":
		return "moved"
	default:
		return "modified"
	}
}

// isUpkeepCommit reports whether a commit is the server's own maintenance
// (the background auto-repair, autorepair.go), not a change anyone made to
// what the KB says (D368).
func isUpkeepCommit(subject string) bool {
	return strings.HasPrefix(subject, "auto-repair")
}

func isCartographerPath(path string) bool {
	return path == ".cartographer" || strings.HasPrefix(path, ".cartographer/")
}

// buildChangesSince aggregates commits (newest first) into the changes_since
// answer for the caller: every visibility, redaction and perimeter rule lives
// here, so a second reader of the same commits (the event stream) cannot
// bypass them. since is echoed in the result, except to a caller of a partial
// scope asking from a revision (see below); head is the commit the window ends
// at; limit is already clamped; from is the revision the window starts after ("" for a window by time), and words the empty-window note; links adds the link changes (D250).
func buildChangesSince(ctx requestContext, k *kb.KB, commits []gitx.CommitChanges, since time.Time, head string, limit int, links bool, from string) (changesSinceResult, error) {
	fromRev := from != ""
	conceptByID := map[string]*changesSinceConcept{}
	byDay := map[string]changesDay{}
	authorSeen := map[string]map[string]bool{}
	agentSeen := map[string]map[string]bool{}
	opSeen := map[string]map[string]bool{}
	reasonSeen := map[string]map[string]bool{}
	// tokenStopped marks the pages whose older commits give no token.
	tokenStopped := map[string]bool{}
	// movedTo maps an old concept ID to its final one. Commits come
	// newest first, so a rename's target is resolved before it is
	// stored, and a rename back to where the page started (A→B, then
	// B→A) is not stored at all: every value is a final ID, never a key,
	// so the chain cannot loop (#695: it did, and spun forever).
	movedTo := map[string]string{}
	resolveMovedID := func(id string) string {
		if to := movedTo[id]; to != "" {
			return to
		}
		return id
	}
	visibleConcept := visiblePredicate(ctx, k)
	guard := newHistoryGuard(ctx, k)
	otherChanges := 0
	// The commits the caller can observe: those that changed a page it may read.
	// For a caller of a partial scope they alone decide the head and the empty
	// note, so a commit that touched only what it cannot read leaves no trace.
	observable, observableHead, lastObservable := 0, "", ""
	var oldestObservable time.Time
	for _, commit := range commits {
		for _, file := range commit.Files {
			if isCartographerPath(file.Path) {
				continue
			}
			id, ok := conceptIDFromGitPath(file.Path)
			if !ok {
				otherChanges++
				continue
			}
			if file.Status == "R" {
				if oldID, oldOK := conceptIDFromGitPath(file.OldPath); oldOK {
					if final := resolveMovedID(id); final != oldID {
						movedTo[oldID] = final
						for k, v := range movedTo {
							if v == oldID {
								movedTo[k] = final
							}
						}
					} else {
						delete(movedTo, oldID)
					}
				}
			}
			id = resolveMovedID(id)
			if !visibleConcept(id) {
				continue
			}
			// The id above is the page's final one; the file as this
			// commit wrote it may have lain outside the perimeter.
			if !guard.pathVisible(commit.SHA, file.Path, file.Status) {
				tokenStopped[id] = true
				continue
			}
			// The other fields go on past a commit made outside the
			// perimeter; the token stops there, as historyGuard.revisions
			// does, or it would name a writer concept_history hides.
			token := commit.Token
			if tokenStopped[id] {
				token = ""
			}
			// The commit that moved the page in still gives its token.
			if guard != nil && guard.renamedFromHidden(commit.SHA, file.Path) {
				tokenStopped[id] = true
			}
			if lastObservable != commit.SHA {
				lastObservable = commit.SHA
				observable++
				if observableHead == "" {
					observableHead = commit.SHA
				}
				if oldestObservable.IsZero() || commit.At.Before(oldestObservable) {
					oldestObservable = commit.At
				}
			}
			opText, reasonText, redacted := guard.redact(commit.SHA, commit.Subject, commit.Reason)
			if !redacted {
				opText, reasonText, redacted = redactForeign(ctx, opText, reasonText, commit.MovedTo, commit.MovedFrom)
			}
			info, exists := conceptByID[id]
			if !exists {
				info = &changesSinceConcept{
					ID:         id,
					Change:     changeSinceStatus(file.Status),
					LastAt:     commit.At.UTC().Format(time.RFC3339),
					LastAuthor: commit.Author,
					LastToken:  token,
					Authors:    []string{},
					Ops:        []string{},
				}
				conceptByID[id] = info
				authorSeen[id] = map[string]bool{}
				agentSeen[id] = map[string]bool{}
				opSeen[id] = map[string]bool{}
				reasonSeen[id] = map[string]bool{}
			}
			if file.Status == "A" {
				info.Added = true
			}
			day := byDay[commit.At.UTC().Format("2006-01-02")]
			if isUpkeepCommit(commit.Subject) {
				day.Upkeep++
			} else {
				day.Work++
			}
			byDay[commit.At.UTC().Format("2006-01-02")] = day
			if info.LastEditAt == "" && !isUpkeepCommit(commit.Subject) {
				info.LastEditAt = commit.At.UTC().Format(time.RFC3339)
				info.LastAuthor = commit.Author
				// Assigned even when empty: the token of a later upkeep
				// commit must not stay beside this author.
				info.LastToken = token
			}
			if !authorSeen[id][commit.Author] {
				authorSeen[id][commit.Author] = true
				info.Authors = append(info.Authors, commit.Author)
			}
			if token != "" && len(info.Tokens) < maxChangeTokens && !slices.Contains(info.Tokens, token) {
				info.Tokens = append(info.Tokens, token)
			}
			if commit.Agent != "" && !agentSeen[id][commit.Agent] {
				agentSeen[id][commit.Agent] = true
				info.Agents = append(info.Agents, commit.Agent)
			}
			if run := commit.SurveyorRun; run != "" && len(info.SurveyorRuns) < maxSurveyorRuns && componentproto.ValidRunID(run) && !slices.Contains(info.SurveyorRuns, run) {
				info.SurveyorRuns = append(info.SurveyorRuns, run)
			}
			for _, tr := range []string{movedLabel("to", visibleKBName(ctx, commit.MovedTo)), movedLabel("from", visibleKBName(ctx, commit.MovedFrom))} {
				if tr != "" && !slices.Contains(info.Transfers, tr) {
					info.Transfers = append(info.Transfers, tr)
				}
			}
			if !opSeen[id][opText] && len(info.Ops) < 5 {
				opSeen[id][opText] = true
				info.Ops = append(info.Ops, opText)
			}
			if reasonText != "" && !reasonSeen[id][reasonText] && len(info.Reasons) < 5 {
				reasonSeen[id][reasonText] = true
				info.Reasons = append(info.Reasons, reasonText)
			}
			for _, af := range commit.AcceptedFindings {
				if redacted {
					break
				}
				if len(info.AcceptedFindings) < 5 && !slices.Contains(info.AcceptedFindings, af) {
					info.AcceptedFindings = append(info.AcceptedFindings, af)
				}
			}
		}
	}

	concepts := make([]changesSinceConcept, 0, len(conceptByID))
	for _, info := range conceptByID {
		concepts = append(concepts, *info)
	}
	sort.Slice(concepts, func(i, j int) bool {
		if concepts[i].LastAt == concepts[j].LastAt {
			return concepts[i].ID < concepts[j].ID
		}
		return concepts[i].LastAt > concepts[j].LastAt
	})
	truncated := len(concepts) > limit
	if truncated {
		concepts = concepts[:limit]
	}

	result := changesSinceResult{
		Head:         head,
		CommitCount:  0,
		Concepts:     concepts,
		OtherChanges: 0,
		Truncated:    truncated,
	}
	result.Since = since.UTC().Format(time.RFC3339)
	if len(byDay) > 0 {
		result.ChangesByDay = byDay
	}
	if WholeVisible(ctx, k, false) {
		result.CommitCount, result.OtherChanges = len(commits), otherChanges
		for _, c := range commits {
			if c.Agent != "" {
				if result.CommitsByAgent == nil {
					result.CommitsByAgent = map[string]int{}
				}
				result.CommitsByAgent[c.Agent]++
			}
		}
	}
	// A caller that reads the whole KB observes every commit. One that reads
	// part of it observes those that changed a page it reads, and its head is
	// the newest of them (the caller's own from when the window holds none), so the answer is the one the same history gives without the rest.
	seenCommits := len(commits)
	if !WholeVisible(ctx, k, false) {
		seenCommits, result.Head = observable, observableHead
		// A window after a revision: its range starts at the first listed
		// commit, or at the time of the answer when none is listed.
		if fromRev {
			start := oldestObservable
			if start.IsZero() {
				start = time.Now()
			}
			result.Since = start.UTC().Format(time.RFC3339)
		}
		if result.Head == "" {
			// Nothing the caller reads changed: the head it continues from is
			// its own cursor, never empty (an empty one fed back as from is a
			// window by time).
			result.Head = from
			if result.Head == "" {
				result.Head = newestObservableHead(ctx, k)
			}
		}
	}
	if seenCommits == 0 && fromRev {
		result.Note = "no commits after the given revision"
	} else if seenCommits == 0 {
		result.Note = fmt.Sprintf("no commits since %s", result.Since)
	}
	if links {
		lk, note, err := changesSinceLinks(ctx, k, commits)
		if err != nil {
			return changesSinceResult{}, fmt.Errorf("changes_since links: %w", err)
		}
		result.Links, result.LinksNote = lk, note
	}
	return result, nil
}

func toolChangesSince(k *kb.KB) Tool {
	return Tool{
		Name:        "changes_since",
		Description: "Concept changes from git history since a timestamp or duration, or after a commit (from, the head an earlier answer returned): each concept's newest change, authors, tokens, agent clients, operations and reasons. links: true also reports links added/removed and pages that became or stopped being orphans.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"since": {
					"type": "string",
					"description": "RFC3339 or <N>d/<N>h; default 7d; not with from"
				},
				"from": {
					"type": "string",
					"description": "full commit sha (a previous answer's head): the changes after it; not with since"
				},
				"limit": {
					"type": "integer"
				},
				"links": {
					"type": "boolean"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Since string `json:"since"`
				From  string `json:"from"`
				Limit int    `json:"limit"`
				Links bool   `json:"links"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}

			var (
				since   time.Time
				commits []gitx.CommitChanges
				head    string
			)
			if params.From != "" {
				if params.Since != "" {
					return errorResult("since and from are mutually exclusive"), nil
				}
				var err error
				commits, head, err = gitx.LogNameStatusRange(k.Root, params.From)
				switch {
				case errors.Is(err, gitx.ErrUnknownRev):
					return errorResult("unknown revision; use since (from needs the full 40-character commit sha, never a short one)"), nil
				case errors.Is(err, gitx.ErrRangeTooLarge):
					return errorResult("too many commits after that revision; use since"), nil
				case err != nil:
					return errorResult("changes_since: cannot read the history after that revision"), nil
				}
				// since stays in the answer (a stable API field): the instant of
				// the commit the window starts after, for a caller that reads the
				// whole KB; otherwise the first listed commit (buildChangesSince).
				if since, err = gitx.CommitTime(k.Root, params.From); err != nil {
					return errorResult("changes_since: cannot read the history after that revision"), nil
				}
			} else {
				var err error
				since, err = parseChangesSince(params.Since, time.Now())
				if err != nil {
					return errorResult(err.Error()), nil
				}
				// The head comes with the commits (one snapshot): a commit landing
				// meanwhile is after both, so a client continuing from head sees it.
				commits, head, err = gitx.LogNameStatusAt(k.Root, since)
				if err != nil {
					return errorResult("changes_since git log: " + err.Error()), nil
				}
			}

			limit := params.Limit
			if limit <= 0 {
				limit = defaultChangesSinceLimit
			}
			if limit > maxChangesSinceLimit {
				limit = maxChangesSinceLimit
			}

			result, err := buildChangesSince(ctx, k, commits, since, head, limit, params.Links, params.From)
			if err != nil {
				return errorResult(err.Error()), nil
			}
			return jsonResult(result), nil
		},
	}
}

// visibleMapCounts counts, per top-level map, the concepts the caller can
// see, in one pass over the ids of the cached graph (D241): no file is read
// once the graph is warm, whatever the number of maps. The count of expanded
// concepts is not here: it is the whole KB's (k.ExpandedCount) and only a
// whole-KB principal is shown it, so a type-restricted principal cannot infer
// hidden satellites.
func visibleMapCounts(ctx requestContext, k *kb.KB) map[string]int {
	counts := map[string]int{}
	ids, err := k.ConceptIDs()
	if err != nil {
		return counts
	}
	visible := visiblePredicate(ctx, k)
	for _, id := range ids {
		idString := string(id)
		top, _, nested := strings.Cut(idString, "/")
		if nested && visible(idString) {
			counts[top]++
		}
	}
	return counts
}

// --- map_list ---

// isReservedFolder reports a data/ folder named like a reserved Map: never a
// Map, so neither map_list nor the Atlas lists it; lint reports it (#2710).
func isReservedFolder(name string) bool {
	return slices.Contains(okf.ReservedMapNames, name)
}

func toolMapList(k *kb.KB) Tool {
	return Tool{
		Name:        "map_list",
		Description: "Lists Maps and Journals with each one's full _map.md contract and expanded-concept count.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			archives, err := k.ListArchives()
			if err != nil {
				return errorResult(fmt.Sprintf("map_list: %v", err)), nil
			}
			type mapInfo struct {
				Name string `json:"name"`
				// Map repeats Name under the key the other map tools use (#836).
				Map   string `json:"map"`
				Title string `json:"title,omitempty"`
				Kind  string `json:"kind,omitempty"`
				// OntologyMode is derived from ConceptTypes (D907): strict when
				// the list is non-empty.
				OntologyMode string   `json:"ontology_mode,omitempty"`
				ConceptTypes []string `json:"concept_types,omitempty"`
				Expanded     int      `json:"expanded_concepts"`
				// StaleAfter is the effective stale_open threshold in days
				// (D346); StaleAfterDefaulted says it is the default for the
				// map's kind, not a stale_after in _map.md.
				StaleAfter          int  `json:"stale_after,omitempty"`
				StaleAfterDefaulted bool `json:"stale_after_defaulted,omitempty"`
				// RequiredFields and FieldValues are the contract's one shape
				// keyed by concept type, "*" for every type (D907), readable
				// before a write (D343). A per-type list of allowed values
				// replaces the "*" one for that type; the server does not
				// merge them.
				RequiredFields map[string][]string            `json:"required_fields,omitempty"`
				FieldValues    map[string]map[string][]string `json:"field_values,omitempty"`
				// The rest of the _map.md contract, so a reader sees all of it
				// and not just the vocabularies. Every key is omitted when
				// unset. Templates declared means every page binds to one
				// (D371, D907).
				Description     string   `json:"description,omitempty"`
				ForbiddenFields []string `json:"forbidden_fields,omitempty"`
				Templates       []string `json:"templates,omitempty"`
				DefaultTemplate string   `json:"default_template,omitempty"`
				OpenField       string   `json:"open_field,omitempty"`
				OpenStatuses    []string `json:"open_statuses,omitempty"`
				OpenMarkers     []string `json:"open_markers,omitempty"`
				// HarvestAfter is a journal's effective harvest_after in days
				// (D322); HarvestAfterDefaulted says it is the default.
				HarvestAfter          int                 `json:"harvest_after,omitempty"`
				HarvestAfterDefaulted bool                `json:"harvest_after_defaulted,omitempty"`
				PromoteTo             string              `json:"promote_to,omitempty"`
				ProcedureHeadings     []string            `json:"procedure_headings,omitempty"`
				Glossary              bool                `json:"glossary,omitempty"`
				WorkMap               string              `json:"work_map,omitempty"`
				Index                 string              `json:"index,omitempty"`
				ValueSynonyms         map[string][]string `json:"value_synonyms,omitempty"`
				ForbiddenTitleTerms   []string            `json:"forbidden_title_terms,omitempty"`
				ReadWhole             []string            `json:"read_whole,omitempty"`
				// LegacyKeys are the removed keys the descriptor still carries
				// (D907); the repair drops them.
				LegacyKeys []string       `json:"legacy_keys,omitempty"`
				Malformed  []mapMalformed `json:"malformed,omitempty"`
			}

			// Empty is `[]`, never null or prose (D1327).
			infos := []mapInfo{}
			for _, name := range archives {
				if isReservedFolder(name) {
					continue
				}
				kind := "map"
				if meta, err := k.ReadArchiveMeta(name); err == nil {
					if v, ok := meta.Get("kind"); ok {
						kind, _ = v.(string)
					}
				}
				if !VisibleCollection(ctx, k, name, kind) {
					continue
				}
				info := mapInfo{Name: name, Map: name}
				if WholeVisible(ctx, k, false) {
					info.Expanded, _ = k.ExpandedCount(name)
				}
				if meta, err := k.ReadArchiveMeta(name); err == nil {
					if v, ok := meta.Get("title"); ok {
						info.Title, _ = v.(string)
					}
					if v, ok := meta.Get("kind"); ok {
						info.Kind, _ = v.(string)
					}
					if v, ok := meta.Get("concept_types"); ok {
						info.ConceptTypes, _ = v.([]string)
					}
					if v, ok := meta.Get("description"); ok {
						info.Description, _ = v.(string)
					}
				}
				if c, cerr := k.ReadMapContract(name); cerr == nil {
					info.StaleAfter, info.StaleAfterDefaulted = lint.EffectiveStaleAfter(&c)
					info.OntologyMode = c.OntologyMode
					info.FieldValues, info.RequiredFields = contractFieldValuesOut(c), contractRequiredFieldsOut(c)
					info.ForbiddenFields = c.ForbiddenFields
					info.Templates, info.DefaultTemplate = c.Templates, c.DefaultTemplate
					info.OpenField, info.OpenStatuses, info.OpenMarkers = c.OpenField, c.OpenStatuses, c.OpenMarkers
					if c.Kind == "journal" {
						info.HarvestAfter, info.HarvestAfterDefaulted = effectiveHarvestAfter(&c)
					}
					info.PromoteTo, info.ProcedureHeadings, info.Glossary, info.WorkMap = c.PromoteTo, c.ProcedureHeadings, c.Glossary, c.WorkMap
					// promote_to and work_map name another Map (both are maps, never a
					// journal): a caller that may
					// not see it does not learn its name from this one (D818).
					if info.PromoteTo != "" && !VisibleCollection(ctx, k, info.PromoteTo, "map") {
						info.PromoteTo = ""
					}
					if info.WorkMap != "" && !VisibleCollection(ctx, k, info.WorkMap, "map") {
						info.WorkMap = ""
					}
					info.Index = c.Index
					info.ValueSynonyms, info.ForbiddenTitleTerms, info.LegacyKeys = c.ValueSynonyms, c.ForbiddenTitleTerms, c.LegacyKeys
					info.ReadWhole = c.ReadWhole
					for _, m := range c.Malformed {
						info.Malformed = append(info.Malformed, mapMalformed{Key: m.Key, Reason: "malformed value in " + m.Descriptor})
					}
				}
				infos = append(infos, info)
			}
			return jsonResult(infos), nil
		},
	}
}

// mapMalformed is one contract entry the server tolerated but could not read.
type mapMalformed struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// contractRequiredFieldsOut is the contract's required fields in the one shape
// keyed by concept type, "*" for every type (D907); nil when none.
func contractRequiredFieldsOut(c kb.MapContract) map[string][]string {
	out := map[string][]string{}
	if len(c.RequiredFields) > 0 {
		out[kb.AllTypes] = c.RequiredFields
	}
	for t, fields := range c.RequiredFieldsByType {
		if len(fields) > 0 {
			out[t] = fields
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// contractFieldValuesOut is the contract's allowed values in the one shape
// keyed by concept type, "*" for every type (D907); nil when none.
func contractFieldValuesOut(c kb.MapContract) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	if len(c.FieldValues) > 0 {
		out[kb.AllTypes] = c.FieldValues
	}
	for t, fields := range c.FieldValuesByType {
		if len(fields) > 0 {
			out[t] = fields
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// effectiveHarvestAfter is the harvest_after a journal runs with (D322): zero
// is the default, kb.DefaultHarvestAfterDays; anything else is what _map.md
// says. There is no off (D907).
func effectiveHarvestAfter(c *kb.MapContract) (days int, defaulted bool) {
	if c.HarvestAfterDays <= 0 {
		return kb.DefaultHarvestAfterDays, true
	}
	return c.HarvestAfterDays, false
}

// --- concept_list ---

// defaultConceptListLimit caps the number of results returned by
// concept_list when the caller does not pass an explicit limit (D72 WP3).
const defaultConceptListLimit = 500

// maxConceptListLimit caps an explicit limit: a larger one is clamped, not
// refused, so a caller asking for "everything" gets a page and `truncated`.
const maxConceptListLimit = 1000

// maxConceptListFields bounds the frontmatter keys one concept_list call may
// return per entry (D343).
const maxConceptListFields = 8

type conceptListFilter struct {
	key   string
	value string
	not   bool
}

func parseConceptListFilter(entry string) (conceptListFilter, error) {
	// Check != first: in "key!=a=b", the later = belongs to the value.
	if i := strings.Index(entry, "!="); i >= 0 {
		key := strings.TrimSpace(entry[:i])
		if key == "" {
			return conceptListFilter{}, fmt.Errorf("malformed where entry %q: key must not be empty (expected key=value or key!=value)", entry)
		}
		return conceptListFilter{key: key, value: strings.TrimSpace(entry[i+2:]), not: true}, nil
	}
	if i := strings.Index(entry, "="); i >= 0 {
		key := strings.TrimSpace(entry[:i])
		if key == "" {
			return conceptListFilter{}, fmt.Errorf("malformed where entry %q: key must not be empty (expected key=value or key!=value)", entry)
		}
		return conceptListFilter{key: key, value: strings.TrimSpace(entry[i+1:])}, nil
	}
	return conceptListFilter{}, fmt.Errorf("malformed where entry %q: expected key=value or key!=value", entry)
}

func frontmatterValueMatches(value interface{}, want string) bool {
	switch v := value.(type) {
	case string:
		return v == want
	case []string:
		for _, item := range v {
			if item == want {
				return true
			}
		}
		return false
	case nil:
		// An explicit YAML `key:` is the parser's empty scalar value.
		return want == ""
	default:
		return false
	}
}

func matchesConceptListFilters(fm *okf.Frontmatter, filters []conceptListFilter) bool {
	for _, filter := range filters {
		value, exists := fm.Get(filter.key)
		matches := exists && frontmatterValueMatches(value, filter.value)
		if filter.not == matches {
			return false
		}
	}
	return true
}

func parseConceptListTimestamp(value string) (time.Time, error) {
	if len(value) == len("2006-01-02") {
		return time.Parse("2006-01-02", value)
	}
	return time.Parse(time.RFC3339, value)
}

func toolConceptList(k *kb.KB) Tool {
	return Tool{
		Name:        "concept_list",
		Description: "Inventory (id, title, type, status; fields adds keys, content_hash too) under a scope prefix, by id; empty = all. filters apply before limit (500, max 1000); truncated gives total and next_offset, pass it as offset. Curated: index_get.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"scope": {
					"type": "string"
				},
				"limit": {
					"type": "integer"
				},
				"offset": {"type": "integer"},
				"fields": {"type": "array", "items": {"type": "string"}},
				"where": {
					"type": "array",
					"items": {"type": "string"},
					"description": "ANDed frontmatter key=value or key!=value; list fields match any element; case-sensitive; a missing key matches != only"
				},
				"timestamp_before": {
					"type": "string",
					"description": "Exclusive, RFC3339 or YYYY-MM-DD"
				},
				"timestamp_after": {
					"type": "string",
					"description": "Exclusive, RFC3339 or YYYY-MM-DD"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Scope           string   `json:"scope"`
				Limit           int      `json:"limit"`
				Offset          int      `json:"offset"`
				Where           []string `json:"where"`
				Fields          []string `json:"fields"`
				TimestampBefore *string  `json:"timestamp_before"`
				TimestampAfter  *string  `json:"timestamp_after"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if err := checkWhereClauses("concept_list", params.Where); err != nil {
				return errorResult(err.Error()), nil
			}
			// content_hash is a pseudo-field (#835): not a frontmatter key but
			// the concept's hash, so an agent that lists then patches gets each
			// if_match without a read apiece. Pulled out of fields before the
			// 8-key cap, which counts frontmatter keys.
			withContentHash := false
			frontmatterFields := params.Fields[:0:0]
			for _, f := range params.Fields {
				if f == "content_hash" {
					withContentHash = true
					continue
				}
				frontmatterFields = append(frontmatterFields, f)
			}
			params.Fields = frontmatterFields
			if len(params.Fields) > maxConceptListFields {
				return errorResult("concept_list: fields: at most 8 non-empty keys"), nil
			}
			for _, f := range params.Fields {
				if strings.TrimSpace(f) == "" {
					return errorResult("concept_list: fields: at most 8 non-empty keys"), nil
				}
			}

			limit := params.Limit
			if limit <= 0 {
				limit = defaultConceptListLimit
			}
			if limit > maxConceptListLimit {
				limit = maxConceptListLimit
			}

			scope := strings.TrimSuffix(strings.ReplaceAll(params.Scope, "\\", "/"), "/")
			filters := make([]conceptListFilter, 0, len(params.Where))
			for _, entry := range params.Where {
				filter, err := parseConceptListFilter(entry)
				if err != nil {
					return errorResult(err.Error()), nil
				}
				filters = append(filters, filter)
			}

			var before, after *time.Time
			if params.TimestampBefore != nil {
				parsed, err := parseConceptListTimestamp(*params.TimestampBefore)
				if err != nil {
					return errorResult("invalid timestamp_before: expected RFC3339 or YYYY-MM-DD"), nil
				}
				before = &parsed
			}
			if params.TimestampAfter != nil {
				parsed, err := parseConceptListTimestamp(*params.TimestampAfter)
				if err != nil {
					return errorResult("invalid timestamp_after: expected RFC3339 or YYYY-MM-DD"), nil
				}
				after = &parsed
			}
			type conceptEntry struct {
				ID          string         `json:"id"`
				Title       string         `json:"title,omitempty"`
				Type        string         `json:"type,omitempty"`
				Status      string         `json:"status,omitempty"`
				Fields      map[string]any `json:"fields,omitempty"`
				ContentHash string         `json:"content_hash,omitempty"`
			}
			res, err := queryConcepts(k, ConceptQuery{
				Fields:          params.Fields,
				WithContentHash: withContentHash,
				Scope:           scope,
				Filters:         filters,
				Before:          before,
				After:           after,
				Include:         visiblePredicate(ctx, k),
			})
			if err != nil {
				return errorResult(fmt.Sprintf("concept_list: %v", err)), nil
			}
			entries := make([]conceptEntry, 0, len(res.Entries))
			for _, e := range res.Entries {
				entries = append(entries, conceptEntry{ID: e.ID, Title: e.Title, Type: e.Type, Status: e.Status, Fields: e.Fields, ContentHash: e.ContentHash})
			}
			filtersApplied := len(filters) > 0 || before != nil || after != nil
			timestampFilter := before != nil || after != nil

			total := len(entries)
			// Clamp first: an offset near the maximum int would overflow the sum.
			offset := min(max(params.Offset, 0), total)
			end := min(total, offset+min(limit, total))
			truncated := end < total
			entries = entries[offset:end]

			result := map[string]interface{}{
				"count":   len(entries),
				"results": entries,
			}
			if truncated {
				result["truncated"] = true
				result["next_offset"] = end
			}
			if truncated || offset > 0 {
				result["total"] = total
			}
			if filtersApplied {
				result["examined"] = res.Examined
			}
			if timestampFilter {
				result["skipped_timestamp"] = res.SkippedTimestamp
			}
			return jsonResult(result), nil
		},
	}
}

// --- graph_neighbors ---

// graph_neighbors returns at most defaultNeighborsLimit entries unless asked
// for more, capped at maxNeighborsLimit (D-new graph-neighbors-limit).
const (
	defaultNeighborsLimit = 200
	maxNeighborsLimit     = 1000
)

func toolGraphNeighbors(k *kb.KB) Tool {
	return Tool{
		Name:        "graph_neighbors",
		Description: "Neighbors within depth hops (1), nearest first: out = linked from it, in = linking to it, both. limit 200, max 1000; truncated gives total.",
		ReadOnly:    true,
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["id"],
			"properties": {
				"id": {
					"type": "string"
				},
				"depth": {
					"type": "integer"
				},
				"direction": {
					"type": "string",
					"enum": ["out", "in", "both"]
				},
				"limit": {"type": "integer"}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				ID        string `json:"id"`
				Depth     int    `json:"depth"`
				Direction string `json:"direction"`
				Limit     int    `json:"limit"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			if params.ID == "" {
				return errorResult("'id' is required"), nil
			}

			direction := params.Direction
			if direction == "" {
				direction = "out"
			}
			if direction != "out" && direction != "in" && direction != "both" {
				return errorResult(fmt.Sprintf("invalid direction %q: expected out, in, or both", direction)), nil
			}
			// Clamped to 1-12 like graph_path's max_hops; the response reports
			// the depth used.
			depth := clampInt(params.Depth, minGraphDepth, minGraphDepth, maxGraphDepth)

			graph, err := k.Links()
			if err != nil {
				return errorResult(fmt.Sprintf("graph_neighbors %q: %v", params.ID, err)), nil
			}
			// Trap: never traverse through a node the caller cannot see (D249).
			// Filtering only the output would let a narrowed token reach a
			// visible concept by way of a hidden one, disclosing that path; so
			// the walk runs on the visible-induced graph, where a hidden
			// concept is neither a result nor a transit node. For a whole-KB
			// principal every node is visible and the result is unchanged.
			visibleID := visiblePredicate(ctx, k)
			visible := func(id okf.ConceptID) bool { return visibleID(string(id)) }
			// An id that is no concept and that no page links to (a broken
			// link target still has in-edges) is a mistake, not an empty
			// neighborhood.
			_, exists := graph.Exists[okf.ConceptID(params.ID)]
			if !exists && len(graph.In[okf.ConceptID(params.ID)]) == 0 {
				return errorResult(fmt.Sprintf("graph_neighbors %q: concept not found", params.ID)), nil
			}
			neighbors, err := graph.NeighborsWithin(okf.ConceptID(params.ID), depth, direction, visible)
			if err != nil {
				return errorResult(fmt.Sprintf("graph_neighbors %q: %v", params.ID, err)), nil
			}

			type neighbor struct {
				ID       string `json:"id"`
				Distance int    `json:"distance"`
				// Bytes is the file size: what reading it costs (D301).
				Bytes int64 `json:"bytes,omitempty"`
				// Missing marks a link target that is not a concept (D241),
				// so an agent can tell a broken link from a neighbour.
				Missing bool `json:"missing,omitempty"`
			}
			list := []neighbor{}
			for id, dist := range neighbors {
				// Only visible entries were traversed, so a hidden target is
				// never flagged missing: that would disclose it (D226).
				_, exists := graph.Exists[okf.ConceptID(id)]
				list = append(list, neighbor{ID: id, Distance: dist, Bytes: graph.Bytes[okf.ConceptID(id)], Missing: !exists})
			}
			// Nearest first, then id, so a cut keeps the closest pages.
			sort.Slice(list, func(i, j int) bool {
				if list[i].Distance != list[j].Distance {
					return list[i].Distance < list[j].Distance
				}
				return list[i].ID < list[j].ID
			})
			limit := params.Limit
			if limit <= 0 {
				limit = defaultNeighborsLimit
			}
			limit = min(limit, maxNeighborsLimit)
			total := len(list)
			if total > limit {
				list = list[:limit]
			}

			result := map[string]interface{}{
				"id":        params.ID,
				"depth":     depth,
				"direction": direction,
				"neighbors": list,
				"count":     len(list),
			}
			if total > limit {
				result["truncated"] = true
				result["total"] = total
			}
			// Cross-KB edges of the requested page only: the walk does not cross
			// KBs. Nothing for a page the caller cannot see.
			if _, there := graph.Exists[okf.ConceptID(params.ID)]; there && visible(okf.ConceptID(params.ID)) {
				if cross := crossEdgesOf(ctx, k, okf.ConceptID(params.ID), direction != "in", direction != "out"); len(cross) > 0 {
					result["cross"], result["cross_count"] = cross, len(cross)
				}
			}
			return jsonResult(result), nil
		},
	}
}

// movedLabel renders one Moved-To/Moved-From trailer value for changes_since.
func movedLabel(dir, kbName string) string {
	if kbName == "" {
		return ""
	}
	return dir + " " + kbName
}

// observableLookback bounds how far back newestObservableHead looks.
const observableLookback = 30 * 24 * time.Hour

// newestObservableHead is the newest commit of the last observableLookback that
// changed a page the caller reads, or "" when there is none. It is what a
// partial caller is told is the head of a history it has no cursor in, in place
// of the KB's own.
func newestObservableHead(ctx requestContext, k *kb.KB) string {
	commits, _, err := gitx.LogNameStatusAt(k.Root, time.Now().Add(-observableLookback))
	if err != nil {
		return ""
	}
	visible := visiblePredicate(ctx, k)
	guard := newHistoryGuard(ctx, k)
	for _, c := range commits {
		for _, f := range c.Files {
			if isCartographerPath(f.Path) {
				continue
			}
			if id, ok := conceptIDFromGitPath(f.Path); ok && visible(id) && guard.pathVisible(c.SHA, f.Path, f.Status) {
				return c.SHA
			}
		}
	}
	return ""
}
