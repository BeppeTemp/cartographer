package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		"skills/a/references/ref:x.md",
		"skills/a/SKILL.md::$DATA",
		"skills/a/c:/x.md",
		"hooks/h:x/hook.json",
		"skills/a/references/a\x01b.md",
		"skills/a/references/a\x1fb.md",
		"skills/a/references/a\x7fb.md",
		"skills/a/references/a\u0085b.md",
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
	// Characters Windows forbids in a file name (#2530): refused by the server on
	// every OS; the client does not check them, as a file already written
	// elsewhere must keep syncing.
	for _, c := range []string{"<", ">", "|", `"`, "*", "?", `\`, "\x01", "\x1f", "\x7f", "\u0085"} {
		p := "skills/a/references/a" + c + "b.md"
		if seg, _ := nonPortableSegment(p); seg != "a"+c+"b.md" {
			t.Errorf("nonPortableSegment(%q) = %q, want the segment refused", p, seg)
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
// not remove it, and every later write of the KB failed (#2498); a colon made
// NTFS write an empty file and the content in a stream, and git committed the
// empty file (#2499).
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
		{"skills/c/references/ref:x.md", "x\n", "ref:x.md", "skills/c"},
		{"skills/d/SKILL.md:x", "---\nname: d\ndescription: A skill.\n---\nbody\n", "SKILL.md:x", "skills/d"},
		{"skills/e/references/a<b.md", "x\n", "a<b.md", "skills/e"},
		{"skills/f/references/a?b.md", "x\n", "a?b.md", "skills/f"},
		{"skills/g/references/a*b.md", "x\n", "a*b.md", "skills/g"},
		{"skills/h/references/a|b.md", "x\n", "a|b.md", "skills/h"},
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
	// The root in the form the product measures (D214, windowsFinalPath).
	if long, err := filepath.EvalSymlinks(root); err == nil {
		root = long
	}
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
	if long, _ := filepath.EvalSymlinks(k.Root); len(long) > 170 {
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

// artifact_move refuses a destination path Windows cannot hold, the files of a
// moved skill included, and leaves both KBs as they were (#2498).
func TestArtifactMove_NonPortableDestinationIsRefused(t *testing.T) {
	// D214: the fixture is a KB written on another OS; Windows cannot hold a
	// device-name file, so git there fails on the setup itself, before the move.
	if runtime.GOOS == "windows" {
		t.Skip("the source KB holds device names (con, nul, aux), which a Windows file system cannot hold: the case runs on the other OSes")
	}
	t.Parallel()
	f := newTransferFixture(t)
	amWriteBytes(t, f.a, "skills/con/SKILL.md", []byte("---\nname: con\ndescription: A skill.\n---\nx\n"), 0o644)
	amWriteBytes(t, f.a, "skills/okay/SKILL.md", []byte("---\nname: okay\ndescription: A skill.\n---\nx\n"), 0o644)
	amWriteBytes(t, f.a, "skills/okay/references/aux.md", []byte("x\n"), 0o644)
	amWriteBytes(t, f.a, "agents/nul.md", []byte("---\nname: nul\ndescription: An agent.\n---\nx\n"), 0o644)
	xferCommit(t, f.a)
	headA, headB := xferHead(t, f.a), xferHead(t, f.b)

	amWriteBytes(t, f.a, "skills/ctl/SKILL.md", []byte("---\nname: ctl\ndescription: A skill.\n---\nx\n"), 0o644)
	amWriteBytes(t, f.a, "skills/ctl/references/a\x01b.md", []byte("x\n"), 0o644)
	xferCommit(t, f.a)
	headA, headB = xferHead(t, f.a), xferHead(t, f.b)

	for _, c := range []struct{ path, seg, remedy string }{
		{"skills/con", "con", "delete or rename that file first"},
		{"skills/okay", "aux.md", "delete or rename that file first (artifact_delete reaches it)"},
		{"agents/nul.md", "nul.md", "delete or rename that file first"},
		{"skills/ctl", `a\x01b.md`, "remove or rename it with git in the KB's repository (no artifact tool reaches it)"},
		// A control character in the requested path: the refusal of every tool.
		{`skills/q\u0001r`, `q\x01r`, "with git in the KB's repository"},
	} {
		res := f.move(t, `{"target_kb":"kb-b","reason":"test","paths":["`+c.path+`"]}`)
		text := xferText(res)
		if !res.IsError || !strings.Contains(text, "path not allowed") || !strings.Contains(text, `"`+c.seg+`"`) || !strings.Contains(text, c.remedy) || strings.Contains(text, "choose another name") {
			t.Errorf("artifact_move %s: isError=%v, want a refusal naming %q with %q: %s", c.path, res.IsError, c.seg, c.remedy, text)
		}
		if amExists(f.b, c.path) {
			t.Errorf("artifact_move %s reached the target", c.path)
		}
	}
	if xferHead(t, f.a) != headA || xferHead(t, f.b) != headB {
		t.Error("a refused move committed something")
	}
}

// On a Windows server artifact_move also refuses a destination file whose full
// path is past what git reads without core.longpaths.
func TestArtifactMove_PastWindowsMaxPathIsRefused(t *testing.T) {
	// D214: both KBs sit in roots of the same length, so a source file long
	// enough to cross the limit in kb-b is past it in kb-a too, where git on a
	// real Windows host cannot commit it and the move fails for another reason.
	// Elsewhere hostIsWindows is forced and the long source commits fine.
	if runtime.GOOS == "windows" {
		t.Skip("the long source file cannot be committed by git on Windows without core.longpaths: the case runs on the other OSes with the Windows limit forced")
	}
	withWindowsHost(t)
	f := newTransferFixture(t)
	if len(f.b.Root) > 150 {
		t.Skipf("the temporary directory is too deep for this test (%d characters)", len(f.b.Root))
	}
	amWriteBytes(t, f.a, "skills/lg/SKILL.md", []byte("---\nname: lg\ndescription: A skill.\n---\nx\n"), 0o644)
	long := strings.Repeat("d", 40)
	rel := "references/" + long + "/" + long + "/" + long + "/" + long + "/" + long + "/" + long + "/f.md"
	amWriteBytes(t, f.a, "skills/lg/"+rel, []byte("x\n"), 0o644)
	xferCommit(t, f.a)
	res := f.move(t, `{"target_kb":"kb-b","reason":"test","paths":["skills/lg"]}`)
	if text := xferText(res); !res.IsError || !strings.Contains(text, "path not allowed") || !strings.Contains(text, "Windows server") {
		t.Errorf("isError=%v, want a refusal for the long path: %s", res.IsError, text)
	}
	if amExists(f.b, "skills/lg") {
		t.Error("the refused move reached the target")
	}
}

// The kb_repair skill rename refuses a file name inside the skill that Windows
// cannot hold, and leaves the skill where it was (#2498).
func TestRepairLegacySkillName_NonPortableFileIsRefused(t *testing.T) {
	// D214: as above, the skill holds references/aux.md or a backslash file, names
	// Windows cannot hold (a backslash is a path separator there).
	if runtime.GOOS == "windows" {
		t.Skip("the skill holds a device-name or backslash file, which a Windows file system cannot hold: the case runs on the other OSes")
	}
	for _, name := range []string{"aux.md", `a\b.md`, "a\x01b.md"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, s := repairKB(t, 0)
			writeKBSkill(t, k, "kb-create", legacySkillText)
			abs := filepath.Join(k.Root, "skills", "kb-create", "references", name)
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := k.CommitOpAs("test: reference", "", ""); err != nil {
				t.Fatal(err)
			}
			before := commitCount(t, k)
			out := repairApply(t, s, "legacy_skill_name")
			if out["applied"].(float64) != 0 || commitCount(t, k) != before {
				t.Fatalf("the rename must not apply: %v", out)
			}
			remedy := "delete or rename that file first"
			if name == "a\x01b.md" {
				remedy = "with git in the KB's repository"
			}
			if got := fmt.Sprint(out); !strings.Contains(got, remedy) || strings.Contains(got, "choose another name") {
				t.Errorf("the refusal has not the remedy %q: %v", remedy, out)
			}
			if _, err := os.Stat(abs); err != nil {
				t.Errorf("the skill was touched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(k.Root, "skills", "cartographer-kb-create")); !os.IsNotExist(err) {
				t.Errorf("the new directory exists: %v", err)
			}
		})
	}
}

// A backslash is refused in an artifact_write path and in an artifact_move
// destination, naming the segment and why (#2539); a control character is
// named with its code point and the git remedy on every artifact tool, and a
// file that holds one already in the git is still refused by read and delete.
func artifactCall(t *testing.T, s *Server, tool string, args map[string]any) string {
	t.Helper()
	b, _ := json.Marshal(args)
	res := s.callTool(authLocalContext(), tool, b)
	if !res.IsError {
		t.Errorf("%s %v: accepted", tool, args)
	}
	return xferText(res)
}

// A write refused before the disk needs no file: it runs on every OS.
func TestArtifactWrite_BackslashIsRefused(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	text := artifactCall(t, f.srvA, "artifact_write", map[string]any{"path": `skills/a/references/a\b.md`, "content": "x\n"})
	if !strings.Contains(text, "path not allowed") {
		t.Errorf("artifact_write backslash: %s", text)
	}
	// Windows reads the backslash as a separator and refuses the non-canonical path first.
	if runtime.GOOS != "windows" && !strings.Contains(text, `the segment "a\\b.md" holds the character "\", which Windows reads as a path separator`) {
		t.Errorf("artifact_write backslash: %s", text)
	}
	if _, err := os.Lstat(filepath.Join(f.a.Root, "skills", "a")); !os.IsNotExist(err) {
		t.Errorf("the refused write reached the disk: %v", err)
	}
}

