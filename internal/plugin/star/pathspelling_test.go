package star

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// AC-plugin-path-spellings-1
func TestFilesDeniedPlacesUnderOtherSpellings(t *testing.T) {
	e := newFileEnv(t, []string{"{home}/**"}, []string{"{home}/**"})
	for _, rel := range []string{
		".\u017fsh/x", "proj/.\u017fsh/x", ".\u00dfh/x", ".\u1e9eh/x", ".\u212aube/x", ".con\ufb01g/gh/x", ".pro\ufb01le", "De\u017fktop/x",
		".local/\ufb05ate/cartographer/x", ".local/\ufb06ate/cartographer/x", ".o\ufb00/x", ".\ufb02/x", ".o\ufb03/x", ".o\ufb04/x",
	} {
		p := "{home}/" + rel
		for _, call := range []string{fmt.Sprintf(`files.read("%s")`, p), fmt.Sprintf(`files.write("%s", "x")`, p), fmt.Sprintf(`files.remove("%s")`, p)} {
			callErr(t, mustErr(e.run(t, call)), Denied)
		}
	}
	if entries, err := os.ReadDir(e.home); err != nil || len(entries) != 0 {
		t.Errorf("something was created: %v, %v", entries, err)
	}
}

// AC-plugin-path-spellings-3
func TestFilesOrdinaryNamesKeepWorking(t *testing.T) {
	e := newFileEnv(t, []string{"{home}/notes/**"}, []string{"{home}/notes/**"})
	names := []string{"caf\u00e9", "cafe\u0301 2", "Stra\u00dfe.md", "\u0391\u03b8\u03ae\u03bd\u03b1\u03c2.md", "1\u00ba verbale.md", "shot\u202fpm.png", "\u65e5\u672c.md"}
	for _, n := range names {
		p := "{home}/notes/" + n
		if _, err := e.run(t, fmt.Sprintf("files.write(\"%s\", \"x\")\nfiles.read(\"%s\")", p, p)); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	res, err := e.run(t, `return len(files.glob("{home}/notes/**"))`)
	if err != nil || res.Text != fmt.Sprint(len(names)) {
		t.Errorf("glob listed %q of %d, %v", res.Text, len(names), err)
	}
}

func hardLink(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(from, to); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
}

// AC-plugin-path-spellings-8
func TestFilesHardLinkToDeniedPlace(t *testing.T) {
	e := newFileEnv(t, []string{"{home}/notes/**"}, []string{"{home}/notes/**"})
	netrc := e.put(t, ".netrc", "secret")
	hardLink(t, netrc, filepath.Join(e.home, "notes", "a"))
	hardLink(t, e.put(t, ".config/gh/hosts.yml", "token"), filepath.Join(e.home, "notes", "b"))
	denied := []string{"{home}/notes/a", "{home}/notes/b"}
	// Files of home that only their name denies, in no list of places.
	for i, name := range []string{".cartographer.yaml", ".cartographer-token", ".cartographer-token.other", ".gitconfig"} {
		hardLink(t, e.put(t, name, "token"), filepath.Join(e.home, "notes", fmt.Sprintf("h%d", i)))
		denied = append(denied, fmt.Sprintf("{home}/notes/h%d", i))
	}
	for _, p := range denied {
		for _, call := range []string{`files.read("%s")`, `files.write("%s", "x")`, `files.remove("%s")`} {
			ce := callErr(t, mustErr(e.run(t, fmt.Sprintf(call, p))), Denied)
			want := p + " resolves into a denied place: " + deniedPlace
			if got := ce.Error(); !strings.Contains(got, want) {
				t.Errorf("error %q, want %q", got, want)
			}
		}
	}
	if b, err := os.ReadFile(netrc); err != nil || string(b) != "secret" {
		t.Errorf(".netrc = %q, %v", b, err)
	}
	hardLink(t, e.put(t, "notes/plain", "ok"), filepath.Join(e.home, "notes", "twin"))
	if _, err := e.run(t, "files.read(\"{home}/notes/twin\")\nfiles.write(\"{home}/notes/twin\", \"y\")\nfiles.remove(\"{home}/notes/twin\")"); err != nil {
		t.Errorf("a hard link between ordinary files: %v", err)
	}
}

// AC-plugin-path-spellings-9
func TestFilesGlobLooksDeniedPlacesUpOnce(t *testing.T) {
	home := t.TempDir()
	for i := 0; i < 2000; i++ {
		dir := filepath.Join(home, "big", fmt.Sprintf("d%d", i%20))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := &filesState{
		cc:   &starcore.CallCtx{Ctx: t.Context(), LookupEnv: func(string) (string, bool) { return "", false }},
		host: Host{Home: home, ConfigDir: filepath.Join(home, "cfg"), CacheDir: filepath.Join(home, "cache")},
	}
	tgt, err := s.locate("glob", fpath{"home", []string{"big"}}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	w := &globWalk{s: s, c: s.cc, t: tgt, grants: []string{"{home}/**"}}
	w.walk(tgt.abs, []string{"big"}, []string{"**"})
	if len(w.out) == 0 || w.err != nil {
		t.Fatalf("listed %d, %v", len(w.out), w.err)
	}
	// A literal segment after ** is checked in every folder, against one lookup.
	w.walk(tgt.abs, []string{"big"}, []string{"**", "f1"})
	if s.lookups != 1 {
		t.Errorf("denied places looked up %d times, want 1", s.lookups)
	}
}
