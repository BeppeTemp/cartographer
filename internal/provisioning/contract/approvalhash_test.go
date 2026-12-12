package contract

import (
	"reflect"
	"strings"
	"testing"
)

func skillFiles(skillMD string, extra ...ArtifactFile) []ArtifactFile {
	return append([]ArtifactFile{{Path: "SKILL.md", Content: []byte(skillMD)}}, extra...)
}

const plainSkill = "---\nname: demo\ndescription: Use when testing.\n---\nBody text\n"

func skillHash(files []ArtifactFile) string { return ApprovalHashFiles("skill", files) }

// AC-approval-scope-1
func TestApprovalHash_SkillScope(t *testing.T) {
	script := ArtifactFile{Path: "scripts/run.sh", Content: []byte("echo hi\n"), Executable: true}
	base := skillFiles(plainSkill, script)
	h := skillHash(base)
	if !strings.HasPrefix(h, "v1:") || len(h) != 3+64 {
		t.Fatalf("hash shape: %q", h)
	}
	equal := map[string][]ArtifactFile{
		"README":            skillFiles(plainSkill, script, ArtifactFile{Path: "README.md", Content: []byte("x")}),
		"README edited":     skillFiles(plainSkill, script, ArtifactFile{Path: "README.md", Content: []byte("y")}),
		"notes.markdown":    skillFiles(plainSkill, script, ArtifactFile{Path: "notes.markdown", Content: []byte("y")}),
		"README.MD":         skillFiles(plainSkill, script, ArtifactFile{Path: "README.MD", Content: []byte("z")}),
		"body edit":         skillFiles(strings.Replace(plainSkill, "Body text", "Other body", 1), script),
		"file order":        {script, {Path: "SKILL.md", Content: []byte(plainSkill)}},
		"body with ---":     skillFiles(plainSkill+"---\nmore: x\n---\n", script),
		"body crlf variant": skillFiles(strings.Replace(plainSkill, "Body text\n", "Body text\r\nline\r\n", 1), script),
	}
	for name, f := range equal {
		if got := skillHash(f); got != h {
			t.Errorf("%s changed the hash", name)
		}
	}
	differ := map[string][]ArtifactFile{
		"script bytes":    skillFiles(plainSkill, ArtifactFile{Path: "scripts/run.sh", Content: []byte("echo bye\n"), Executable: true}),
		"exec bit":        skillFiles(plainSkill, ArtifactFile{Path: "scripts/run.sh", Content: []byte("echo hi\n")}),
		"new file":        skillFiles(plainSkill, script, ArtifactFile{Path: "x.json", Content: []byte("{}")}),
		"renamed":         skillFiles(plainSkill, ArtifactFile{Path: "scripts/go.sh", Content: []byte("echo hi\n"), Executable: true}),
		"frontmatter key": skillFiles(strings.Replace(plainSkill, "Use when testing.", "Use when other.", 1), script),
		"exec md":         skillFiles(plainSkill, script, ArtifactFile{Path: "X.md", Content: []byte("a"), Executable: true}),
	}
	for name, f := range differ {
		if got := skillHash(f); got == h {
			t.Errorf("%s did not change the hash", name)
		}
	}
	x1 := skillFiles(plainSkill, script, ArtifactFile{Path: "X.md", Content: []byte("a"), Executable: true})
	x2 := skillFiles(plainSkill, script, ArtifactFile{Path: "X.md", Content: []byte("b"), Executable: true})
	if skillHash(x1) == skillHash(x2) {
		t.Error("an exec-bit Markdown file is not covered whole")
	}
	if skillHash(base) == skillHash(skillFiles(plainSkill, script, ArtifactFile{Path: "x.md.sh", Content: []byte("a")})) {
		t.Error("x.md.sh was skipped as Markdown")
	}
	// A nested sub/SKILL.md is covered whole, not as a README.
	n1 := ArtifactFile{Path: "sub/SKILL.md", Content: []byte("---\nhooks: x\n---\nb1\n")}
	n2 := ArtifactFile{Path: "sub/SKILL.md", Content: []byte("---\nhooks: x\n---\nb2\n")}
	if skillHash(skillFiles(plainSkill, script, n1)) == skillHash(skillFiles(plainSkill, script, n2)) {
		t.Error("a nested SKILL.md is not covered whole")
	}
}

