package main

import (
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
)

const dupExtra = "    - {id: other, token: tok-dup-0123456789, scopes: [kb:kb-a:r]}\n"

// A token file rotated to another entry's token is refused by the loader, and
// the refused reload leaves the state of the files as it was.
func TestRefusedReloadLeavesTheTokenFileState(t *testing.T) {
	r, _, _, tok := fileFixture(t, dupExtra)
	reloadLog(t)
	before := r.files.Paths()
	writeFile(t, tok, "tok-dup-0123456789\n")
	if _, err := r.load(); err == nil {
		t.Fatal("a token equal to another entry's token must be refused")
	}
	if got := r.files.Paths(); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Fatalf("paths changed: %v -> %v", before, got)
	}
	writeFile(t, tok, "")
	out, res, err := config.ResolveTokenFiles([]config.TokenSpec{{ID: "ci", TokenFile: tok}}, r.files, false)
	if err != nil || !res[0].Kept || out[0].Token != "tok-one-0123456789" {
		t.Fatalf("the last value changed: %+v %+v %v", out, res, err)
	}
}

// The broken-config fallback must not apply what the normal load refuses.
func TestRotationWithABrokenConfigRefusesADuplicateValue(t *testing.T) {
	r, store, cfgPath, tok := fileFixture(t, dupExtra)
	buf := reloadLog(t)
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	r.poll()
	writeFile(t, tok, "tok-dup-0123456789\n")
	r.poll()
	if !accepted(store, "tok-one-0123456789") {
		t.Fatalf("the token in force was replaced:\n%s", buf)
	}
	if tk, ok := store.Validate("tok-dup-0123456789"); !ok || tk != "other" {
		t.Fatalf("the duplicate value must still belong to its own entry: %+v %v", tk, ok)
	}
	if strings.Contains(buf.String(), "tok-dup") {
		t.Errorf("a value in the log:\n%s", buf)
	}
}
