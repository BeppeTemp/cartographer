// tools_artifact.go implements the artifact_read/artifact_write/artifact_list/
// artifact_delete tools: direct MCP editing of KB-root artifacts. Provisioning
// artifacts (skills/, agents/, hooks/, mcp/, instructions.md) are scanned by
// internal/provisioning.BuildManifest; templates/ are KB-only artifacts (D109)
// deliberately excluded from that manifest.
//
// All four are registered on every KB (RegisterKBTools); artifact_write and
// artifact_delete need a token with rw scope on the KB, like any other write (D906).

package mcpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/lint"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// artifactMaxFileSize caps the size of a single artifact file accepted by
// artifact_write (D71): these files are injected as instructions/config that
// client agents execute — a generous but bounded cap keeps a runaway write
// from bloating the KB repo.
// It is also the cap on every read from disk (artifact_read, artifact_list,
// sync_pull): a file over it is reported oversized, never read.
const artifactMaxFileSize = contract.ArtifactMaxFileSize

// artifactMaxPathLen caps the length of the "path" argument, defensive
// against pathological inputs before any filesystem call is made.
const artifactMaxPathLen = 400

// artifactSlugPattern matches lowercase-hyphenated artifact names (D71: "slug
// minuscolo-trattinato"), including the "--" namespace separator used by
// KB skills (e.g. "query-rete", see internal/skill doc comment).
var artifactSlugPattern = regexp.MustCompile(`^[a-z0-9]+(-{1,2}[a-z0-9]+)*$`)

// artifactManifestKBKey is the placeholder KB name passed to
// provisioning.BuildManifest/ReadArtifactFiles from artifact_list, which
// operates on a single KB and does not need the real name (Source is not
// part of the tool's output).
const artifactManifestKBKey = "kb"

// artifactPathInfo is the result of classifying a whitelisted artifact path.
type artifactPathInfo struct {
	Kind string // "skill" | "agent" | "hook" | "mcp" | "instructions" | "template" | "paths" | "glossary"
	Name string // artifact name (slug); "" for instructions, paths and glossary
}

// ntfsGitShortName matches the 8.3 short name NTFS gives a ".git" directory.
var ntfsGitShortName = regexp.MustCompile(`(?i)^git~[0-9]+$`)

// hiddenPathSegment returns the first segment of rel that is hidden: it starts
// with a dot, or it is a name a file system maps to ".git" (NTFS "GIT~1"). Both
// "/" and "\" separate segments, so the answer does not depend on the host the
// KB is checked out on. An artifact path has no hidden segment, and neither
// does a directory the artifact tools move: a nested ".git" is no part of an
// artifact.
func hiddenPathSegment(rel string) (string, bool) {
	for _, seg := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.HasPrefix(seg, ".") || ntfsGitShortName.MatchString(seg) {
			return seg, true
		}
	}
	return "", false
}