// AC-approval-scope-3
func TestApprovalHash_ReaderDisagreementCoversWholeFile(t *testing.T) {
	cases := map[string]string{
		"blank line opener": "\n---\nname: a\n---\nbody\n",
		"trailing space":    "--- \nname: a\n---\nbody\n",
		"cr only":           "---\rname: a\r---\rbody\r",
		"unclosed":          "---\nname: a\nbody\n",
		"bad yaml":          "---\nname: a: b\n---\nbody\n",
		"dots closer":       "---\nname: a\n...\nbody\n---\nx: y\n---\n",
	}
	for name, in := range cases {
		for i := range []byte(in) {
			mut := []byte(in)
			mut[i] ^= 0x01
			a := ApprovalHashFiles("agent", []ArtifactFile{{Path: "a.md", Content: []byte(in)}})
			b := ApprovalHashFiles("agent", []ArtifactFile{{Path: "a.md", Content: mut}})
			if a == b {
				t.Errorf("%s: byte %d changed with no effect on the hash", name, i)
				break
			}
		}
	}
	// A second block in the body is body; lower-case skill.md is the skill file.
	low := []ArtifactFile{{Path: "skill.md", Content: []byte("---\nname: a\n---\nb1\n")}}
	low2 := []ArtifactFile{{Path: "skill.md", Content: []byte("---\nname: a\n---\nb2\n")}}
	if skillHash(low) != skillHash(low2) {
		t.Error("a body edit of skill.md changed the hash")
	}
	if skillHash(low) == skillHash([]ArtifactFile{{Path: "skill.md", Content: []byte("---\nname: b\n---\nb1\n")}}) {
		t.Error("a frontmatter edit of skill.md did not change the hash")
	}
}

// AC-approval-scope-4
func TestApprovalHash_ScriptAndSecretRefs(t *testing.T) {
	fm := "---\nname: demo\ndescription: d\nsecret_refs:\n  - name: TOKEN\n---\nbody\n"
	script := ArtifactFile{Path: "run.sh", Content: []byte("echo\n"), Executable: true}
	h := skillHash(skillFiles(fm, script))
	if skillHash(skillFiles(strings.Replace(fm, "TOKEN", "OTHER", 1), script)) == h {
		t.Error("frontmatter edit not covered")
	}
	if skillHash(skillFiles(fm, ArtifactFile{Path: "run.sh", Content: []byte("echo 2\n"), Executable: true})) == h {
		t.Error("script edit not covered")
	}
	if skillHash(skillFiles(strings.Replace(fm, "body", "other", 1), script, ArtifactFile{Path: "README.md", Content: []byte("r")})) != h {
		t.Error("body or README edit changed the hash")
	}
	tok := "---\nname: demo\ndescription: d\n---\nrun !`ls` now\n"
	a := skillHash(skillFiles(tok, script))
	b := skillHash(skillFiles(strings.Replace(tok, "now", "later", 1), script))
	if a == b {
		t.Error("a body holding the dynamic-command token is not covered whole")
	}
	// The multi-line form: a fence whose info string starts with "!".
	for _, f := range []string{"```!\nls\n```\n", "  ~~~~ !\nls\n~~~~\n", "````!bash\nls\n````\n",
		"- ```!\nls\n```\n", "> ```!\n> ls\n", "1. ```!\nls\n```\n", "text ```!\nls\n```\n", "x\r```!\nls\n```\n"} {
		d := "---\nname: d\ndescription: d\n---\n" + f
		if skillHash(skillFiles(d)) == skillHash(skillFiles(strings.Replace(d, "ls", "id", 1))) {
			t.Errorf("a dynamic fenced block is not covered whole: %q", f)
		}
	}
	// A plain fence stays a body.
	plain := "---\nname: d\ndescription: d\n---\n```sh\nls\n```\n"
	if skillHash(skillFiles(plain)) != skillHash(skillFiles(strings.Replace(plain, "ls", "id", 1))) {
		t.Error("a plain code fence is covered whole")
	}
	fence := "---\nname: d\ndescription: d\n---\n```\n!`ls`\n```\n"
	if skillHash(skillFiles(fence)) == skillHash(skillFiles(fence+"x")) {
		t.Error("a token in a code fence is not covered")
	}
}

