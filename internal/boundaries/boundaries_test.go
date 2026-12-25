package boundaries

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const modPath = "github.com/BeppeTemp/cartographer/"

// client packages: what the Compass side of the binary links. None may reach
// the data plane, however far down the import chain.
var client = []string{
	"agents", "artifactsig", "blocktext", "buildid", "client", "clientconfig", "componentproto", "configurator",
	"defaults", "execbit", "feedback", "gitx", "jsonorder", "mcpbridge", "mcpexec", "mcpprobe", "okf", "personaldata", "plugin", "plugin/core", "plugin/starcore",
	"procattr", "provisioning", "provisioning/contract", "repoindex", "safewrite", "secretscan", "settingschema", "skill",
	"skillbundle", "updatecheck", "wsl",
}

// exempt packages are client-side but reach the data plane today; the list only
// shrinks: a package that becomes clean fails the test until it is removed.
var exempt = map[string]string{
	"service":     "imports config, the server's own file, which imports kb",
	"tray":        "calls service.Manager, so it reaches config",
	"plugin/star": "calls service.StateDir, so it reaches config",
}

// serverSide packages are classified on purpose as not client.
var serverSide = []string{
	"audit", "auth", "config", "kb", "lint", "mcpserver", "search", "sqlindex",
	"sops", "graphalgo", "webui", "changelog", "repodocs", "testkbs", "testtree",
	"kbtest", "openapi", "docskb", "gitx/gitxtest", "surveyor", "surveyorconfig", "pluginserver", "atlasext", "branding", "hooks", "kbregistry",
}

var forbidden = []string{"kb", "mcpserver", "search", "graphalgo", "sqlindex", "lint"}

// chain returns the import chain from pkg to a forbidden package, or nil.
func chain(t *testing.T, pkg string) []string { return chainTo(t, pkg, forbidden) }

// chainTo is chain against an explicit list of forbidden packages.
func chainTo(t *testing.T, pkg string, forbidden []string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}\t{{join .Imports \" \"}}", "./internal/"+pkg)
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pkg, err)
	}
	edges := map[string][]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		p, imps, _ := strings.Cut(l, "\t")
		edges[p] = strings.Fields(imps)
	}
	bad := map[string]bool{}
	for _, f := range forbidden {
		bad[modPath+"internal/"+f] = true
	}
	start := modPath + "internal/" + pkg
	prev := map[string]string{start: ""}
	queue := []string{start}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if bad[p] {
			var c []string
			for ; p != ""; p = prev[p] {
				c = append([]string{strings.TrimPrefix(p, modPath)}, c...)
			}
			return c
		}
		for _, n := range edges[p] {
			if _, seen := prev[n]; !seen {
				prev[n] = p
				queue = append(queue, n)
			}
		}
	}
	return nil
}

func TestClientPackagesLinkNoDataPlane(t *testing.T) {
	checked := 0
	for _, pkg := range client {
		checked++
		if c := chain(t, pkg); c != nil {
			t.Errorf("client package internal/%s reaches the data plane: %s", pkg, strings.Join(c, " -> "))
		}
	}
	if checked == 0 {
		t.Fatal("no package checked")
	}
	for pkg, why := range exempt {
		if chain(t, pkg) == nil {
			t.Errorf("internal/%s is exempt (%s) but is clean: remove it from exempt and add it to client", pkg, why)
		}
	}
}

// A package the binary imports must be classified on purpose.
func TestEveryImportedPackageIsClassified(t *testing.T) {
	known := map[string]bool{}
	for _, p := range client {
		known[p] = true
	}
	for p := range exempt {
		known[p] = true
	}
	for _, p := range serverSide {
		known[p] = true
	}
	dir := filepath.Join("..", "..", "cmd", "cartographer")
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			rel, ok := strings.CutPrefix(p, modPath+"internal/")
			if !ok {
				continue
			}
			checked++
			if !known[rel] && !strings.HasPrefix(rel, "surveyor/") {
				t.Errorf("%s imports internal/%s, which is in neither the client, the exempt nor the server-side list of internal/boundaries", filepath.Base(f), rel)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no import checked")
	}
}

// The server links the wire contract of provisioning and the plugin core
// (internal/plugin/core), never the half that writes into other people's home
// directories: provisioning, plugin and mcpbridge (D-new-client-import-firewall,
// D-new-plugin-core). Transitive, like the client firewall: the first hop of the
// chain is named.
func TestServerNeverLinksTheApply(t *testing.T) {
	apply := []string{"provisioning", "plugin", "mcpbridge"}
	for _, pkg := range []string{"mcpserver", "lint", "kb", "config", "audit", "auth", "sqlindex", "search", "surveyor", "surveyorconfig"} {
		if c := chainTo(t, pkg, apply); c != nil {
			t.Errorf("server-side internal/%s reaches the apply half: %s", pkg, strings.Join(c, " -> "))
		}
	}
	if c := chainTo(t, "plugin/core", apply); c != nil {
		t.Errorf("internal/plugin/core reaches the apply half: %s", strings.Join(c, " -> "))
	}
	// The Starlark runtime is server-safe (D-new-surveyor-star-core): the
	// Surveyor links it for its recipes. Package star, which adds the
	// client-only modules, stays exempt above.
	if c := chainTo(t, "plugin/starcore", append([]string{"config", "service"}, apply...)); c != nil {
		t.Errorf("internal/plugin/starcore reaches the apply half or the server's config: %s",
			strings.Join(c, " -> "))
	}
	// The surveyor side of the runtime (recipe() and the verb calls) is what the
	// Surveyor links; it must stay clear of the same things.
	if c := chainTo(t, "plugin/starcore/recipes", append([]string{"config", "service"}, apply...)); c != nil {
		t.Errorf("internal/plugin/starcore/recipes reaches the apply half or the server's config: %s",
			strings.Join(c, " -> "))
	}
	if c := chainTo(t, "provisioning/contract", []string{"kb", "provisioning", "plugin", "mcpbridge"}); c != nil {
		t.Errorf("internal/provisioning/contract reaches the data plane or the apply half: %s", strings.Join(c, " -> "))
	}
}