// hiddenEntryUnder returns the slash-separated path, relative to dir, of the
// first hidden file or directory below it that is not a junk file (a Finder
// .DS_Store goes with the folder, it is never a reason to refuse; a hidden
// directory is never junk, nor is anything below a junk directory), or
// "" when there is none.
func hiddenEntryUnder(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(abs string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if abs == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, abs)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		// The entry's own name decides, whatever its ancestors are: a junk
		// directory (__pycache__/) excuses nothing below it. Only a regular
		// file whose own name is junk (.DS_Store) is let through.
		if _, hidden := hiddenPathSegment(d.Name()); hidden && !(d.Type().IsRegular() && kb.IsJunkPath(d.Name())) {
			found = rel
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// classifyArtifactPath validates relPath against the D71 whitelist and
// extracts its (kind, name). This is the single path guard shared by all
// four artifact_* tools: skills/<slug>/**, agents/<slug>.md, hooks/**,
// mcp/<slug>.json, instructions.md, templates/<slug>.md, and the path
// placeholder registry paths.yaml (D263) and the glossary glossary.yaml (D276). Rejects absolute
// paths, traversal ("../"), a hidden segment under any kind (hiddenPathSegment),
// and anything not matching one of those shapes.
func classifyArtifactPath(relPath string) (artifactPathInfo, error) {
	return classifyArtifactPathFor(relPath, false)
}

// classifyArtifactPathFor is classifyArtifactPath for an operation that names a
// file that may exist (read, delete, a move's source: the default) or one it is
// about to create (newPath: artifact_write, the kb_repair rename target). Only the
// remedy of a control-character refusal differs: a file in the git is removed or
// renamed with git, a path to be created is renamed by the caller.
func classifyArtifactPathFor(relPath string, newPath bool) (artifactPathInfo, error) {
	if relPath == "" {
		return artifactPathInfo{}, fmt.Errorf("'path' is required")
	}
	if len(relPath) > artifactMaxPathLen {
		return artifactPathInfo{}, fmt.Errorf("path too long (max %d chars)", artifactMaxPathLen)
	}
	if filepath.IsAbs(relPath) {
		return artifactPathInfo{}, fmt.Errorf("path not allowed: absolute path %q", relPath)
	}

	clean := filepath.ToSlash(filepath.Clean(relPath))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return artifactPathInfo{}, fmt.Errorf("path not allowed: %q escapes the KB root", relPath)
	}
	if i := strings.IndexFunc(relPath, unicode.IsControl); i >= 0 {
		c, _ := utf8.DecodeRuneInString(relPath[i:])
		seg := relPath
		for _, s := range strings.Split(relPath, "/") {
			if strings.IndexFunc(s, unicode.IsControl) >= 0 {
				seg = s
				break
			}
		}
		remedy := "no artifact tool reaches such a file: remove or rename it with git in the KB's repository"
		if newPath {
			remedy = "choose another name"
		}
		return artifactPathInfo{}, fmt.Errorf("path not allowed: the segment %q holds the control character U+%04X; %s", seg, c, remedy)
	}
	if seg, hidden := hiddenPathSegment(clean); hidden {
		return artifactPathInfo{}, fmt.Errorf("path not allowed: %q has the hidden segment %q: an artifact path has no segment starting with a dot", relPath, seg)
	}
	// Only the canonical spelling is accepted, so the callers' symlink walk and
	// the join visit the same components.
	if clean != relPath {
		return artifactPathInfo{}, nonCanonicalPathError(relPath, clean, newPath)
	}

	if clean == "instructions.md" {
		return artifactPathInfo{Kind: "instructions"}, nil
	}
	// The KB's placeholder vocabulary (D263). KB-only like templates: it is
	// never materialized on a client, sync_pull serves it parsed.
	if clean == kb.PathRegistryFile {
		return artifactPathInfo{Kind: "paths"}, nil
	}
	// The KB's terminology (D276): KB-only data, like paths.yaml.
	if clean == kb.GlossaryFile {
		return artifactPathInfo{Kind: "glossary"}, nil
	}

	segs := strings.Split(clean, "/")
	switch segs[0] {
	case "agents":
		if len(segs) == 2 && strings.HasSuffix(segs[1], ".md") {
			slug := strings.TrimSuffix(segs[1], ".md")
			if artifactSlugPattern.MatchString(slug) {
				return artifactPathInfo{Kind: "agent", Name: slug}, nil
			}
		}
	case "mcp":
		if len(segs) == 2 && strings.HasSuffix(segs[1], ".json") {
			slug := strings.TrimSuffix(segs[1], ".json")
			if artifactSlugPattern.MatchString(slug) {
				return artifactPathInfo{Kind: "mcp", Name: slug}, nil
			}
		}
	case "templates":
		if len(segs) == 2 && strings.HasSuffix(segs[1], ".md") {
			slug := strings.TrimSuffix(segs[1], ".md")
			if artifactSlugPattern.MatchString(slug) {
				return artifactPathInfo{Kind: "template", Name: slug}, nil
			}
		}
	case "skills":
		if len(segs) >= 3 && artifactSlugPattern.MatchString(segs[1]) {
			return artifactPathInfo{Kind: "skill", Name: segs[1]}, nil
		}
	case "hooks":
		if len(segs) >= 2 && segs[1] != "" {
			return artifactPathInfo{Kind: "hook", Name: segs[1]}, nil
		}
	}

	return artifactPathInfo{}, fmt.Errorf(
		"path %q is not a whitelisted artifact path (skills/<slug>/**, agents/<slug>.md, hooks/**, mcp/<slug>.json, instructions.md, templates/<slug>.md, paths.yaml, glossary.yaml)",
		relPath)
}

// nonCanonicalPathError is the refusal of a path that is not its own clean
// spelling. A backslash is named first, as on every OS: Windows' filepath.Clean
// turns it into a separator, which would otherwise propose a nested path (#2544).
func nonCanonicalPathError(relPath, clean string, newPath bool) error {
	if strings.Contains(relPath, `\`) {
		if seg, why := nonPortableSegment(relPath); seg != "" {
			remedy := "remove or rename it with git in the KB's repository (no artifact tool reaches it on this server)"
			if newPath {
				remedy = "choose another name"
			}
			return fmt.Errorf("path not allowed: %s", nonPortableRefusal(seg, why, remedy))
		}
	}
	return fmt.Errorf("path not allowed: %q is not canonical, use %q", relPath, clean)
}

// nonPortableSegment returns the first segment of the slash path rel that a
// Windows file system does not hold under its own spelling, and why: a device
// name ("con", "NUL.txt", "com1": contract.WindowsReservedName, the list a
// client refuses), a name ending in a dot or a blank, which Windows drops, or a
// name holding a colon, which NTFS reads as a stream: "ref:x.md" is written as
// an empty "ref" with its content in the stream "x.md", and git commits the
// empty file (#2499), or a character Windows forbids in a file name
// (< > | " * ? and 0x00-0x1F, #2530), or a backslash, which Windows reads as a
// path separator (#2539).
//
// artifact_write, artifact_move and the kb_repair skill rename check it on every OS
// (#2498), as a client checks every path a
// server sends (contract.ValidArtifactFilePath): on a Windows server git cannot
// add the file Go wrote, so the commit fails and the file it cannot see either
// stays and fails every later write; a KB written elsewhere is synced by
// Windows clients, which refuse the whole artifact. Reads and deletes do not
// check it, so a file written before the rule can still be removed.
func nonPortableSegment(rel string) (seg, why string) {
	for _, s := range strings.Split(rel, "/") {
		switch {
		case contract.WindowsReservedName(s):
			return s, "is a Windows device name"
		case strings.HasSuffix(s, ".") || strings.HasSuffix(s, " "):
			return s, "ends with a dot or a blank, which Windows drops"
		case strings.Contains(s, ":"):
			return s, "holds a colon, which Windows reads as a file stream"
		}
		if strings.Contains(s, `\`) {
			return s, `holds the character "\", which Windows reads as a path separator`
		}
		if i := strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || strings.ContainsRune(`<>|"*?`, r) }); i >= 0 {
			c, _ := utf8.DecodeRuneInString(s[i:])
			if unicode.IsControl(c) {
				return s, fmt.Sprintf("holds the control character U+%04X, which Windows forbids in a file name", c)
			}
			return s, fmt.Sprintf("holds the character %q, which Windows forbids in a file name", string(c))
		}
	}
	return "", ""
}

// nonPortableRefusal is the one text of a refused spelling, for every writer
// and guard: the segment, why, and the remedy of the caller.
func nonPortableRefusal(seg, why, remedy string) string {
	return fmt.Sprintf("the segment %q %s; an artifact path must be one every client can write, %s", seg, why, remedy)
}

// existingArtifactPathRefusal is the guard of a file that already exists and
// only moves or is renamed with its skill or hook (artifact_move onto its
// target, the kb_repair skill rename): "" when rel (slash path under the KB
// root) can be carried, else why not, for "path not allowed: ..." (#2498). The
// remedy is not to choose another name but to deal with that file (#2544).
func existingArtifactPathRefusal(k *kb.KB, rel string) string {
	remedy := "delete or rename that file first (artifact_delete reaches it)"
	if seg, _ := nonPortableSegment(rel); seg != "" && strings.IndexFunc(seg, unicode.IsControl) >= 0 {
		remedy = "remove or rename it with git in the KB's repository (no artifact tool reaches it)"
	}
	return artifactPathRefusalFor(k, rel, remedy)
}