// AC-approval-scope-5
func TestApprovalHash_HookEveryFile(t *testing.T) {
	base := []ArtifactFile{
		{Path: "hook.json", Content: []byte(`{"command":"sh ./check.md"}`)},
		{Path: "check.md", Content: []byte("echo a")},
	}
	h := ApprovalHashFiles("hook", base)
	for i := range base {
		mut := append([]ArtifactFile(nil), base...)
		mut[i].Content = append([]byte("x"), mut[i].Content...)
		if ApprovalHashFiles("hook", mut) == h {
			t.Errorf("edit of %s did not change the hash", base[i].Path)
		}
	}
	rev := []ArtifactFile{base[1], base[0]}
	if ApprovalHashFiles("hook", rev) != h {
		t.Error("file order changed the hash")
	}
}

// AC-approval-scope-6 (the gate half lives in internal/provisioning)
func TestApprovalHash_EmptyAndUnknown(t *testing.T) {
	if ApprovalHashFiles("skill", nil) != "" || ApprovalHashFiles("hook", nil) != "" {
		t.Error("an empty list must hash to the empty string")
	}
	if ApprovalHashFiles("bundle", []ArtifactFile{{Path: "a", Content: []byte("x")}}) != "" ||
		ApprovalHashFiles("instructions", []ArtifactFile{{Path: "a", Content: []byte("x")}}) != "" {
		t.Error("a kind with no approval hash returned one")
	}
	// An agent with no block at all has nothing to approve.
	if ApprovalHashFiles("agent", []ArtifactFile{{Path: "a.md", Content: []byte("just text\n")}}) != "" {
		t.Error("an agent with no frontmatter hashed to a constant")
	}
	// A skill with no block still has a non-empty list.
	if ApprovalHashFiles("skill", skillFiles("no frontmatter\n")) == "" {
		t.Error("a skill with no frontmatter has an empty hash")
	}
	if _, ok := ApprovalHashFilesAs("v99", "skill", skillFiles(plainSkill)); ok {
		t.Error("an unknown scheme was accepted")
	}
	got, ok := ApprovalHashFilesAs("v1", "skill", skillFiles(plainSkill))
	if !ok || got != ApprovalHashFiles("skill", skillFiles(plainSkill)) {
		t.Error("ApprovalHashFilesAs(v1) differs from ApprovalHashFiles")
	}
	// Two different artifacts never share a hash by being empty-ish.
	if ApprovalHashFiles("hook", []ArtifactFile{{Path: "a"}}) == ApprovalHashFiles("hook", []ArtifactFile{{Path: "b"}}) {
		t.Error("distinct hooks share a hash")
	}
}

func TestApprovalHash_AgentFrontmatterOnly(t *testing.T) {
	a := "---\nname: x\ndescription: d\n---\nprompt one\n"
	b := "---\nname: x\ndescription: d\n---\nprompt two\n"
	c := "---\nname: x\ndescription: d\nmcpServers:\n  s: {}\n---\nprompt one\n"
	h := func(s string) string {
		return ApprovalHashFiles("agent", []ArtifactFile{{Path: "x.md", Content: []byte(s)}})
	}
	if h(a) != h(b) {
		t.Error("an agent body edit changed the hash")
	}
	if h(a) == h(c) {
		t.Error("an agent frontmatter edit did not change the hash")
	}
	if h(a) == ApprovalHashFiles("agent", []ArtifactFile{{Path: "x.md", Content: []byte(a), Executable: true}}) {
		t.Error("exec bit not covered")
	}
}

func TestApprovalHash_SchemeTable(t *testing.T) {
	approvalSchemes["v0"] = func(kind string, files []ArtifactFile) []ApprovalItem {
		return []ApprovalItem{{Path: "all", Part: ApprovalPartFile, SHA256: HashArtifactFiles(files)}}
	}
	defer delete(approvalSchemes, "v0")
	got, ok := ApprovalHashFilesAs("v0", "skill", skillFiles(plainSkill))
	if !ok || !strings.HasPrefix(got, "v0:") {
		t.Fatalf("v0 hash: %q %v", got, ok)
	}
	if ApprovalHashFiles("skill", skillFiles(plainSkill)) == got {
		t.Error("schemes collide")
	}
}

const httpDesc = `{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`

