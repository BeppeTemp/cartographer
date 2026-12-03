package mcpserver

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The files a skill already holds and that a move or the kb_repair rename
// carries to a new name are existing files: no name can be chosen for them, so
// the remedy is not "choose another name". A control character has no artifact
// tool that reaches the file, so it goes with git; every other refused spelling
// is deleted or renamed with artifact_delete first (#2544).
func TestExistingArtifactFileRefusalRemedies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture holds a control-character file name, which a Windows file system cannot hold")
	}
	t.Parallel()
	const (
		gitRemedy    = "remove or rename it with git in the KB's repository (no artifact tool reaches it)"
		deleteRemedy = "delete or rename that file first (artifact_delete reaches it)"
	)
	cases := []struct{ file, remedy string }{
		{"a\x01b.md", gitRemedy},
		{"aux.md", deleteRemedy},
	}

	for _, c := range cases {
		t.Run("artifact_move/"+c.file, func(t *testing.T) {
			t.Parallel()
			f := newTransferFixture(t)
			amWriteBytes(t, f.a, "skills/okay/SKILL.md", []byte("---\nname: okay\ndescription: A skill.\n---\nx\n"), 0o644)
			amWriteBytes(t, f.a, "skills/okay/references/"+c.file, []byte("x\n"), 0o644)
			xferCommit(t, f.a)

			res := f.move(t, `{"target_kb":"kb-b","reason":"test","paths":["skills/okay"]}`)
			text := xferText(res)
			if !res.IsError || !strings.Contains(text, "path not allowed") || !strings.Contains(text, c.remedy) {
				t.Errorf("artifact_move: want a refusal with %q, got: %s", c.remedy, text)
			}
			if strings.Contains(text, "choose another name") {
				t.Errorf("artifact_move: an existing file was told to choose another name: %s", text)
			}
			if amExists(f.b, "skills/okay") {
				t.Error("the refused move reached the target")
			}
		})

		t.Run("kb_repair_rename/"+c.file, func(t *testing.T) {
			t.Parallel()
			k, s := repairKB(t, 0)
			writeKBSkill(t, k, "kb-create", legacySkillText)
			abs := filepath.Join(k.Root, "skills", "kb-create", "references", c.file)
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
			if !strings.Contains(fmt.Sprint(out), c.remedy) {
				t.Errorf("kb_repair rename: want a refusal with %q, got: %v", c.remedy, out)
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

// A path the caller asks to move holding a control character is named the same
// way every artifact tool names it: its segment, its code point and the git
// remedy, not the bare "has a control character" (#2544).
func TestArtifactMove_ControlCharacterInRequestedPath(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	amWriteBytes(t, f.a, "skills/query-rete/SKILL.md", []byte(amSkillMD), 0o644)
	xferCommit(t, f.a)

	res := f.move(t, `{"target_kb":"kb-b","reason":"test","paths":["skills/query-rete\nReason: forged"]}`)
	text := xferText(res)
	for _, want := range []string{
		"path not allowed",
		`the segment "query-rete\nReason: forged" holds the control character U+000A`,
		"remove or rename it with git in the KB's repository",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q missing from: %s", want, text)
		}
	}
	if amExists(f.b, "skills/query-rete") {
		t.Error("the refused move reached the target")
	}
}
