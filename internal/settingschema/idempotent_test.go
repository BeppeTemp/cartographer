package settingschema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shapeSchema has the shapes the server config has: a nested mapping whose last
// key can be a block list (auth.tokens, auth.roles), a list of mappings at the
// top, and a nested mapping that nests another.
var shapeSchema = Schema{Keys: []Key{
	{Path: "name", Scope: ScopeServer, Type: "string", Default: `""`, Description: "The name.", Example: "demo"},
	{Path: "auth.mode", Scope: ScopeServer, Type: "string", Values: "on | off | auto", Default: "auto", Example: "auto", Description: "Whether auth is on."},
	{Path: "auth.tokens", Scope: ScopeServer, Type: "list", Default: "[]", Secret: true,
		Example: "- token: ${T}\n  id: ci\n- ${ADMIN}", Description: "The tokens."},
	{Path: "auth.roles", Scope: ScopeServer, Type: "list", Default: "[]",
		Example: "- name: editor\n  rules:\n    - kb: kb-a\n      access: rw", Description: "The roles."},
	{Path: "kbs", Scope: ScopeServer, Type: "list", Default: "[]", Example: "- remote: r\n  name: n", Description: "The KBs."},
	{Path: "kbs[].remote", Scope: ScopeServer, Type: "string", Default: `""`, Description: "The remote."},
	{Path: "kbs[].name", Scope: ScopeServer, Type: "string", Default: `""`, Description: "The KB name."},
	{Path: "git.sync", Scope: ScopeServer, Type: "bool", Default: "true", Description: "Sync."},
	{Path: "git.hooks.pre", Scope: ScopeServer, Type: "string", Default: `""`, Description: "Pre hook."},
	{Path: "git.hooks.post", Scope: ScopeServer, Type: "string", Default: `""`, Description: "Post hook."},
}}

// shapeInputs end a mapping in every way a person's file does: a block list, a
// list of mappings, a nested mapping, an unknown key, a comment.
var shapeInputs = []string{
	"",
	"name: a\n",
	"auth:\n  mode: \"on\"\n  tokens:\n    - token: ${T}\n      id: ci\n",
	"auth:\n  tokens:\n    - a\n    - b\n",
	"auth:\n  mode: \"on\"\n  tokens:\n    - token: ${T}\n      id: ci\n  roles:\n    - name: editor\n      rules:\n        - kb: kb-a\n          access: rw\n",
	"auth:\n  roles:\n    - name: editor\n",
	"auth:\n  tokens: [a, b]\n",
	"auth:\n  mode: \"on\"\n  tokens:\n    - token: ${T}\n      id: ci\n# a note after the list\nname: a\n",
	"kbs:\n  - remote: r\n    name: n\nname: a\n",
	"name: a\nkbs:\n  - remote: r\n    name: n\n",
	"git:\n  sync: false\n  hooks:\n    pre: x\n",
	"git:\n  sync: false\n  hooks:\n    pre: x\n    custom:\n      - one\n      - two\n",
	"git:\n  sync: false\n  extra:\n    - one\n    - two\n",
	"name: a\nextra:\n  - one\n  - two\n",
	"# header\nauth:\n  # mine\n  tokens:\n    - token: ${T}\n",
	"auth:\n  tokens:\n    - a\n  # trailing note\nname: x\n",
	"auth:\n  tokens:\n    - a\n\n  # trailing note\n",
	"auth:\n  tokens:\n    - a\n    - b\n  # trailing note\n\n# root footer\n",
	"auth:\n  mode: x\n  tokens:\n    - id: a\n      token: b\n\n# end of file note\n",
	"git:\n  hooks:\n    pre: a\n    custom:\n      - one\n\n  # mine\n",
	// A note at the end of the file, under a mapping that gains a block of unset
	// settings: it hangs on the mapping's key until it is written out (#1496).
	"auth:\n  extra: 1\n# my note\n",
	"auth:\n  mode: x\n# a\n\n# b\n",
	"auth:\n  tokens:\n    - a\n# my note\n",
	"name: a\nauth:\n  mode: x\n  # a\n# b\n",
	"git:\n  hooks:\n    pre: a\n    custom:\n      - one\n# my note\n",
	// A key written below an available-settings block: the parser reads the
	// block as the key's head comment (#2367). Root level, then nested.
	"# --- available settings: uncomment a key to set it ---\n\n# The name.\n# name: demo\nextra: 1\n",
	"name: a\n# a note\n\n# --- available settings: uncomment a key to set it ---\n\n# The roles.\n# auth:\n#   roles: []\nextra: 1\n",
	"auth:\n  tokens:\n    - a\n  # --- available settings: uncomment a key to set it ---\n\n  # The mode.\n  # mode: auto\n  extra: 1\n",
	"git:\n  sync: false\n  # --- available settings: uncomment a key to set it ---\n\n  # Pre hook.\n  # hooks:\n  #   pre: x\n  extra: 1\n",
}

