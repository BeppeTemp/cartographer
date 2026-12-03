package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// The server refuses exactly the spellings a client refuses in a path it is
// sent (contract.ValidArtifactFilePath), so a write it accepts is one every
// client can install (#2498).
func TestNonPortableSegment_AgreesWithTheClient(t *testing.T) {
	t.Parallel()
	refused := []string{
		"skills/con/SKILL.md",
		"skills/a/references/aux.md",
		"skills/a/references/nul.txt",
		"skills/a/references/NUL.tar.gz",
		"skills/a/com1/x.md",
		"skills/a/LPT9",
		"skills/a/conin$",
		"agents/prn.md",
		"mcp/aux.json",
		"templates/con.md",
		"hooks/h/run.sh.",
		"hooks/h/run.sh ",
		"skills/a/dir./x.md",
		"skills/a/dir /x.md",
	}
	allowed := []string{
		"skills/a/SKILL.md",
		"skills/console/SKILL.md",
		"skills/a/references/auxiliary.md",
		"skills/a/references/com10.md",
		"skills/a/references/com.md",
		"skills/a/references/nul-check.md",
		"skills/a/references/x.y.md",
		"hooks/h/hook.json",
		"agents/a.md",
	}
	for _, p := range refused {
		if seg, _ := nonPortableSegment(p); seg == "" {
			t.Errorf("nonPortableSegment(%q) accepts it", p)
		}
		if contract.ValidArtifactFilePath(p) {
			t.Errorf("%q: the client accepts what the server refuses", p)
		}
	}
	for _, p := range allowed {
		if seg, why := nonPortableSegment(p); seg != "" {
			t.Errorf("nonPortableSegment(%q) refuses %q: %s", p, seg, why)
		}
		if !contract.ValidArtifactFilePath(p) {
			t.Errorf("%q: the client refuses what the server accepts", p)
		}
	}
}

// writeArtifact calls artifact_write with a new file and returns its result.
func writeArtifact(t *testing.T, s *Server, path, content string) ToolResult {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"path": path, "content": content})
	return s.callTool(authLocalContext(), "artifact_write", b)
}

// assertWritable proves the KB is not left blocked: a later write lands and is
// committed, and the tree is clean after it.
func assertWritable(t *testing.T, k *kb.KB, s *Server, path string) {
	t.Helper()
	if res := writeArtifact(t, s, path, "after\n"); res.IsError {
		t.Fatalf("a later write is refused: %s", xferText(res))
	}
	out, err := exec.Command("git", "-C", k.Root, "ls-files", "--", path).Output()
	if err != nil || strings.TrimSpace(string(out)) != path {
		t.Errorf("%s is not committed after its write: %q %v", path, out, err)
	}
	xferClean(t, k)
}

// A name Windows cannot hold is refused before anything reaches the disk, on
// every OS: on a Windows server git could not add the file, the rollback could
// not remove it, and every later write of the KB failed (#2498).
func TestArtifactWrite_NonPortableNameIsRefusedBeforeTheDisk(t *testing.T) {
	t.Parallel()
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})

	cases := []struct{ path, content, seg, firstNew string }{
		{"skills/con/SKILL.md", "---\nname: con\ndescription: A skill.\n---\nbody\n", "con", "skills/con"},
		{"skills/a/references/aux.md", "x\n", "aux.md", "skills/a"},
		{"skills/b/references/nul.txt", "x\n", "nul.txt", "skills/b"},
		{"agents/com1.md", "x\n", "com1.md", "agents/com1.md"},
		{"hooks/h/run.sh.", "x\n", "run.sh.", "hooks/h"},
	}
	for _, c := range cases {
		res := writeArtifact(t, s, c.path, c.content)
		text := xferText(res)
		if !res.IsError || !strings.Contains(text, "path not allowed") || !strings.Contains(text, `"`+c.seg+`"`) {
			t.Errorf("artifact_write %q: isError=%v, want a refusal naming %q: %s", c.path, res.IsError, c.seg, text)
		}
		if _, err := os.Lstat(filepath.Join(k.Root, filepath.FromSlash(c.firstNew))); !os.IsNotExist(err) {
			t.Errorf("artifact_write %q left %s on disk (%v)", c.path, c.firstNew, err)
		}
		xferClean(t, k)
	}
	assertWritable(t, k, s, "skills/a/references/after.md")
}

