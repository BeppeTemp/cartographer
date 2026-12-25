package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-map-descriptions-1
// AC-map-descriptions-2
func TestCheckMapDescription(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"", "  ", strings.Repeat("a", 140), strings.Repeat("é", 140), "  " + strings.Repeat("a", 140) + "  "} {
		if err := CheckMapDescription(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	if err := CheckMapDescription(strings.Repeat("é", 141)); err == nil || !strings.Contains(err.Error(), "at most 140 characters (got 141)") {
		t.Errorf("141 runes: %v", err)
	}
	for _, bad := range []string{"a\nb", "a\r\nb", "a\tb", "a\x00b", "a\u0085b", "a\u2028b", "a\u2029b"} {
		if err := CheckMapDescription(bad); err == nil || !strings.Contains(err.Error(), "one line") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// AC-map-descriptions-1
// AC-map-descriptions-3
func TestMapDescription_CreateAndUpdate(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(k.DataRoot(), "notes", "_map.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	want := func(d string) {
		t.Helper()
		c, err := k.ReadMapContract("notes")
		if err != nil || c.Description != d {
			t.Fatalf("description = %q, %v, want %q", c.Description, err, d)
		}
	}
	update := func(d *string) error {
		_, err := k.UpdateMapContract("notes", MapContractUpdate{Description: d})
		return err
	}

	if err := k.CreateMapWithContract("long", "Long", "map", nil, MapContract{Description: strings.Repeat("a", 141)}); err == nil {
		t.Fatal("141 characters accepted")
	}
	if _, err := os.Stat(filepath.Join(k.DataRoot(), "long")); !os.IsNotExist(err) {
		t.Fatalf("a refused create left a folder: %v", err)
	}

	const first = `Notes: "meetings", [one] # per page - it's é`
	if err := k.CreateMapWithContract("notes", "Notes", "map", nil, MapContract{Description: first}); err != nil {
		t.Fatal(err)
	}
	want(first)
	if err := update(nil); err != nil {
		t.Fatal(err)
	}
	want(first)
	second := "Second"
	if err := update(&second); err != nil {
		t.Fatal(err)
	}
	want(second)

	before := read()
	for _, bad := range []string{"a\nb", "a\tb", strings.Repeat("a", 141)} {
		if err := update(&bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
		if got := read(); got != before {
			t.Fatalf("a refused update changed _map.md:\n%s", got)
		}
	}

	empty := ""
	if err := update(&empty); err != nil {
		t.Fatal(err)
	}
	want("")
	if strings.Contains(read(), "description") {
		t.Fatalf("\"\" did not remove the key:\n%s", read())
	}
}
