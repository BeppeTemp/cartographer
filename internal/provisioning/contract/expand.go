package contract

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// HashArtifactFiles uses a versioned, domain-separated length-prefixed
// encoding of path, effective executable mode and raw bytes. It records
// ManagedFile.MaterializedHash on the actually-written (placeholder-expanded)
// bytes; ContentHash stays the manifest's, the one ComputeDiff compares. When
// expansion is a no-op the two are equal (D75 WP3).
func HashArtifactFiles(files []ArtifactFile) string {
	sorted := append([]ArtifactFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	h := sha256.New()
	h.Write([]byte("cartographer:artifact-content:v1\x00"))
	for _, f := range sorted {
		writeHashField(h, []byte(f.Path))
		if f.Executable {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		writeHashField(h, f.Content)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func writeHashField(h interface{ Write([]byte) (int, error) }, data []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(data)))
	h.Write(length[:])
	h.Write(data)
}

// ApprovalItem is one thing an approval covers: a whole file, the frontmatter
// region of a Markdown file, or an MCP descriptor's parsed form. The approval
// hash is a pure function of the item list, so the per-file manifest a later
// change stores is exactly this list (digests only, never content).
type ApprovalItem struct {
	Path   string
	Part   string // ApprovalPartFile, ApprovalPartFrontmatter or ApprovalPartDescriptor
	Exec   bool
	SHA256 string
}

// The parts of an ApprovalItem.
const (
	ApprovalPartFile        = "file"
	ApprovalPartFrontmatter = "frontmatter"
	ApprovalPartDescriptor  = "descriptor"
)

// ApprovalSchemeCurrent is the scheme ApprovalHashFiles writes. A rule change
// adds a scheme to approvalSchemes and keeps the old computation, so an older
// stored approval still stands and migrates lazily (no prompt burst).
const ApprovalSchemeCurrent = "v1"

// approvalSchemes holds the computation of every released scheme: kind and
// files to the item list the scheme hashes. A test may add a scheme to it.
var approvalSchemes = map[string]func(kind string, files []ArtifactFile) []ApprovalItem{
	"v1": approvalItemsV1,
}

// dynamicCommandToken is the dynamic-command syntax of Claude Code: a "!"
// immediately followed by a backtick. A client runs it before the model reads
// the body, so a SKILL.md holding it anywhere (code fences included) is covered
// whole. The multi-line form, a run of 3 or more backticks or tildes followed
// by optional spaces or tabs and a "!", is covered the same way, wherever it
// stands in the file (list item, blockquote, mid-line, after a lone CR): the
// client's own pattern has no line-start anchor, so neither does this one.
// Failing safe costs a prompt, failing open installs a command unasked.
var dynamicCommandToken = regexp.MustCompile("!`|`{3,}[ \\t]*!|~{3,}[ \\t]*!")

// ApprovalItems returns what an approval of the artifact covers, under the
// current scheme: every non-Markdown file (path, bytes, exec bit), the
// frontmatter region of a skill's SKILL.md and of an agent's file, every file of
// a hook, and for an MCP descriptor its parsed form without the cosmetic
// requires label. nil for any other kind.
func ApprovalItems(kind string, files []ArtifactFile) []ApprovalItem {
	return approvalItemsV1(kind, files)
}

// ApprovalHashFiles is the approval hash of the artifact under the current
// scheme, "v1:<hex>", or "" when the item list is empty or the kind has none.
func ApprovalHashFiles(kind string, files []ArtifactFile) string {
	h, _ := ApprovalHashFilesAs(ApprovalSchemeCurrent, kind, files)
	return h
}

// ApprovalHashFilesAs computes the approval hash under a released scheme,
// "<scheme>:<hex>"; false for an unknown scheme. "" with true when the item
// list is empty: an empty list never yields a constant shared by artifacts.
func ApprovalHashFilesAs(scheme, kind string, files []ArtifactFile) (string, bool) {
	fn, ok := approvalSchemes[scheme]
	if !ok {
		return "", false
	}
	return approvalHashItems(scheme, fn(kind, files)), true
}

// ApprovalHashScheme returns the scheme of a well-formed approval hash,
// "<scheme>:<64 lowercase hex>", and false for any other string (empty, short,
// upper-case, non-hex): such a value authorizes nothing by itself.
func ApprovalHashScheme(h string) (string, bool) {
	scheme, hex, ok := strings.Cut(h, ":")
	if !ok || scheme == "" || len(hex) != 64 {
		return "", false
	}
	for _, c := range hex {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return scheme, true
}

func approvalHashItems(scheme string, items []ApprovalItem) string {
	if len(items) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte("cartographer:artifact-approval:" + scheme + "\x00"))
	for _, it := range items {
		writeHashField(h, []byte(it.Path))
		if it.Exec {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		writeHashField(h, []byte(it.Part))
		writeHashField(h, []byte(it.SHA256))
	}
	return scheme + ":" + fmt.Sprintf("%x", h.Sum(nil))
}

func approvalItemsV1(kind string, files []ArtifactFile) []ApprovalItem {
	var items []ApprovalItem
	for _, f := range files {
		switch kind {
		case "skill":
			isSkillMD := strings.EqualFold(path.Clean(filepath.ToSlash(f.Path)), "SKILL.md")
			switch {
			case isSkillMD && !f.Executable:
				items = append(items, markdownApprovalItem(f))
			case isMarkdownName(f.Path) && !f.Executable && !strings.EqualFold(path.Base(filepath.ToSlash(f.Path)), "SKILL.md"):
				// Non-executable Markdown is documentation: a README edit is free.
				// A nested sub/SKILL.md is not: a client may load it as a skill, so
				// it is covered whole like any other file.
			default:
				items = append(items, fileApprovalItem(f))
			}
		case "agent":
			if f.Executable {
				items = append(items, fileApprovalItem(f))
			} else if it, ok := markdownItemOrNone(f); ok {
				items = append(items, it)
			}
		case "hook":
			// hook.json's command is free text (`sh ./check.md`): every file runs.
			items = append(items, fileApprovalItem(f))
		case "mcp":
			name := strings.TrimSuffix(path.Base(filepath.ToSlash(f.Path)), ".json")
			items = append(items, ApprovalItem{Path: f.Path, Part: ApprovalPartDescriptor, Exec: f.Executable,
				SHA256: MCPApprovalHash(name, f.Content)})
		default:
			return nil
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Path != items[j].Path {
			return items[i].Path < items[j].Path
		}
		return items[i].Part < items[j].Part
	})
	return items
}

func isMarkdownName(p string) bool {
	switch strings.ToLower(path.Ext(filepath.ToSlash(p))) {
	case ".md", ".markdown":
		return true
	}
	return false
}

func sha256Hex(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func fileApprovalItem(f ArtifactFile) ApprovalItem {
	sum := sha256Hex(f.Content)
	if f.Oversized > 0 {
		// The bytes were never read: the size stands for them.
		sum = sha256Hex([]byte(fmt.Sprintf("oversized:%d", f.Oversized)))
	}
	return ApprovalItem{Path: f.Path, Part: ApprovalPartFile, Exec: f.Executable, SHA256: sum}
}

// markdownApprovalItem is the item of a non-executable SKILL.md. A skill's file
// always yields one (an empty frontmatter item when it has no block), so the
// artifact has a non-empty list.
func markdownApprovalItem(f ArtifactFile) ApprovalItem {
	region, ok := FrontmatterApprovalRegion(f.Content)
	if !ok || dynamicCommandToken.Match(f.Content) {
		return fileApprovalItem(f)
	}
	return ApprovalItem{Path: f.Path, Part: ApprovalPartFrontmatter, SHA256: sha256Hex(region)}
}

// markdownItemOrNone is the agent form: an agent file with no block at all has
// nothing to approve beyond its other files.
func markdownItemOrNone(f ArtifactFile) (ApprovalItem, bool) {
	region, ok := FrontmatterApprovalRegion(f.Content)
	if !ok {
		return fileApprovalItem(f), true
	}
	if len(region) == 0 {
		return ApprovalItem{}, false
	}
	return ApprovalItem{Path: f.Path, Part: ApprovalPartFrontmatter, SHA256: sha256Hex(region)}, true
}