func artifactPathRefusalFor(k *kb.KB, rel, remedy string) string {
	if seg, why := nonPortableSegment(rel); seg != "" {
		return nonPortableRefusal(seg, why, remedy)
	}
	abs, err := k.ResolveRootPath(rel)
	if err != nil {
		return "" // the caller's own resolution reports it
	}
	if what, n, limit := windowsPathTooLong(k, abs); n > 0 {
		return fmt.Sprintf("on this Windows server the full path of its %s, the KB's location included, is %d characters, past the %d git reads there without core.longpaths: use a shorter path", what, n, limit-1)
	}
	return ""
}

// hostIsWindows is runtime.GOOS == "windows", a variable so that a test on
// another OS can apply the Windows path limit.
var hostIsWindows = runtime.GOOS == "windows"

// The path lengths, in UTF-16 units, that git for Windows reads without
// core.longpaths: a file's full path under MAX_PATH (260, its NUL included), a
// directory's under 248 (what CreateDirectory takes).
const (
	windowsMaxPath    = 260
	windowsMaxDirPath = 248
)

// windowsPathTooLong reports, on a Windows server, what of abs git cannot read
// without core.longpaths ("folder" or "file"), its length and the limit it
// reaches; n is 0 when it fits, on any other OS, and when the KB's git config
// sets core.longpaths. Go writes such a path anyway (it prefixes \\?\), git
// does not see it, and every later write of the KB fails on it (#2498).
func windowsPathTooLong(k *kb.KB, abs string) (what string, n, limit int) {
	if !hostIsWindows {
		return "", 0, 0
	}
	abs = windowsFinalPath(k.Root, abs)
	if d := utf16Len(filepath.Dir(abs)); d >= windowsMaxDirPath {
		what, n, limit = "folder", d, windowsMaxDirPath
	} else if f := utf16Len(abs); f >= windowsMaxPath {
		what, n, limit = "file", f, windowsMaxPath
	} else {
		return "", 0, 0
	}
	if gitx.ConfigTrue(k.Root, "core.longpaths") {
		return "", 0, 0
	}
	return what, n, limit
}

// windowsFinalPath rewrites abs, a path under root, with root in its final long
// form: the form git measures against MAX_PATH. TRAP (D214), found on the
// Windows runners: TEMP is the 8.3 short form (C:\Users\RUNNER~1\...), so a
// KB root carries "RUNNER~1" while Git for Windows canonicalizes its work tree
// through GetFinalPathNameByHandle ("runneradmin", 3 characters more) and
// counts that plus the relative path. Measuring the short form passed a path
// git then refused ("Filename too long") after the file was on disk.
// filepath.EvalSymlinks expands 8.3 components and resolves links on Windows,
// as git does; on an error the root stays as given.
func windowsFinalPath(root, abs string) string {
	long, err := filepath.EvalSymlinks(root)
	if err != nil || long == root {
		return abs
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return abs
	}
	return filepath.Join(long, rel)
}

// utf16Len is the length of s in UTF-16 units, the unit of Windows' limits.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r) // never -1: ranging a string yields no surrogate
	}
	return n
}

// sha256Hex returns the hex-encoded sha256 of data — the if_match currency
// used uniformly by the four artifact_* tools (plain content hash, no path
// prefix, unlike provisioning's aggregate ContentHashDir/contentHashFile).
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// rejectArtifactSymlinks refuses a symlink on any component of relPath under
// root. It walks the cleaned path, the one a join resolves, so the guard and
// the access visit the same components.
func rejectArtifactSymlinks(root, relPath string) error {
	clean := filepath.ToSlash(filepath.Clean(relPath))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("path not allowed: %q escapes the KB root", relPath)
	}
	if clean == "." {
		return nil
	}
	current := root
	for _, part := range strings.Split(clean, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path not allowed: symlink %q", relPath)
		}
	}
	return nil
}

func rejectArtifactTreeSymlinks(root string) error {
	for _, rel := range []string{"skills", "agents", "hooks", "mcp", "instructions.md", "templates", kb.PathRegistryFile, kb.GlossaryFile} {
		if err := rejectArtifactSymlinks(root, rel); err != nil {
			return err
		}
		path := filepath.Join(root, rel)
		if err := filepath.WalkDir(path, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("path not allowed: symlink %q", path)
			}
			return nil
		}); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// --- artifact_read ---