// A file the schema has rendered is a fixed point: rendering it again changes
// nothing, and realigning it reports nothing. A list or a mapping as the last
// key of a mapping must not move the available-settings block into itself.
func TestRenderIsIdempotentWhateverEndsAMapping(t *testing.T) {
	for _, in := range shapeInputs {
		once := layoutFormat(t, shapeSchema, in)
		if twice := layoutFormat(t, shapeSchema, once); twice != once {
			t.Errorf("Format is not idempotent for %q:\n%s\n--- second pass\n%s", in, once, twice)
		}
		out, rep, err := shapeSchema.Realign([]byte(once), Registry{})
		if err != nil {
			t.Fatalf("Realign(%q): %v", in, err)
		}
		if !rep.Empty() || string(out) != once {
			t.Errorf("Realign of a formatted file is not a no-op for %q: report %v\n%s\n--- realigned\n%s", in, rep.Lines(), once, out)
		}
		// Only the owners with unset keys carry a block: auth, git, hooks, the root.
		if n := strings.Count(once, "# --- available settings"); n > 4 {
			t.Errorf("%q: %d dividers:\n%s", in, n, once)
		}
		// What a person wrote is still there.
		for _, l := range strings.Split(in, "\n") {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "# ") && !strings.Contains(once, l) {
				t.Errorf("%q: lost %q:\n%s", in, l, once)
			}
		}
	}
}

