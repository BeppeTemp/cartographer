package atlasext

import (
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// The page family: page/ holds the static files of the plugin's own Atlas
// page. Unlike views/ and apps/ it is code: the Atlas serves it on an opaque
// origin (a sandbox CSP on every response), never on its own, and only when the
// pin says atlas_page: true. Loading judges the files alone.

const (
	// PageEntry is the document the Atlas frames.
	PageEntry = "index.html"
	// MaxPageFiles and MaxPageBytes bound one page.
	MaxPageFiles = 200
	MaxPageBytes = 4 << 20
)

// pageTypes is the extension allowlist, with the content type each file is
// served as: a type never comes from the plugin or from sniffing.
var pageTypes = map[string]string{
	"html": "text/html; charset=utf-8",
	"css":  "text/css; charset=utf-8",
	// No mjs and no web font: an opaque origin fetches a module script and a
	// font in CORS mode, which this route never answers.
	"js":   "text/javascript; charset=utf-8",
	"json": "application/json",
	"txt":  "text/plain; charset=utf-8",
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
	"svg":  "image/svg+xml",
	"ico":  "image/x-icon",
}

// PageContentType is the content type a page file is served with, and false
// for an extension the family does not admit.
func PageContentType(name string) (string, bool) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	t, ok := pageTypes[ext]
	return t, ok
}

func init() {
	core.Register(core.Point{Dir: "page", Side: core.SideAtlas, Load: loadPage, Preview: previewPage})
}

// loadPage turns page/ into one contribution, named "page", whose files are
// relative to page/.
func loadPage(files []core.TreeFile) ([]core.Contribution, []string) {
	if len(files) == 0 {
		return nil, nil
	}
	var problems []string
	var out []contract.ArtifactFile
	total, entry := 0, false
	for _, f := range files {
		rel := strings.TrimPrefix(f.Path, "page/")
		if _, ok := PageContentType(rel); !ok {
			problems = append(problems, fmt.Sprintf("%s: extension not admitted in page/ (admitted: %s)", f.Path, admittedPageExts()))
			continue
		}
		if f.Executable {
			problems = append(problems, f.Path+": a page file is never executable")
			continue
		}
		entry = entry || rel == PageEntry
		total += len(f.Content)
		out = append(out, contract.ArtifactFile{Path: rel, Content: f.Content})
	}
	if !entry {
		problems = append(problems, "page/"+PageEntry+": missing (the document the Atlas frames)")
	}
	if len(files) > MaxPageFiles {
		problems = append(problems, fmt.Sprintf("page/: %d files, over the %d cap", len(files), MaxPageFiles))
	}
	if total > MaxPageBytes {
		problems = append(problems, fmt.Sprintf("page/: %d bytes, over the %d cap", total, MaxPageBytes))
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, problems
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return []core.Contribution{{Point: "page", Kind: "page", Name: "page", Files: out}}, nil
}

func admittedPageExts() string {
	exts := make([]string, 0, len(pageTypes))
	for e := range pageTypes {
		exts = append(exts, e)
	}
	sort.Strings(exts)
	return strings.Join(exts, ", ")
}

func previewPage(w io.Writer, c core.Contribution) {
	fmt.Fprintf(w, "page: %d files, runs in the Atlas sandboxed (opaque origin, no network, no session); "+
		"served only with the pin's atlas_page: true; calls only this plugin's atlas=True read-only tools\n", len(c.Files))
}