func toolArtifactRead(k *kb.KB) Tool {
	return Tool{
		Name:        "artifact_read",
		ReadOnly:    true,
		Description: "Reads a KB-root artifact (skills/, agents/, hooks/, mcp/, instructions.md, templates/<slug>.md, paths.yaml, glossary.yaml). Returns content and sha256, the if_match for artifact_write/artifact_delete.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["path"],
			"properties": {
				"path": {
					"type": "string"
				}
				,"encoding": {"type":"string","enum":["text","base64"]}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path     string `json:"path"`
				Encoding string `json:"encoding"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			info, err := classifyArtifactPath(params.Path)
			if err != nil {
				return errorResult(relPathErr(err, k.Root) + "; a KB page is read with concept_read (its id, no .md), a folder's index with index_get"), nil
			}
			if params.Encoding != "" && params.Encoding != "text" && params.Encoding != "base64" {
				return errorResult("encoding must be text or base64"), nil
			}
			if err := rejectArtifactSymlinks(k.Root, params.Path); err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}
			abs, err := k.ResolveRootPath(params.Path)
			if err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}
			data, oversized, err := contract.ReadFileCapped(abs)
			if err != nil {
				if os.IsNotExist(err) {
					return errorResult(fmt.Sprintf("not_found: %s", params.Path)), nil
				}
				return errorResult(fmt.Sprintf("artifact_read %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}
			if oversized > 0 {
				return errorResult(fmt.Sprintf("oversized: %s is %d bytes, over the %d bytes cap of an artifact file; it is not read", params.Path, oversized, artifactMaxFileSize)), nil
			}
			if info.Kind == "mcp" {
				if _, parseErr := contract.ParseMCPServerSpec(info.Name, data); parseErr != nil {
					return errorResult(fmt.Sprintf("not_found: %s", params.Path)), nil
				}
			}

			encoding := "text"
			content := string(data)
			if params.Encoding == "base64" || !utf8.Valid(data) {
				encoding, content = "base64", base64.StdEncoding.EncodeToString(data)
			}
			result := map[string]interface{}{
				"path":     params.Path,
				"content":  content,
				"encoding": encoding,
				"sha256":   sha256Hex(data),
			}
			return jsonResult(result), nil
		},
	}
}

// --- artifact_list ---

// artifactFileEntry/artifactEntry shape the artifact_list JSON output.
type artifactFileEntry struct {
	Path       string `json:"path"`
	SHA256     string `json:"sha256,omitempty"`
	Executable bool   `json:"executable"`
	// Oversized is the size of a file over the artifact file cap: it has no
	// sha256 and is not read.
	Oversized int64 `json:"oversized,omitempty"`
}

type artifactEntry struct {
	Kind  string              `json:"kind"`
	Name  string              `json:"name"`
	Files []artifactFileEntry `json:"files"`
}

// templateListEntry is the metadata emitted by template_list. Bodies stay on
// the explicit artifact_read path.
type templateListEntry struct {
	Slug  string   `json:"slug"`
	Type  string   `json:"type"`
	Title string   `json:"title"`
	Vars  []string `json:"vars"`
	// The template's schema (D352), from its x-template.* keys.
	Description      string              `json:"description,omitempty"`
	Sections         []string            `json:"sections,omitempty"`
	OptionalSections []string            `json:"optional_sections,omitempty"`
	SectionAliases   map[string][]string `json:"section_aliases,omitempty"`
	RequiredFields   []string            `json:"required_fields,omitempty"`
	OptionalFields   []string            `json:"optional_fields,omitempty"`
	FieldValues      map[string][]string `json:"field_values,omitempty"`
	OpenSections     bool                `json:"open_sections,omitempty"`
}

// artifactFilePrefix maps a (kind, name) to the path prefix used to turn a
// provisioning.ArtifactFile's artifact-relative Path into a KB-root-relative
// path, mirroring the destinations in classifyArtifactPath.
func artifactFilePrefix(kind, name string) string {
	switch kind {
	case "skill":
		return "skills/" + name + "/"
	case "hook":
		return "hooks/" + name + "/"
	case "agent":
		return "agents/"
	case "mcp":
		return "mcp/"
	case "template":
		return "templates/"
	}
	return ""
}

func toolArtifactList(k *kb.KB) Tool {
	return Tool{
		Name:     "artifact_list",
		ReadOnly: true,
		Description: "Lists KB-root artifacts: provisioning skill/agent/hook/mcp/instructions artifacts and " +
			"KB-only templates. Each has files and sha256 values for artifact_write/artifact_delete.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			catalog, err := listKBArtifacts(k, nil)
			if err != nil {
				return errorResult("artifact_list: " + err.Error()), nil
			}
			var out []artifactEntry
			for _, a := range catalog.Artifacts {
				entry := artifactEntry{Kind: a.Kind, Name: a.Name}
				for _, f := range a.Files {
					fe := artifactFileEntry{Path: f.Path, Executable: f.Executable, Oversized: f.Oversized}
					if f.Oversized == 0 {
						fe.SHA256 = sha256Hex(f.Content)
					}
					entry.Files = append(entry.Files, fe)
				}
				out = append(out, entry)
			}

			res, _ := json.Marshal(out)
			return textResult(string(res)), nil
		},
	}
}

// listTemplateSlugs directly scans templates/, because template is deliberately
// absent from the provisioning manifest. It does not validate content: an
// out-of-band invalid template must remain readable and repairable through the
// artifact lifecycle, while concept_new always revalidates the selected file.
func listTemplateSlugs(k *kb.KB) ([]string, error) {
	if err := rejectArtifactSymlinks(k.Root, "templates"); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(k.Root, "templates"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		slug := strings.TrimSuffix(entry.Name(), ".md")
		if !artifactSlugPattern.MatchString(slug) {
			continue
		}
		relPath := "templates/" + entry.Name()
		if err := rejectArtifactSymlinks(k.Root, relPath); err != nil {
			return nil, err
		}
		out = append(out, slug)
	}
	sort.Strings(out)
	return out, nil
}

// scanTemplates validates and projects templates for the discovery tool. A
// malformed out-of-band file is reported here rather than silently advertised
// as renderable; artifact_list/artifact_read still let an agent repair it.
func scanTemplates(k *kb.KB) ([]templateListEntry, error) {
	slugs, err := listTemplateSlugs(k)
	if err != nil {
		return nil, err
	}
	out := make([]templateListEntry, 0, len(slugs))
	for _, slug := range slugs {
		data, oversized, err := contract.ReadFileCapped(filepath.Join(k.Root, "templates", slug+".md"))
		if errors.Is(err, contract.ErrNotRegular) || oversized > 0 {
			continue // a symlinked or oversized template is not listed, nor read
		}
		if err != nil {
			return nil, err
		}
		fm, _, vars, err := validateTemplateArtifact(data)
		if err != nil {
			return nil, fmt.Errorf("template %q: %w", slug, err)
		}
		title, _ := fm.Get("title")
		titleString, _ := title.(string)
		entry := templateListEntry{Slug: slug, Type: fm.Type(), Title: titleString, Vars: vars}
		if info, ok := kb.ParseTemplate(slug, string(data)); ok {
			entry.Description, entry.Sections, entry.OptionalSections = info.Description, info.Sections, info.OptionalSections
			entry.SectionAliases, entry.RequiredFields, entry.OptionalFields = info.Aliases, info.RequiredFields, info.OptionalFields
			entry.FieldValues, entry.OpenSections = info.FieldValues, info.OpenSections
		}
		out = append(out, entry)
	}
	return out, nil
}

func toolTemplateList(k *kb.KB) Tool {
	return Tool{
		Name: "template_list", ReadOnly: true,
		Description: "Lists KB-only concept templates: slug, type, title, variables. Read a template body with artifact_read.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			templates, err := scanTemplates(k)
			if err != nil {
				return errorResult("template_list: " + err.Error()), nil
			}
			return jsonResult(templates), nil
		},
	}
}

// --- artifact_write ---

func toolArtifactWrite(k *kb.KB) Tool {
	return Tool{
		Name: "artifact_write",
		Description: "Creates or updates a KB-root artifact (skills/<slug>/**, agents/<slug>.md, " +
			"hooks/**, mcp/<slug>.json, instructions.md, templates/<slug>.md, paths.yaml, glossary.yaml). " +
			"On an existing file, if_match (sha256 from artifact_read/artifact_list) is required: " +
			"stale_write if missing or different. On a new file omit it: already_exists if it exists. " +
			"Validates structured artifacts before writing: template frontmatter and variables, " +
			"the paths.yaml schema (paths:/repos: key -> {description, default: ~/…, remote}) and the glossary.yaml schema " +
			"(terms: list of {canonical, aliases: [..], forbidden: [..]}).",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["path", "content"],
			"properties": {
				"path": {
					"type": "string",
					"description": "Path relative to the KB root, e.g. skills/my-skill/SKILL.md"
				},
				"content": {
					"type": "string",
					"description": "New file content, text by default or base64 when encoding is base64"
				},
				"encoding": {"type":"string","enum":["text","base64"],"description":"Content encoding; defaults to text"},
				"executable": {"type":"boolean","description":"Optional executable bit; omitted preserves an existing file mode and defaults false for a new file"},
				"if_match": {
					"type": "string",
					"description": "Expected sha256 of the current content — required when overwriting an existing file, omit when creating a new one"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path       string `json:"path"`
				Content    string `json:"content"`
				IfMatch    string `json:"if_match"`
				Encoding   string `json:"encoding"`
				Executable *bool  `json:"executable"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			info, err := classifyArtifactPathFor(params.Path, true)
			if err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}
			// Before anything reaches the disk: a name git cannot add on
			// Windows would stay and fail every later write (#2498).
			if seg, why := nonPortableSegment(params.Path); seg != "" {
				return errorResult(fmt.Sprintf("artifact_write %q: path not allowed: %s", params.Path, nonPortableRefusal(seg, why, "choose another name"))), nil
			}

			if params.Encoding != "" && params.Encoding != "text" && params.Encoding != "base64" {
				return errorResult("encoding must be text or base64"), nil
			}
			data := []byte(params.Content)
			if params.Encoding == "base64" {
				var decodeErr error
				data, decodeErr = base64.StdEncoding.DecodeString(params.Content)
				if decodeErr != nil {
					return errorResult("encoding base64: invalid content"), nil
				}
			}
			if len(data) > artifactMaxFileSize {
				return errorResult(fmt.Sprintf(
					"artifact_write %q: decoded content is %d bytes, exceeds the %d bytes cap",
					params.Path, len(data), artifactMaxFileSize)), nil
			}

			if info.Kind == "instructions" && len(data) > contract.MaxInstructionsBytes {
				return errorResult(fmt.Sprintf(
					"artifact_write %q: content is %d bytes, exceeds the %d bytes cap of instructions.md (readers cut it there)",
					params.Path, len(data), contract.MaxInstructionsBytes)), nil
			}

			abs, err := k.ResolveRootPath(params.Path)
			if err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}
			if what, n, limit := windowsPathTooLong(k, abs); n > 0 {
				return errorResult(fmt.Sprintf("artifact_write %q: path not allowed: on this Windows server the full path of its %s, the KB's location included, is %d characters, past the %d git reads there without core.longpaths: use a shorter path", params.Path, what, n, limit-1)), nil
			}
			if err := rejectArtifactSymlinks(k.Root, params.Path); err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}

			existing, existingSize, statErr := contract.ReadFileCapped(abs)
			if existingSize > 0 {
				return errorResult(fmt.Sprintf("oversized: %s is %d bytes, over the %d bytes cap of an artifact file; it is neither read nor overwritten (replace it through git)", params.Path, existingSize, artifactMaxFileSize)), nil
			}
			fileExists := statErr == nil
			if statErr != nil && !os.IsNotExist(statErr) {
				return errorResult(fmt.Sprintf("artifact_write %q: %v", params.Path, statErr)), nil
			}

			switch {
			case fileExists && params.IfMatch == "":
				return errorResult(fmt.Sprintf(
					"already_exists: %s already exists (sha256 %s) — pass if_match to overwrite",
					params.Path, sha256Hex(existing))), nil
			case fileExists && params.IfMatch != sha256Hex(existing):
				return errorResult(fmt.Sprintf("stale_write: %s content-hash mismatch; current sha256 %s", params.Path, sha256Hex(existing))), nil
			case !fileExists && params.IfMatch != "":
				return errorResult(fmt.Sprintf("stale_write: %s not found", params.Path)), nil
			}
			mode := os.FileMode(0o644)
			if fileExists {
				stat, statErr := os.Stat(abs)
				if statErr != nil {
					return errorResult(fmt.Sprintf("artifact_write %q: stat: %v", params.Path, statErr)), nil
				}
				mode = stat.Mode()
			}

			if err := validateArtifactContent(info, params.Path, data); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}
			if err := refuseNewShellDescriptor(info, params.Path, data, existing, fileExists); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: %v", params.Path, err)), nil
			}
			if params.Executable != nil && *params.Executable && isStructuredArtifact(info, params.Path) {
				return errorResult("executable is not allowed for structured artifact files"), nil
			}

			if err := k.CheckCommittable(abs); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: %v", params.Path, err)), nil
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: mkdir: %v", params.Path, relPathErr(err, k.Root))), nil
			}
			if err := os.WriteFile(abs, data, 0o644); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}
			if params.Executable != nil {
				if *params.Executable {
					mode = 0o755
				} else {
					mode = 0o644
				}
			}
			if err := os.Chmod(abs, mode); err != nil {
				return errorResult(fmt.Sprintf("artifact_write %q: chmod: %v", params.Path, relPathErr(err, k.Root))), nil
			}

			result := map[string]interface{}{
				"path":   params.Path,
				"sha256": sha256Hex(data),
			}
			warnings := append(hookClientWarnings(info, params.Path, data), agentClientWarnings(info, data)...)
			if len(warnings) > 0 {
				result["warnings"] = warnings
			}
			return jsonResult(result), nil
		},
	}
}