// The Starlark runtime is a package the server side may link: it is not exempt,
// and every internal package it reaches is classified on purpose as client or
// server side (so a new import in it is a conscious decision, checked against
// the apply half by TestServerNeverLinksTheApply).
func TestStarcoreIsServerSafe(t *testing.T) {
	if _, bad := exempt["plugin/starcore"]; bad {
		t.Error("plugin/starcore is server-safe and must not be on the exempt list")
	}
	known := map[string]bool{"plugin/starcore": true, "plugin/starcore/internal/seam": true}
	for _, p := range client {
		known[p] = true
	}
	for _, p := range serverSide {
		known[p] = true
	}
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./internal/plugin/starcore")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if rel, ok := strings.CutPrefix(p, modPath+"internal/"); ok && !known[rel] {
			t.Errorf("internal/plugin/starcore reaches internal/%s, classified in no list", rel)
		}
	}
}

// startest hands out the test seams of the Starlark runtime (a replaced
// resolver or TLS config, a builtin override): only test files may import it.
func TestStarcoreSeamsAreTestOnly(t *testing.T) {
	root := filepath.Join("..", "..")
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "startest":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		af, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		checked++
		for _, im := range af.Imports {
			if strings.Trim(im.Path.Value, `"`) == modPath+"internal/plugin/starcore/startest" {
				t.Errorf("%s imports startest, which only test files may", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no file checked")
	}
}

// starcore.Replay makes http.request answer from recordings instead of a
// network (D-new-plugin-conformance-kit). It is for `plugin test` alone: a
// Surveyor that set it would poll canned data as if it were live. The runtime
// carries it, the conformance kit sets it, and no other non-test file names
// the identifier (comments excluded).
func TestOnlyThePluginTestKitSetsReplay(t *testing.T) {
	allowed := map[string]bool{
		"internal/plugin/starcore/replay.go":          true,
		"internal/plugin/starcore/call.go":            true,
		"internal/plugin/starcore/http.go":            true,
		"internal/plugin/starcore/recipes/recipes.go": true,
		"internal/surveyor/recipe/recipetest/run.go":  true,
	}
	root := filepath.Join("..", "..")
	checked := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			af, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return nil
			}
			checked++
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			ast.Inspect(af, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "Replay" && !allowed[rel] {
					t.Errorf("%s names Replay, which only the plugin test kit may set", rel)
					return false
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("no file checked")
	}
}

// recipetest is the conformance kit's runner: it builds a recipe with the replay
// answering http.request. The Surveyor must never link it (it would be one call
// from polling recorded data as if it were live): only the `plugin test` command
// and the package itself import it (D-new-plugin-conformance-kit).
func TestOnlyThePluginTestCommandImportsRecipetest(t *testing.T) {
	root := filepath.Join("..", "..")
	checked := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/surveyor/recipe/recipetest/") ||
				(strings.HasPrefix(rel, "cmd/cartographer/plugin_conformance") && !strings.Contains(strings.TrimPrefix(rel, "cmd/cartographer/"), "/")) {
				return nil
			}
			af, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return nil
			}
			checked++
			for _, im := range af.Imports {
				if strings.Trim(im.Path.Value, `"`) == modPath+"internal/surveyor/recipe/recipetest" {
					t.Errorf("%s imports recipetest, which only the plugin test command may", rel)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("no file checked")
	}
}

// StarConfig.Tune hands a call the runtime's test seams (it is how the kit sets
// the replay). A Surveyor that set it would own those seams; the identifier is
// declared in the recipe package, set by the conformance kit and named by no
// other non-test file (comments excluded).
func TestOnlyThePluginTestKitSetsStarConfigTune(t *testing.T) {
	allowed := map[string]bool{
		"internal/surveyor/recipe/starlark.go":       true,
		"internal/surveyor/recipe/recipetest/run.go": true,
	}
	root := filepath.Join("..", "..")
	checked := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			af, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return nil
			}
			checked++
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			ast.Inspect(af, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "Tune" && !allowed[rel] {
					t.Errorf("%s names Tune, which only the plugin test kit may set", rel)
					return false
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("no file checked")
	}
}