// A block an earlier render wrote inside the last list entry is put back under
// the mapping it lists: one realignment, then nothing left to do.
func TestBlockInsideTheLastListEntryIsRepaired(t *testing.T) {
	broken := `auth:
  mode: "on"
  tokens:
    - token: ${T}
      id: ci

      # --- available settings: uncomment a key to set it ---

      # The roles.
      # roles:
      #   - name: editor

# --- available settings: uncomment a key to set it ---

# The name.
# Default: none
# name: demo
`
	out, rep, err := shapeSchema.Realign([]byte(broken), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if rep.Empty() {
		t.Errorf("a misplaced block was reported as aligned")
	}
	if strings.Contains(got, "      # --- available") || strings.Count(got, "# The roles.") != 1 ||
		!strings.Contains(got, "      id: ci\n\n  # --- available settings: uncomment a key to set it ---\n\n  # The roles.") {
		t.Errorf("the block is not back under auth:\n%s", got)
	}
	if again, rep, _ := shapeSchema.Realign(out, Registry{}); string(again) != got || !rep.Empty() {
		t.Errorf("second realign is not a no-op: %v\n%s\n---\n%s", rep.Lines(), got, again)
	}
}

// A removed key listed in a block that sits behind a list is dropped from it too.
func TestRetiredKeyIsDroppedFromABlockBehindAList(t *testing.T) {
	old := "auth:\n  tokens:\n    - token: ${T}\n      id: ci\n\n  # --- available settings ---\n  # The roles.\n  # roles: []\n  # The legacy mode.\n  # legacy_mode: x\n"
	out, _, err := shapeSchema.Realign([]byte(old), Registry{Removed: []Removed{{Path: "auth.legacy_mode", Plan: 903}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "legacy_mode") || strings.Contains(string(out), "The legacy mode") {
		t.Errorf("the removed key survives in the block:\n%s", out)
	}
}

// Each block stays with the mapping it lists when an inner mapping ends in a
// list and the root has a block of its own after it: neither takes the other's.
func TestEachMappingKeepsItsOwnBlock(t *testing.T) {
	in := "auth:\n  mode: \"on\"\n  tokens:\n    - token: ${T}\n      id: ci\n"
	once := layoutFormat(t, shapeSchema, in)
	if n := strings.Count(once, "\n  # --- available settings"); n != 1 {
		t.Errorf("want one block under auth, got %d:\n%s", n, once)
	}
	if n := strings.Count(once, "\n# --- available settings"); n != 1 {
		t.Errorf("want one block at the root, got %d:\n%s", n, once)
	}
	if got := strings.Count(once, "# The roles."); got != 1 {
		t.Errorf("the roles are listed %d times:\n%s", got, once)
	}
	if twice := layoutFormat(t, shapeSchema, once); twice != once {
		t.Errorf("not idempotent:\n%s\n---\n%s", once, twice)
	}
}

// The file the reproduction of #1496 names: a note after a mapping that holds an
// unknown key. It is rewritten once, with one backup; realigning again changes
// nothing and writes no second backup.
func TestRealignFileOfANoteAfterAMappingWritesOneBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(path, []byte("auth:\n  extra: 1\n# my note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, _, err := shapeSchema.RealignFile(path, Registry{}, "v1"); err != nil {
			t.Fatal(err)
		}
	}
	if baks, _ := filepath.Glob(path + ".bak-*"); len(baks) != 1 {
		t.Errorf("want one backup, got %v", baks)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "# my note") {
		t.Errorf("the note was lost:\n%s", got)
	}
}

// A key written below the generated block does not make a second block: the
// parser reads the old one as the key's head comment, and a realign lifts it
// back to where the block is read (#2367).
func TestKeyBelowTheBlockDoesNotDuplicateIt(t *testing.T) {
	first, err := shapeSchema.Format(nil)
	if err != nil {
		t.Fatal(err)
	}
	in := string(first) + "\nname: acme\n"
	out, rep, err := shapeSchema.Realign([]byte(in), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "# --- available settings"); n != 1 {
		t.Errorf("%d blocks after realign:\n%s", n, out)
	}
	if rep.Empty() {
		t.Errorf("the realign changed the file and reported nothing:\n%s", out)
	}
	if !strings.Contains(string(out), "\nname: acme") || strings.Contains(string(out), "# name:") {
		t.Errorf("the key written by hand must be set, not listed as unset:\n%s", out)
	}
	again, rep2, err := shapeSchema.Realign(out, Registry{})
	if err != nil || string(again) != string(out) || !rep2.Empty() {
		t.Errorf("second realign is not a no-op: %v %v\n%s", err, rep2.Lines(), again)
	}
}

// A file with a block read as a head comment and another read as a foot comment
// is realigned to one block: one per owner is the invariant (#2367).
func TestTwoBlocksMergeIntoOne(t *testing.T) {
	in := "# --- available settings ---\n# name: x\n\nextra: 1\n# --- available settings ---\n# old: 1\n\nextra2: 1\n"
	out, _, err := shapeSchema.Realign([]byte(in), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "# --- available settings"); n != 1 {
		t.Errorf("%d dividers after realign:\n%s", n, out)
	}
	again, rep, err := shapeSchema.Realign(out, Registry{})
	if err != nil || string(again) != string(out) || !rep.Empty() {
		t.Errorf("second realign is not a no-op: %v %v\n%s", err, rep.Lines(), again)
	}
}

// The cut starts at the divider: a note glued above it stays on the key, a note
// glued below the block's last line moves with the block, a note set apart by a
// blank line below stays above its key.
func TestGluedNoteMovesWithTheBlockAndSeparatedStays(t *testing.T) {
	realign := func(in string) string {
		t.Helper()
		out, _, err := shapeSchema.Realign([]byte(in), Registry{})
		if err != nil {
			t.Fatal(err)
		}
		again, _, err := shapeSchema.Realign(out, Registry{})
		if err != nil || string(again) != string(out) {
			t.Errorf("not idempotent: %v\n%s\n---\n%s", err, out, again)
		}
		return string(out)
	}
	at := func(s, sub string) int { return strings.Index(s, sub) }
	const div = "# --- available settings"

	got := realign("# glued above\n# --- available settings ---\n# name: x\nextra: 1\n")
	if i := at(got, "# glued above"); i < 0 || i > at(got, "extra: 1") || at(got, div) < at(got, "extra: 1") {
		t.Errorf("a note glued above the divider must stay on its key:\n%s", got)
	}

	got = realign("first: 1\n# --- available settings ---\n# name: x\n# glued below\nextra: 1\n")
	if at(got, "extra: 1") > at(got, div) || at(got, "# glued below") < at(got, div) {
		t.Errorf("a note glued below the block must move with it, the key stays above:\n%s", got)
	}

	got = realign("first: 1\n# --- available settings ---\n# name: x\n\n# my note\nextra: 1\n")
	if i := at(got, "# my note"); i < 0 || i > at(got, "extra: 1") || at(got, "extra: 1") > at(got, div) || i > at(got, div) {
		t.Errorf("a separated note must stay above its key, before the block:\n%s", got)
	}
}

// realignTwice realigns in, then the result, and fails unless the second is a
// no-op.
func realignTwice(t *testing.T, in string) string {
	t.Helper()
	out, _, err := shapeSchema.Realign([]byte(in), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	again, rep, err := shapeSchema.Realign(out, Registry{})
	if err != nil || string(again) != string(out) || !rep.Empty() {
		t.Fatalf("second realign is not a no-op: %v %v\n--- first\n%s\n--- second\n%s", err, rep.Lines(), out, again)
	}
	return string(out)
}

// A key the file already has commented outside the block is not listed in the
// block again (#2723).
func TestCommentedKeyOutsideTheBlockIsNotAppended(t *testing.T) {
	in := "# The name.\n# name: demo\n\nextra: 1\n"
	out := realignTwice(t, in)
	if n := strings.Count(out, "# name:"); n != 1 {
		t.Errorf("%d copies of # name:\n%s", n, out)
	}
	if !strings.Contains(out, "# The name.\n# name: demo\n") {
		t.Errorf("the person's copy changed:\n%s", out)
	}
}

// A file that already holds both copies converges to the outside one, once.
func TestBothCopiesConvergeToTheOutsideOne(t *testing.T) {
	first, err := shapeSchema.Format(nil)
	if err != nil {
		t.Fatal(err)
	}
	in := "# The name.\n# name: demo\n\nextra: 1\n\n" + string(first)
	if !strings.Contains(in, "# name:") {
		t.Fatal("fixture has no generated name")
	}
	out := realignTwice(t, in)
	if n := strings.Count(out, "# name:"); n != 1 {
		t.Errorf("%d copies of # name:\n%s", n, out)
	}
	if !strings.Contains(out, "# name: demo") {
		t.Errorf("the outside copy was dropped:\n%s", out)
	}
}

// A hand-edited block copy is kept, whatever the outside one says.
func TestEditedBlockCopyIsKept(t *testing.T) {
	in := "# name: demo\nextra: 1\n\n" + Marker + "\n\n# My own words.\n# name: mine\n"
	out := realignTwice(t, in)
	if !strings.Contains(out, "# My own words.\n# name: mine") || !strings.Contains(out, "# name: demo") {
		t.Errorf("an edited block copy was dropped:\n%s", out)
	}
}

// A nested commented line does not hide a root key of the same name.
func TestNestedCommentedKeyDoesNotHideARootKey(t *testing.T) {
	in := "auth:\n  mode: x\n  # name: nested\nextra: 1\n"
	out := realignTwice(t, in)
	if !strings.Contains(out, "# name:") {
		t.Errorf("the root key name is not listed:\n%s", out)
	}
	in = "#   name: nested\nextra: 1\n"
	if out = realignTwice(t, in); !strings.Contains(out, "# name: demo") {
		t.Errorf("the root key name is not listed:\n%s", out)
	}
}