// refuseNewShellDescriptor is the write gate of R133a: an mcp/<slug>.json, or
// a skill's SKILL.md or an agent whose frontmatter declares an MCP server,
// that starts a shell with a command string is refused when the file is new or
// its bytes change; identical bytes pass, and so does kb_repair, which never
// calls this (it must be able to repair a file already in the KB). It is not
// part of validateArtifactContent, which the repair paths share, nor of the
// parser: a file written through git keeps syncing (D71).
func refuseNewShellDescriptor(info artifactPathInfo, relPath string, data, existing []byte, existed bool) error {
	if existed && bytes.Equal(existing, data) {
		return nil
	}
	const fix = "give the program and its arguments separately (command + args), or write the file through git and have it approved"
	switch {
	case info.Kind == "mcp":
		spec, err := contract.ParseMCPServerSpec(info.Name, data)
		if err != nil {
			return nil // validateArtifactContent says why
		}
		if interpreter, flag, ok := spec.ShellCommand(); ok {
			return fmt.Errorf("command %s with %s runs a shell string; %s", interpreter, flag, fix)
		}
	case (info.Kind == "skill" && isTopLevelSkillFile(relPath)) || info.Kind == "agent":
		// Only a server the file did not already declare, byte for byte in
		// command and args, is new: an edit of the body or of another key of a
		// file that already holds a shell server stays possible.
		had := map[string]bool{}
		if existed {
			for _, h := range contract.FrontmatterMCPShellCommands(existing) {
				had[h.Server+"\x00"+h.Spec] = true
			}
		}
		var added []string
		for _, h := range contract.FrontmatterMCPShellCommands(data) {
			if !had[h.Server+"\x00"+h.Spec] {
				added = append(added, fmt.Sprintf("%q (%s %s)", h.Server, h.Interpreter, h.Flag))
			}
		}
		if len(added) > 0 {
			return fmt.Errorf("frontmatter MCP server(s) %s run a shell string; %s", strings.Join(added, ", "), fix)
		}
	}
	return nil
}

