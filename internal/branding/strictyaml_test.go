package branding

import (
	"strings"
	"testing"
)

func TestScanShapes(t *testing.T) {
	for _, c := range []struct {
		name, doc string
		want      YAMLShape
		parseErr  bool
	}{
		{"empty", "", YAMLShape{Empty: true}, false},
		{"plain", "a: 1\n", YAMLShape{}, false},
		{"alias", "a: &x 1\nb: *x\n", YAMLShape{Alias: true}, false},
		{"two documents", "a: 1\n---\nb: 2\n", YAMLShape{Multi: true}, false},
		{"both", "a: &x 1\nb: *x\n---\nc: 3\n", YAMLShape{Alias: true, Multi: true}, false},
		{"syntax", "a: [1\n", YAMLShape{}, true},
	} {
		got, err := ScanYAML([]byte(c.doc))
		if (err != nil) != c.parseErr || got != c.want {
			t.Errorf("%s: got %+v, %v", c.name, got, err)
		}
	}
}

func TestDecode(t *testing.T) {
	type doc struct {
		A int `yaml:"a"`
	}
	var d doc
	if err := DecodeStrictYAML([]byte("a: 3\n"), &d); err != nil || d.A != 3 {
		t.Fatalf("plain: %+v, %v", d, err)
	}
	if err := DecodeStrictYAML(nil, &d); err != nil {
		t.Errorf("an empty file is refused: %v", err)
	}
	for doc, want := range map[string]string{
		"a: 1\n---\na: 2\n":  "second YAML document",
		"a: &x 1\nb: *x\n":   "aliases",
		"a: 1\nunknown: 2\n": "unknown",
	} {
		if err := DecodeStrictYAML([]byte(doc), &d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
	}
}
