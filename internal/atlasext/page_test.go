package atlasext

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

func pageFiles(paths ...string) []core.TreeFile {
	var out []core.TreeFile
	for _, p := range paths {
		out = append(out, core.TreeFile{Path: p, Content: []byte("x")})
	}
	return out
}

func TestLoadPage(t *testing.T) {
	cs, probs := loadPage(pageFiles("page/index.html", "page/js/app.js", "page/style.css"))
	if len(probs) > 0 || len(cs) != 1 {
		t.Fatalf("%v %v", cs, probs)
	}
	c := cs[0]
	if c.Point != "page" || c.Name != "page" || len(c.Files) != 3 || c.Files[0].Path != "index.html" || c.Files[1].Path != "js/app.js" {
		t.Errorf("contribution %+v", c)
	}
	if cs, probs := loadPage(nil); cs != nil || probs != nil {
		t.Errorf("no page/: %v %v", cs, probs)
	}
}

func TestLoadPageProblems(t *testing.T) {
	many := []string{"page/index.html"}
	for i := 0; i < MaxPageFiles; i++ {
		many = append(many, "page/f"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+".js")
	}
	big := pageFiles("page/index.html")
	big[0].Content = make([]byte, MaxPageBytes+1)
	exe := pageFiles("page/index.html", "page/run.js")
	exe[1].Executable = true
	for name, c := range map[string]struct {
		files []core.TreeFile
		want  string
	}{
		"no entry":       {pageFiles("page/app.js"), "page/index.html: missing"},
		"an extension":   {pageFiles("page/index.html", "page/tool.wasm"), "page/tool.wasm: extension not admitted"},
		"no extension":   {pageFiles("page/index.html", "page/Makefile"), "page/Makefile: extension not admitted"},
		"an executable":  {exe, "page/run.js: a page file is never executable"},
		"too many files": {pageFiles(many...), "files, over the 200 cap"},
		"too many bytes": {big, "bytes, over the"},
	} {
		cs, probs := loadPage(c.files)
		if cs != nil || !strings.Contains(strings.Join(probs, "\n"), c.want) {
			t.Errorf("%s: %v %v, want %q", name, cs, probs, c.want)
		}
	}
}

// A content type comes from the extension, case-insensitively, never from the content.
func TestPageContentType(t *testing.T) {
	for name, want := range map[string]string{"a.JS": "text/javascript; charset=utf-8", "index.html": "text/html; charset=utf-8", "f.svg": "image/svg+xml"} {
		if got, ok := PageContentType(name); !ok || got != want {
			t.Errorf("%s: %q %v", name, got, ok)
		}
	}
	for _, name := range []string{"x.exe", "x", ".htaccess", "x.html.php", "m.mjs", "f.woff2"} {
		if _, ok := PageContentType(name); ok {
			t.Errorf("%s: admitted", name)
		}
	}
}