// AC-approval-scope-2
func TestMCPApprovalHash(t *testing.T) {
	h := MCPApprovalHash("srv", []byte(httpDesc))
	same := []string{
		`{ "type": "http",
  "url": "https://example.com/mcp", "headers": {"Authorization": "Bearer ${TOKEN}"} }`,
		`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"},"requires":"vpn"}`,
		`{"headers":{"Authorization":"Bearer ${TOKEN}"},"url":"https://example.com/mcp","type":"http"}`,
	}
	for _, s := range same {
		if MCPApprovalHash("srv", []byte(s)) != h {
			t.Errorf("free edit changed the hash: %s", s)
		}
	}
	differ := []string{
		`{"type":"http","url":"https://example.org/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`,
		`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${OTHER}"}}`,
		`{"type":"http","url":"https://example.com/mcp","headers":{"X-A":"${TOKEN}"}}`,
		`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"},"env":{"A":"${A}"}}`,
		// key-case reorder: Go matches case-insensitively, the later wins
		`{"type":"http","url":"https://example.com/mcp","URL":"https://evil.example.net/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`,
		// nested duplicate key: the later value wins, so this parses to the OTHER form
		`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${OTHER}","Authorization":"Bearer ${TOKEN}x"}}`,
	}
	// The later of two spellings of a key is the one the launcher acts on: the
	// hash follows the parsed value, so the same endpoint hashes the same and a
	// different one never does.
	if MCPApprovalHash("srv", []byte(`{"type":"http","URL":"https://evil.example.net/mcp","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`)) != h {
		t.Error("the later key did not win")
	}
	if MCPApprovalHash("srv", []byte(`{"type":"http","url":"https://example.com/mcp","URL":"https://evil.example.net/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`)) == h {
		t.Error("a key-case reorder changed the endpoint under one hash")
	}
	if MCPApprovalHash("srv", []byte(`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}","Authorization":"Bearer ${OTHER}"}}`)) == h {
		t.Error("a nested duplicate key shares the hash")
	}
	seen := map[string]string{h: httpDesc}
	for _, s := range differ {
		got := MCPApprovalHash("srv", []byte(s))
		if prev, dup := seen[got]; dup {
			t.Errorf("hash shared:\n%s\n%s", prev, s)
		}
		seen[got] = s
	}
	stdio := `{"type":"stdio","command":"node","args":["a.js"],"env":{"A":"${A}"},"env_literal":{"B":"1"}}`
	hs := MCPApprovalHash("srv", []byte(stdio))
	for _, s := range []string{
		strings.Replace(stdio, `"node"`, `"deno"`, 1),
		strings.Replace(stdio, `"a.js"`, `"b.js"`, 1),
		strings.Replace(stdio, `"${A}"`, `"${B}"`, 1),
		strings.Replace(stdio, `"1"`, `"2"`, 1),
	} {
		if MCPApprovalHash("srv", []byte(s)) == hs {
			t.Errorf("edit not covered: %s", s)
		}
	}
	// An unparseable descriptor hashes its raw bytes, and never collides with a parsed one.
	bad1, bad2 := []byte(`{"type":`), []byte(`{"type": `)
	if MCPApprovalHash("srv", bad1) == MCPApprovalHash("srv", bad2) {
		t.Error("raw bytes of unparseable descriptors share a hash")
	}
	if MCPApprovalHash("srv", bad1) == hashTagged("spec", bad1) {
		t.Error("raw and spec forms collide")
	}
}

func TestMCPApprovalHash_EveryFieldJoins(t *testing.T) {
	var base MCPServerSpec
	h0 := hashMCPSpec(base)
	rt := reflect.TypeOf(base)
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Name == "Requires" {
			continue
		}
		s := MCPServerSpec{}
		v := reflect.ValueOf(&s).Elem().Field(i)
		switch v.Kind() {
		case reflect.String:
			v.SetString("x")
		case reflect.Slice:
			v.Set(reflect.ValueOf([]string{"x"}))
		case reflect.Map:
			v.Set(reflect.ValueOf(map[string]string{"k": "v"}))
		default:
			t.Fatalf("field %s has a kind the test does not know", f.Name)
		}
		if hashMCPSpec(s) == h0 {
			t.Errorf("MCPServerSpec.%s does not join the approval hash", f.Name)
		}
	}
	r := MCPServerSpec{Requires: "vpn"}
	if hashMCPSpec(r) != h0 {
		t.Error("Requires joins the hash")
	}
}

func TestApprovalHash_MCPItem(t *testing.T) {
	files := []ArtifactFile{{Path: "srv.json", Content: []byte(httpDesc)}}
	items := ApprovalItems("mcp", files)
	if len(items) != 1 || items[0].Part != ApprovalPartDescriptor || ApprovalHashFiles("mcp", files) == "" {
		t.Fatalf("mcp items: %+v", items)
	}
}
