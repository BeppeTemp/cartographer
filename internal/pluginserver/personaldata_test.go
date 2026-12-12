package pluginserver

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/personaldata"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

const pdManifest = "schema: 2\nname: team-data\nversion: 1.0.0\ndisplay_name: Team data\ndescription: Server data.\ncartographer: \">=0.29.0\"\ncomponents:\n  server:\n    sdk: {personal_data: 1}\n"

const goodPD = "kind: Badge number\ndescription: The staff badge number.\npattern: 'BDG-[0-9]{6}'\n"

func readPD(t *testing.T, files ...core.TreeFile) (core.Plugin, []string) {
	t.Helper()
	tree := append([]core.TreeFile{tf(core.ManifestFile, pdManifest)}, files...)
	return core.ReadTree(tree, core.Options{RunningVersion: "0.29.0", Side: core.SideServer})
}

// AC-pii-net-11: a valid pattern loads; an invalid expression, one that matches
// the empty string, or a kind equal to a built-in one is a load problem.
func TestPersonalDataLoads(t *testing.T) {
	p, probs := readPD(t, tf("personal_data/badge.yaml", goodPD), tf("personal_data/ci.yaml", "kind: Ticket\ndescription: A ticket.\npattern: 'tkt-[0-9]+'\nflags: [ignore_case]\n"))
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	cs := p.Contributions["personal_data"]
	if len(cs) != 2 || cs[0].Name != "badge" || cs[0].PersonalData.Kind != "Badge number" || cs[0].PersonalData.IgnoreCase || !cs[1].PersonalData.IgnoreCase {
		t.Fatalf("contributions = %+v", cs)
	}
	var out bytes.Buffer
	previewPersonalData(&out, cs[0])
	if got := out.String(); !strings.Contains(got, "Badge number") || !strings.Contains(got, "BDG-[0-9]{6}") {
		t.Errorf("preview = %q", got)
	}
}

func TestPersonalDataRefuses(t *testing.T) {
	one := func(content string) []core.TreeFile { return []core.TreeFile{tf("personal_data/x.yaml", content)} }
	body := func(kind, pattern, extra string) string {
		return "kind: " + kind + "\ndescription: d.\npattern: '" + pattern + "'\n" + extra
	}
	long := strings.Repeat("a", 301)
	many := func(n int) []core.TreeFile {
		var fs []core.TreeFile
		for i := 0; i < n; i++ {
			fs = append(fs, tf(fmt.Sprintf("personal_data/p%02d.yaml", i), body(fmt.Sprintf("Kind %d", i), fmt.Sprintf("K%dX-[0-9]+", i), "")))
		}
		return fs
	}
	for name, tc := range map[string]struct {
		files []core.TreeFile
		want  string
	}{
		"bad regexp":           {one(body("Bad", "([a-z", "")), "pattern:"},
		"empty match":          {one(body("Empty", "a*", "")), "empty string"},
		"empty match optional": {one(body("Empty", "(?:x)?", "")), "empty string"},
		"too long":             {one(body("Long", long, "")), "at most 300"},
		"empty pattern":        {one(body("None", " ", "")), "non-empty"},
		"named group":          {one(body("Named", "(?P<n>a)b", "")), "named group"},
		"built-in kind":        {one(body("IBAN", "X[0-9]+", "")), "built-in"},
		"built-in kind case":   {one(body("email", "X[0-9]+", "")), "built-in"},
		"kind with a pipe":     {one(body("A | B", "X[0-9]+", "")), "'|'"},
		"kind with a slash":    {one(body("A/B", "X[0-9]+", "")), "'/'"},
		"kind too long":        {one(body(strings.Repeat("k", 61), "X[0-9]+", "")), "at most 60"},
		"unknown flag":         {one(body("Flag", "X[0-9]+", "flags: [multiline]\n")), "unknown flag"},
		"unknown key":          {one(body("Key", "X[0-9]+", "weight: 3\n")), "weight"},
		"two lines of kind":    {one("kind: |\n  a\n  b\ndescription: d.\npattern: 'X[0-9]+'\n"), "kind"},
		"executable":           {[]core.TreeFile{{Path: "personal_data/x.yaml", Content: []byte(goodPD), Executable: true}}, "executable"},
		"wrong extension":      {one2("personal_data/x.yml", goodPD), "personal_data/<name>.yaml"},
		"nested":               {one2("personal_data/a/b.yaml", goodPD), "personal_data/<name>.yaml"},
		"same kind twice":      {[]core.TreeFile{tf("personal_data/a.yaml", goodPD), tf("personal_data/b.yaml", strings.Replace(goodPD, "BDG", "BDX", 1))}, "another file"},
		"33 patterns":          {many(33), "at most 32"},
	} {
		_, probs := readPD(t, tc.files...)
		if !strings.Contains(strings.Join(probs, "\n"), tc.want) {
			t.Errorf("%s: problems %q lack %q", name, probs, tc.want)
		}
	}
	if _, probs := readPD(t, many(32)...); len(probs) != 0 {
		t.Errorf("32 patterns refused: %v", probs)
	}
}

func one2(path, content string) []core.TreeFile { return []core.TreeFile{tf(path, content)} }

// The expression language is RE2: a pattern that backtracks catastrophically in
// other engines scans in linear time here, so a plugin cannot stall a write.
func TestPersonalDataPatternIsLinear(t *testing.T) {
	re, err := CompilePersonalData(`(a+)+$`, false)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("a", 200000) + "b"
	start := time.Now()
	if len(personaldata.Find(text, personaldata.Extra{Kind: "p/x", Re: re})) != 0 {
		t.Fatal("matched")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("scan took %v", d)
	}
}

func TestPersonalDataExtrasQualifyTheKind(t *testing.T) {
	p, probs := readPD(t, tf("personal_data/badge.yaml", goodPD))
	if len(probs) != 0 {
		t.Fatal(probs)
	}
	extras, err := Extras([]*core.Plugin{&p})
	if err != nil || len(extras) != 1 || extras[0].Kind != "team-data/Badge number" {
		t.Fatalf("extras = %+v, %v", extras, err)
	}
	sample := "BDG-" + "123456"
	ms := personaldata.Find("badge "+sample+"\n```\n"+sample+"\n```\n", extras...)
	if len(ms) != 1 || ms[0].Kind != "team-data/Badge number" || ms[0].Line != 1 {
		t.Fatalf("matches = %+v", ms)
	}
	if strings.Contains(fmt.Sprintf("%+v", ms), "123456") {
		t.Fatal("a match holds the value")
	}
}