// isTopLevelSkillFile is skills/<slug>/SKILL.md, the file a client reads as the
// skill; a SKILL.md deeper in the directory is a resource.
func isTopLevelSkillFile(relPath string) bool {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	return len(parts) == 3 && parts[0] == "skills" && parts[2] == "SKILL.md"
}

// validateArtifactContent runs the per-kind validation required before a
// write (D71 WP1). Only the files that actually carry structured content are
// validated (a hook only for its hook.json); other hook files and instructions.md get no validation beyond the
// generic size cap already applied by the caller.
func validateArtifactContent(info artifactPathInfo, relPath string, data []byte) error {
	if isStructuredArtifact(info, relPath) && !utf8.Valid(data) {
		return fmt.Errorf("content must be valid UTF-8")
	}
	switch info.Kind {
	case "skill":
		if filepath.Base(relPath) != "SKILL.md" {
			return nil // other files in the skill dir (scripts, resources, ...)
		}
		return contract.ValidateSkillFile(info.Name, data)
	case "agent":
		return contract.ValidateAgentFile(info.Name, data)
	case "mcp":
		if _, err := contract.ParseMCPServerSpec(info.Name, data); err != nil {
			return err
		}
		return nil
	case "template":
		_, _, _, err := validateTemplateArtifact(data)
		return err
	case "paths":
		// Strict: a registry that can be written can be read in full
		// (D263); the tolerant read path exists for files arriving by git.
		return kb.ValidatePathRegistry(data)
	case "glossary":
		// Strict for the same reason as paths.yaml (D276).
		return kb.ValidateGlossary(data)
	case "hook":
		if filepath.Base(relPath) != "hook.json" {
			return nil // the hook's script and other files
		}
		if _, err := contract.ValidateHookJSON(data); err != nil {
			return err
		}
		return contract.ValidateHookRequires(info.Name, data)
	case "instructions":
		return validateInstructionsRequires(data)
	default:
		return nil
	}
}

// hookClientWarnings names, for a hook.json that passed validation, the
// hook-capable clients that will not fire its event (D284). Empty for any other
// file: the hook may target a single client, so this informs and never rejects.
func hookClientWarnings(info artifactPathInfo, relPath string, data []byte) []string {
	if info.Kind != "hook" || filepath.Base(relPath) != "hook.json" {
		return nil
	}
	if w := contract.UnknownHookEvent(data); w != "" {
		return []string{w}
	}
	misses, err := contract.ValidateHookJSON(data)
	if err != nil || len(misses) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("this hook's event is not fired by: %s (it is not registered there at sync)", strings.Join(misses, ", "))}
}

// agentClientWarnings returns advisory client-specific warnings for an agent
// that passed validation: Kiro V2-only keys (#1717) and Antigravity retired or
// Claude-named tools in `providers.antigravity.tools`. Empty for any other
// artifact.
func agentClientWarnings(info artifactPathInfo, data []byte) []string {
	if info.Kind != "agent" {
		return nil
	}
	fmRaw, _, ok := okf.SplitFrontmatter(string(data))
	if !ok {
		return nil
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return nil
	}
	out := contract.KiroV2OnlyKeyWarnings(fm)
	return append(out, contract.AntigravityToolWarnings(fm)...)
}

func isStructuredArtifact(info artifactPathInfo, relPath string) bool {
	return (info.Kind == "skill" && filepath.Base(relPath) == "SKILL.md") || info.Kind == "agent" || info.Kind == "mcp" || info.Kind == "template" || info.Kind == "instructions" || info.Kind == "paths" || info.Kind == "glossary" || (info.Kind == "hook" && filepath.Base(relPath) == "hook.json")
}

var templateVariablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateTemplateText accepts only complete {{identifier}} placeholders. A
// colon form such as {{repo:key}} is rejected: it belongs to D75's client-side
// provisioning expansion, while these variables are rendered once server-side.
func validateTemplateText(text string) ([]string, error) {
	vars := map[string]bool{}
	for pos := 0; pos < len(text); {
		open := strings.Index(text[pos:], "{{")
		close := strings.Index(text[pos:], "}}")
		if open == -1 && close == -1 {
			break
		}
		if close >= 0 && (open == -1 || close < open) {
			return nil, fmt.Errorf("malformed template placeholder")
		}
		start := pos + open + 2
		endRel := strings.Index(text[start:], "}}")
		if endRel < 0 {
			return nil, fmt.Errorf("malformed template placeholder")
		}
		name := text[start : start+endRel]
		if !templateVariablePattern.MatchString(name) {
			return nil, fmt.Errorf("invalid template variable %q (use {{identifier}}; colon placeholders are not allowed)", name)
		}
		vars[name] = true
		pos = start + endRel + 2
	}
	out := make([]string, 0, len(vars))
	for name := range vars {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// validateTemplateArtifact parses a template and validates the deliberately
// small, logic-free grammar. It is also used by concept_new for templates that
// may have arrived out of band through Git.
func validateTemplateArtifact(data []byte) (*okf.Frontmatter, string, []string, error) {
	if !utf8.Valid(data) {
		return nil, "", nil, fmt.Errorf("content must be valid UTF-8")
	}
	fmRaw, body, hasFM := okf.SplitFrontmatter(string(data))
	if !hasFM {
		return nil, "", nil, fmt.Errorf("frontmatter is required")
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return nil, "", nil, fmt.Errorf("parse frontmatter: %w", err)
	}
	if err := validateTemplateFrontmatterRaw(fmRaw); err != nil {
		return nil, "", nil, err
	}
	if strings.TrimSpace(fm.Type()) == "" {
		return nil, "", nil, fmt.Errorf("frontmatter 'type' must be a non-empty literal string")
	}
	vars := map[string]bool{}
	addVars := func(text string) error {
		found, err := validateTemplateText(text)
		if err != nil {
			return err
		}
		for _, name := range found {
			vars[name] = true
		}
		return nil
	}
	for _, key := range fm.Keys() {
		// Template metadata (D352) is the template's own, never a page's: no
		// variable, and it is validated on its own terms.
		if strings.HasPrefix(key, kb.TemplateMetaPrefix) {
			continue
		}
		if err := addVars(key); err != nil {
			return nil, "", nil, fmt.Errorf("frontmatter key %q: %w", key, err)
		}
		if strings.Contains(key, "{{") || strings.Contains(key, "}}") {
			return nil, "", nil, fmt.Errorf("template variables are not allowed in frontmatter keys")
		}
		value, _ := fm.Get(key)
		switch v := value.(type) {
		case string:
			if err := addVars(v); err != nil {
				return nil, "", nil, fmt.Errorf("frontmatter %q: %w", key, err)
			}
		case []string:
			for _, item := range v {
				if err := addVars(item); err != nil {
					return nil, "", nil, fmt.Errorf("frontmatter %q: %w", key, err)
				}
			}
		}
	}
	if err := validateTemplateMeta(fm, body); err != nil {
		return nil, "", nil, err
	}
	if typeVars, err := validateTemplateText(fm.Type()); err != nil || len(typeVars) > 0 {
		return nil, "", nil, fmt.Errorf("frontmatter 'type' must be a non-empty literal string")
	}
	// The whole body is checked, but the variables are those of the page it
	// renders (concept_new keeps only a fenced sample's content): a
	// placeholder only the guidance mentions is not a variable of the page.
	if _, err := validateTemplateText(body); err != nil {
		return nil, "", nil, fmt.Errorf("body: %w", err)
	}
	if err := addVars(kb.TemplatePageBody(body)); err != nil {
		return nil, "", nil, fmt.Errorf("body: %w", err)
	}
	out := make([]string, 0, len(vars))
	for name := range vars {
		out = append(out, name)
	}
	sort.Strings(out)
	return fm, body, out, nil
}

// foldName folds a section name the way lint matches headings.
func foldName(s string) string { return lint.FoldHeading(s) }

// validateTemplateMeta checks the x-template.* keys of a template (D352):
// exactly the declared keys, of the right value kind, with no placeholder, and
// consistent with the template's own sections (an optional section and an
// alias's canonical must be sections; an alias is never the name of another
// section nor listed under two).
func validateTemplateMeta(fm *okf.Frontmatter, body string) error {
	info, _ := kb.ParseTemplate("template", "---\n"+fm.Serialize()+"\n---\n"+body)
	sections := map[string]bool{}
	for _, sec := range info.Sections {
		sections[foldName(sec)] = true
	}
	aliasOwner := map[string]string{}
	for _, key := range fm.Keys() {
		if !strings.HasPrefix(key, kb.TemplateMetaPrefix) {
			continue
		}
		value, _ := fm.Get(key)
		list, isList := value.([]string)
		str, isStr := value.(string)
		for _, text := range append([]string{key, str}, list...) {
			if strings.Contains(text, "{{") || strings.Contains(text, "}}") {
				return fmt.Errorf("template variables are not allowed in %s", key)
			}
		}
		needList := func() error {
			if !isList || len(list) == 0 {
				return fmt.Errorf("%s must be a non-empty list", key)
			}
			for _, item := range list {
				if strings.TrimSpace(item) == "" {
					return fmt.Errorf("%s must not contain empty entries", key)
				}
			}
			return nil
		}
		switch {
		case key == kb.TemplateMetaDescription:
			if !isStr || strings.TrimSpace(str) == "" {
				return fmt.Errorf("%s must be a non-empty string", key)
			}
		case key == kb.TemplateMetaRequiredFields || key == kb.TemplateMetaOptionalFields:
			if err := needList(); err != nil {
				return err
			}
		case key == kb.TemplateMetaOptionalSection:
			if err := needList(); err != nil {
				return err
			}
			for _, item := range list {
				if !sections[foldName(item)] {
					return fmt.Errorf("%s names %q, which is not an H2 section of the template", key, item)
				}
			}
		case key == kb.TemplateMetaOpenSections:
			if !isStr || (str != "true" && str != "false") {
				return fmt.Errorf("%s must be true or false", key)
			}
		case strings.HasPrefix(key, kb.TemplateMetaFieldValues):
			field := strings.TrimPrefix(key, kb.TemplateMetaFieldValues)
			if strings.TrimSpace(field) == "" || strings.Contains(field, ".") {
				return fmt.Errorf("%s: the field name must be non-empty and contain no '.'", key)
			}
			if err := needList(); err != nil {
				return err
			}
		case strings.HasPrefix(key, kb.TemplateMetaSectionAliases):
			canon := strings.TrimPrefix(key, kb.TemplateMetaSectionAliases)
			if !sections[foldName(canon)] {
				return fmt.Errorf("%s: %q is not an H2 section of the template", key, canon)
			}
			if err := needList(); err != nil {
				return err
			}
			for _, alias := range list {
				f := foldName(alias)
				if sections[f] {
					return fmt.Errorf("%s: alias %q is the name of a section of the template", key, alias)
				}
				if owner, dup := aliasOwner[f]; dup {
					return fmt.Errorf("%s: alias %q is already an alias of %q", key, alias, owner)
				}
				aliasOwner[f] = canon
			}
		default:
			return fmt.Errorf("unknown template metadata key %q (accepted: %s, %s, %s, %s<field>, %s, %s<section>, %s)",
				key, kb.TemplateMetaDescription, kb.TemplateMetaRequiredFields, kb.TemplateMetaOptionalFields,
				kb.TemplateMetaFieldValues, kb.TemplateMetaOptionalSection, kb.TemplateMetaSectionAliases, kb.TemplateMetaOpenSections)
		}
	}
	return nil
}

// validateTemplateFrontmatterRaw closes the permissive parser's raw-line gap:
// a placeholder in a line it preserves as a comment/raw entry could otherwise
// evade variable accounting. Block-list items remain valid only immediately
// after a `key:` line, matching ParseFrontmatter's supported YAML subset.
func validateTemplateFrontmatterRaw(raw string) error {
	listOpen := false
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			if strings.Contains(line, "{{") || strings.Contains(line, "}}") {
				return fmt.Errorf("template variables are not allowed in frontmatter comments")
			}
			listOpen = false
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			if listOpen {
				continue
			}
			if strings.Contains(line, "{{") || strings.Contains(line, "}}") {
				return fmt.Errorf("template placeholder in unrecognized frontmatter line %q", trimmed)
			}
			continue
		}
		colon := strings.Index(line, ":")
		if colon < 0 {
			if strings.Contains(line, "{{") || strings.Contains(line, "}}") {
				return fmt.Errorf("template placeholder in unrecognized frontmatter line %q", trimmed)
			}
			listOpen = false
			continue
		}
		listOpen = strings.TrimSpace(line[colon+1:]) == ""
	}
	return nil
}