// withWindowsHost makes artifact_write apply the Windows path limit on any OS.
// Not parallel: it sets a package variable, and no parallel test runs while a
// sequential one does.
func withWindowsHost(t *testing.T) {
	t.Helper()
	prev := hostIsWindows
	hostIsWindows = true
	t.Cleanup(func() { hostIsWindows = prev })
}

// longArtifactPath returns a path under skills/<skill>/ whose full path under
// root has a directory of dirLen and comes to fileLen in all (UTF-16 units, all
// ASCII here).
func longArtifactPath(t *testing.T, root, skill string, dirLen, fileLen int) string {
	t.Helper()
	sep := len(string(filepath.Separator))
	rel := "skills/" + skill + "/references"
	if dirLen-(len(root)+sep+len(rel)) == 1 {
		rel += "s" // one character short of a segment: lengthen this one
	}
	for rem := dirLen - (len(root) + sep + len(rel)); rem > 0; rem = dirLen - (len(root) + sep + len(rel)) {
		n := rem - 1
		if n > 40 {
			n = 40
			if rem-41 == 1 {
				n = 39
			}
		}
		rel += "/" + strings.Repeat("d", n)
	}
	if got := len(root) + sep + len(rel); got != dirLen {
		t.Fatalf("directory length %d, want %d (root %d)", got, dirLen, len(root))
	}
	name := fileLen - dirLen - sep - len(".md")
	if name < 1 {
		t.Fatalf("file length %d leaves no room for a name", fileLen)
	}
	rel += "/" + strings.Repeat("f", name) + ".md"
	if got := len(root) + sep + len(rel); got != fileLen {
		t.Fatalf("file length %d, want %d", got, fileLen)
	}
	return rel
}

// On a Windows server, a path git cannot read without core.longpaths (a file at
// MAX_PATH, a directory at 248) is refused before anything reaches the disk;
// one character less is written and committed, and so is the long path once
// the KB's git reads long paths (#2498).
func TestArtifactWrite_PastWindowsMaxPathIsRefused(t *testing.T) {
	withWindowsHost(t)
	k, _ := setupGitKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	if len(k.Root) > 170 {
		t.Skipf("the temporary directory is too deep for this test (%d characters)", len(k.Root))
	}

	cases := []struct {
		name            string
		dirLen, fileLen int
		limit           string
	}{
		{"file at MAX_PATH", 200, windowsMaxPath, "of its file, the KB's location included, is 260 characters, past the 259"},
		{"directory at 248", windowsMaxDirPath, windowsMaxDirPath + 20, "of its folder, the KB's location included, is 248 characters, past the 247"},
	}
	for i, c := range cases {
		path := longArtifactPath(t, k.Root, "long-"+string(rune('a'+i)), c.dirLen, c.fileLen)
		res := writeArtifact(t, s, path, "x\n")
		if text := xferText(res); !res.IsError || !strings.Contains(text, "path not allowed") || !strings.Contains(text, c.limit) {
			t.Errorf("%s: isError=%v, want a refusal %q: %s", c.name, res.IsError, c.limit, text)
		}
		if _, err := os.Lstat(filepath.Join(k.Root, "skills", "long-"+string(rune('a'+i)))); !os.IsNotExist(err) {
			t.Errorf("%s: the refused write left its skill directory on disk (%v)", c.name, err)
		}
		xferClean(t, k)
	}

	// One character under each limit is written and committed.
	assertWritable(t, k, s, longArtifactPath(t, k.Root, "long-c", 200, windowsMaxPath-1))
	assertWritable(t, k, s, longArtifactPath(t, k.Root, "long-d", windowsMaxDirPath-1, windowsMaxPath-1))

	// A git that reads long paths takes them.
	gitIn(t, k.Root, "config", "core.longpaths", "true")
	assertWritable(t, k, s, longArtifactPath(t, k.Root, "long-e", windowsMaxDirPath, windowsMaxPath+20))
}

// Windows counts a path in UTF-16 units, not in bytes.
func TestUTF16Len(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]int{"": 0, "abc": 3, "é": 1, "日本": 2, "\U0001D11E": 2} {
		if got := utf16Len(s); got != want {
			t.Errorf("utf16Len(%q) = %d, want %d", s, got, want)
		}
	}
}
