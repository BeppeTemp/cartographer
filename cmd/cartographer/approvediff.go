package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// printApprovalDiff says how the descriptor being approved differs from the
// last approved one (stands: that approval still covers it, so a body edit that
// the approval hash leaves out is not a change): unchanged, a diff of the changed lines, or that no version was recorded.
// Nothing is printed for a first approval. Every line goes through escapeControl.
func printApprovalDiff(w io.Writer, prev *clientconfig.MCPApproval, stands bool, content []byte, targets map[string]string) {
	if prev == nil {
		return
	}
	when := prev.ApprovedAt.Format("2006-01-02")
	// The approval also binds where each ${secret:} reference points (a ${keychain:} one is bound by the content hash); the
	// descriptor text can stay the same while a target moves (D2491).
	binding := contract.SecretBinding(targets)
	if stands {
		switch {
		case prev.SecretBinding == binding:
			fmt.Fprintf(w, "unchanged since approved on %s\n", when)
		case prev.SecretBinding == "":
			fmt.Fprintf(w, "descriptor unchanged since approved on %s, but that approval recorded no secret targets; approving binds the secret_target lines above\n", when)
		default:
			fmt.Fprintf(w, "descriptor unchanged since approved on %s, but the secret targets changed (see the secret_target lines above)\n", when)
		}
		return
	}
	if prev.Content == "" {
		fmt.Fprintln(w, "previous approval has no stored version")
		return
	}
	fmt.Fprintf(w, "changed since approved on %s:\n", when)
	for _, l := range lineDiff(prettyJSON([]byte(prev.Content)), prettyJSON(content)) {
		if !strings.HasPrefix(l, " ") {
			fmt.Fprintln(w, escapeControl(l))
		}
	}
	if prev.SecretBinding != binding {
		fmt.Fprintln(w, "the secret targets changed too (see the secret_target lines above)")
	}
}

// usableApprovedFiles is the stored list of an approval, or false when it is
// absent or any entry cannot be trusted as printed text: longer than an artifact
// may be, a path that is not a valid artifact file path, an unknown part, or a
// digest that is not 64 lowercase hex characters. A bad list is dropped whole,
// never truncated, so a diff never shows a partial truth.
func usableApprovedFiles(prev *clientconfig.MCPApproval) ([]clientconfig.ApprovedFile, bool) {
	if prev == nil || len(prev.Files) == 0 || len(prev.Files) > contract.ArtifactMaxFiles {
		return nil, false
	}
	for _, f := range prev.Files {
		if !contract.ValidArtifactFilePath(f.Path) {
			return nil, false
		}
		switch f.Part {
		case contract.ApprovalPartFile, contract.ApprovalPartFrontmatter:
		default:
			return nil, false
		}
		if _, ok := contract.ApprovalHashScheme("v:" + f.SHA256); !ok {
			return nil, false
		}
	}
	return prev.Files, true
}

// printApprovalFilesDiff names what changed since the last approval of a skill,
// agent or hook, from the stored list of digests and the items of the files in
// hand: changed, added and removed paths, an execute bit that flipped, a
// frontmatter that changed, and how many files did not. A previous approval with
// no usable list gets a note instead; a first approval prints nothing. The list
// only decides printed text, never what an approval authorizes.
func printApprovalFilesDiff(w io.Writer, prev *clientconfig.MCPApproval, items []contract.ApprovalItem) {
	if prev == nil || len(items) == 0 {
		return
	}
	old, ok := usableApprovedFiles(prev)
	if !ok {
		fmt.Fprintln(w, "previous approval has no stored file list")
		return
	}
	type key struct{ path, part string }
	was := map[key]clientconfig.ApprovedFile{}
	for _, f := range old {
		was[key{f.Path, f.Part}] = f
	}
	// A path on both sides under another part (a SKILL.md whose coverage
	// switched between frontmatter and whole file) is added and removed at
	// once: the part is named, else the two lines read as a contradiction.
	nowParts := map[string]bool{}
	for _, it := range items {
		nowParts[it.Path] = true
	}
	wasParts := map[string]bool{}
	for _, f := range old {
		wasParts[f.Path] = true
	}
	partName := func(path, part string) string {
		l := escapeControl(path)
		if !nowParts[path] || !wasParts[path] {
			return l
		}
		if part == contract.ApprovalPartFrontmatter {
			return l + " (frontmatter)"
		}
		return l + " (whole file)"
	}
	var lines []string
	unchanged := 0
	seen := map[key]bool{}
	for _, it := range items {
		k := key{it.Path, it.Part}
		seen[k] = true
		p, had := was[k]
		switch {
		case !had:
			lines = append(lines, fmt.Sprintf("  added    %s", partName(it.Path, it.Part)))
		case p.SHA256 != it.SHA256 || p.Exec != it.Exec:
			if p.SHA256 != it.SHA256 && it.Part == contract.ApprovalPartFrontmatter {
				lines = append(lines, fmt.Sprintf("  frontmatter  %s", escapeControl(it.Path)))
			} else if p.SHA256 != it.SHA256 {
				lines = append(lines, fmt.Sprintf("  changed  %s", escapeControl(it.Path)))
			}
			if p.Exec != it.Exec {
				lines = append(lines, fmt.Sprintf("  exec bit %s: %s -> %s", escapeControl(it.Path), yesNo(p.Exec), yesNo(it.Exec)))
			}
		default:
			unchanged++
		}
	}
	for _, f := range old {
		if !seen[key{f.Path, f.Part}] {
			lines = append(lines, fmt.Sprintf("  removed  %s", partName(f.Path, f.Part)))
		}
	}
	if len(lines) > 0 {
		fmt.Fprintln(w, "changed since your approval:")
		for _, l := range lines {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintf(w, "unchanged: %d file(s)\n", unchanged)
}

// prettyJSON indents a descriptor so the diff is per field; text that is not
// JSON is compared as it is.
func prettyJSON(b []byte) []string {
	var out bytes.Buffer
	if json.Indent(&out, bytes.TrimSpace(b), "", "  ") != nil {
		out.Reset()
		out.Write(bytes.TrimSpace(b))
	}
	return strings.Split(out.String(), "\n")
}

// lineDiff is a unified-style diff by longest common subsequence: " " kept,
// "-" removed, "+" added. Descriptors are tiny, so the quadratic table is fine.
func lineDiff(a, b []string) []string {
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, "  "+a[i])
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	for ; i < len(a); i++ {
		out = append(out, "- "+a[i])
	}
	for ; j < len(b); j++ {
		out = append(out, "+ "+b[j])
	}
	return out
}

// printPlaceholderDiff says how the resolved placeholders being approved differ
// from the ones the last approval bound: nothing is printed for a first approval
// or for an artifact that cites none and never did. Every line goes through
// escapeControl.
func printPlaceholderDiff(w io.Writer, prev *clientconfig.MCPApproval, entries map[string]string) {
	if prev == nil {
		return
	}
	binding := contract.PlaceholderBinding(entries)
	when := prev.ApprovedAt.Format("2006-01-02")
	switch {
	case prev.PathBinding == binding:
		if binding != "" {
			fmt.Fprintf(w, "resolved paths unchanged since approved on %s\n", when)
		}
	case prev.PathBinding == "":
		fmt.Fprintf(w, "the approval of %s recorded no resolved paths; approving binds the placeholder lines above\n", when)
	default:
		fmt.Fprintf(w, "resolved paths changed since approved on %s:\n", when)
		for _, l := range contract.PlaceholderChanges(prev.PathTargets, entries) {
			fmt.Fprintf(w, "  %s\n", escapeControl(l))
		}
	}
}
