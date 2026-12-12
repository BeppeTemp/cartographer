package sops

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func keyFile(t *testing.T, dir, name string, pubs ...string) string {
	t.Helper()
	var b strings.Builder
	for _, p := range pubs {
		b.WriteString("# public key: " + p + "\n")
	}
	b.WriteString("AGE-SECRET-KEY-NOTREAL\n")
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func bind(kb, file string) KeyBinding {
	return KeyBinding{KB: kb, File: file, Default: IsDefaultKeyFile(file)}
}

// AC-ops-warnings-1
func TestSharedKeysGroupsByAnySharedKey(t *testing.T) {
	d := t.TempDir()
	a := keyFile(t, d, "a.age", "age1k1")
	b := keyFile(t, d, "b.age", "age1k1", "age1k2")
	c := keyFile(t, d, "c.age", "age1k2")
	e := keyFile(t, d, "e.age", "age1k9")
	got := SharedKeys([]KeyBinding{bind("kb-c", c), bind("kb-a", a), bind("kb-b", b), bind("kb-e", e)})
	want := []SharedKey{{KBs: []string{"kb-a", "kb-b", "kb-c"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
	// default only when every file is default.age
	def := keyFile(t, d, "default.age", "age1d")
	got = SharedKeys([]KeyBinding{bind("kb-a", def), bind("kb-b", def)})
	if len(got) != 1 || !got[0].Default {
		t.Fatalf("default group: %+v", got)
	}
	got = SharedKeys([]KeyBinding{bind("kb-a", def), bind("kb-b", keyFile(t, d, "b2.age", "age1d"))})
	if len(got) != 1 || got[0].Default {
		t.Fatalf("mixed group: %+v", got)
	}
}

// AC-ops-warnings-2
func TestSharedKeysSkipsUnreadableFiles(t *testing.T) {
	d := t.TempDir()
	t.Setenv("PATH", d) // no age-keygen: a file without a comment has no keys
	a := keyFile(t, d, "a.age", "age1k1")
	b := keyFile(t, d, "b.age", "age1k1")
	none := keyFile(t, d, "none.age")
	dir := filepath.Join(d, "isdir.age")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	got := SharedKeys([]KeyBinding{bind("kb-a", a), bind("kb-b", b), bind("kb-n", none), bind("kb-m", filepath.Join(d, "missing.age")), bind("kb-d", dir)})
	if len(got) != 1 || !reflect.DeepEqual(got[0].KBs, []string{"kb-a", "kb-b"}) {
		t.Fatalf("got %+v", got)
	}
}

// AC-ops-warnings-3
func TestSharedKeyCarriesNamesOnly(t *testing.T) {
	d := t.TempDir()
	a := keyFile(t, d, "a.age", "age1k1")
	b := keyFile(t, d, "b.age", "age1k1")
	for _, g := range SharedKeys([]KeyBinding{bind("kb-a", a), bind("kb-b", b)}) {
		s := g.Message() + strings.Join(g.KBs, " ")
		if strings.Contains(s, d) || strings.Contains(s, "AGE-SECRET-KEY-") || strings.Contains(s, "age1k1") {
			t.Fatalf("leak: %q", s)
		}
	}
}

// The comment is trusted as written: a file naming a key it does not hold is
// grouped by its comment.
func TestSharedKeysTrustsTheComment(t *testing.T) {
	d := t.TempDir()
	a := keyFile(t, d, "a.age", "age1same")
	b := keyFile(t, d, "b.age", "age1same")
	if got := SharedKeys([]KeyBinding{bind("kb-a", a), bind("kb-b", b)}); len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
}

// AC-ops-warnings-5 (helper side): a KB alone in a group is not reported.
func TestSharedKeysAloneIsNotReported(t *testing.T) {
	d := t.TempDir()
	if got := SharedKeys([]KeyBinding{bind("kb-a", keyFile(t, d, "a.age", "age1k1"))}); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}