// validateInstructionsRequires refuses a `requires` key in instructions.md's
// frontmatter by name: `requires` is for skill, agent and hook only, and an
// ignored key would look like a requirement that holds.
func validateInstructionsRequires(data []byte) error {
	fmRaw, _, hasFM := okf.SplitFrontmatter(string(data))
	if !hasFM {
		return nil
	}
	if fm, err := okf.ParseFrontmatter(fmRaw); err == nil {
		if _, ok := fm.Get(contract.RequiresKey); ok {
			return fmt.Errorf("instructions.md cannot declare %q: it applies to skills, agents and hooks only", contract.RequiresKey)
		}
	}
	return nil
}

// --- artifact_delete ---

func toolArtifactDelete(k *kb.KB) Tool {
	return Tool{
		Name: "artifact_delete",
		Description: "Deletes a KB-root artifact file (skills/<slug>/**, agents/<slug>.md, hooks/**, " +
			"mcp/<slug>.json, instructions.md, templates/<slug>.md, paths.yaml, glossary.yaml), and its now-empty containing artifact " +
			"directory for skills/hooks. if_match (sha256 of the current content, from " +
			"artifact_read/artifact_list) is required.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["path", "if_match"],
			"properties": {
				"path": {
					"type": "string",
					"description": "Path relative to the KB root"
				},
				"if_match": {
					"type": "string",
					"description": "Expected sha256 of the current content"
				}
			}
		}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var params struct {
				Path    string `json:"path"`
				IfMatch string `json:"if_match"`
			}
			if err := json.Unmarshal(args, &params); err != nil {
				return errorResult("invalid params: " + err.Error()), nil
			}
			info, err := classifyArtifactPath(params.Path)
			if err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}
			if params.IfMatch == "" {
				return errorResult(ifMatchRequiredMsg), nil
			}
			if err := rejectArtifactSymlinks(k.Root, params.Path); err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}

			abs, err := k.ResolveRootPath(params.Path)
			if err != nil {
				return errorResult(relPathErr(err, k.Root)), nil
			}

			existing, existingSize, readErr := contract.ReadFileCapped(abs)
			if existingSize > 0 {
				return errorResult(fmt.Sprintf("oversized: %s is %d bytes, over the %d bytes cap of an artifact file; it is not read, so it has no sha256 to match (remove it through git)", params.Path, existingSize, artifactMaxFileSize)), nil
			}
			if readErr != nil {
				if os.IsNotExist(readErr) {
					return errorResult(fmt.Sprintf("not_found: %s", params.Path)), nil
				}
				return errorResult(fmt.Sprintf("artifact_delete %q: %v", params.Path, readErr)), nil
			}
			if sha256Hex(existing) != params.IfMatch {
				return errorResult(fmt.Sprintf("stale_write: %s content-hash mismatch; current sha256 %s", params.Path, sha256Hex(existing))), nil
			}

			if err := os.Remove(abs); err != nil {
				return errorResult(fmt.Sprintf("artifact_delete %q: %v", params.Path, relPathErr(err, k.Root))), nil
			}

			// Clean up the now-empty containing directory, bounded to the
			// artifact's own directory (skills/<slug>, hooks/<name>) — never
			// touches the shared skills/, hooks/, agents/, mcp/ parents.
			if boundary := artifactDirBoundary(k.Root, info); boundary != "" {
				removeEmptyDirsUpTo(filepath.Dir(abs), boundary)
			}

			result := map[string]interface{}{"path": params.Path, "status": "deleted"}
			return jsonResult(result), nil
		},
	}
}

// artifactDirBoundary returns the artifact's own directory for kinds that
// group multiple files under one directory (skill, hook) — the upper bound
// removeEmptyDirsUpTo will clean up to (inclusive) if left empty by a delete.
// Single-file kinds (agent, mcp, instructions) return "": nothing to clean,
// their containing directory (agents/, mcp/, KB root) is shared.
func artifactDirBoundary(kbRoot string, info artifactPathInfo) string {
	switch info.Kind {
	case "skill":
		return filepath.Join(kbRoot, "skills", info.Name)
	case "hook":
		return filepath.Join(kbRoot, "hooks", info.Name)
	default:
		return ""
	}
}

// removeEmptyDirsUpTo removes leafDir and each empty parent up to and
// including boundary, stopping at the first non-empty directory. Best-effort:
// any error (permission, concurrent write) just stops the cleanup.
func removeEmptyDirsUpTo(leafDir, boundary string) {
	dir := leafDir
	for {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		if dir == boundary {
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}