// The control-character remedy depends on the operation: a path to create is
// renamed, a file already in the git is removed or renamed with git.
func TestArtifactBackslashAndControlCharacterMessages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture holds a control-character file name, which a Windows file system cannot hold")
	}
	t.Parallel()
	f := newTransferFixture(t)
	call := func(tool string, args map[string]any) string { return artifactCall(t, f.srvA, tool, args) }

	// The destination of artifact_move: a file name holding a backslash, valid
	// on this OS, is committed in the source and refused for the target.
	amWriteBytes(t, f.a, "skills/bs/SKILL.md", []byte("---\nname: bs\ndescription: A skill.\n---\nx\n"), 0o644)
	amWriteBytes(t, f.a, `skills/bs/references/a\b.md`, []byte("x\n"), 0o644)
	xferCommit(t, f.a)
	if text := call("artifact_move", map[string]any{"target_kb": "kb-b", "reason": "test", "paths": []string{"skills/bs"}}); !strings.Contains(text, "path not allowed") || !strings.Contains(text, `"a\\b.md"`) || !strings.Contains(text, "path separator") {
		t.Errorf("artifact_move backslash: %s", text)
	}

	// A control character: named, with the remedy, on every tool.
	cc := "skills/a/references/a\x01b.md"
	base := []string{"path not allowed", `the segment "a\x01b.md" holds the control character U+0001`}
	check := func(tool, text, remedy string) {
		for _, w := range append(base, remedy) {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q missing from: %s", tool, w, text)
			}
		}
	}
	const gitRemedy, nameRemedy = "with git in the KB's repository", "choose another name"
	check("artifact_write", call("artifact_write", map[string]any{"path": cc, "content": "x\n"}), nameRemedy)
	// A file already in the git (written on another OS) is refused too.
	amWriteBytes(t, f.a, cc, []byte("x\n"), 0o644)
	xferCommit(t, f.a)
	check("artifact_read", call("artifact_read", map[string]any{"path": cc}), gitRemedy)
	check("artifact_delete", call("artifact_delete", map[string]any{"path": cc}), gitRemedy)
}

// The backslash is named, never turned into a nested path, whatever the OS
// cleans it to (#2544): clean is what Windows' filepath.Clean gives.
func TestNonCanonicalPathError_NamesTheBackslash(t *testing.T) {
	t.Parallel()
	err := nonCanonicalPathError(`skills/x/a\b.md`, "skills/x/a/b.md", true)
	for _, w := range []string{"path not allowed", `the segment "a\\b.md"`, "path separator", "choose another name"} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("%q missing from: %v", w, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "use ") {
		t.Errorf("a nested path is proposed: %v", err)
	}
	// Not a new path (read, delete, a move's source): on a Windows server the
	// same guard refuses the delete, so only git reaches the file.
	err = nonCanonicalPathError(`skills/x/a\b.md`, "skills/x/a/b.md", false)
	if err == nil || !strings.Contains(err.Error(), "with git in the KB's repository (no artifact tool reaches it on this server)") || strings.Contains(err.Error(), "artifact_delete") {
		t.Errorf("newPath false: %v", err)
	}
	if err := nonCanonicalPathError("skills//x", "skills/x", true); err == nil || !strings.Contains(err.Error(), `use "skills/x"`) {
		t.Errorf("a plain non-canonical path lost its message: %v", err)
	}
}
