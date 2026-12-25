package mcpexec

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// placeholderDeps resolves placeholders from a map and holds the approval's
// path binding, as the production Deps do from the config.
type placeholderDeps struct {
	*fakeDeps
	regErr  error
	paths   map[string]string // "kind:key" -> resolved path
	binding string
	targets map[string]string
	asked   []string
}

func (p *placeholderDeps) ResolvePlaceholder(_ context.Context, kb, kind, key string) (string, bool) {
	p.asked = append(p.asked, kb+"/"+kind+":"+key)
	v, ok := p.paths[kind+":"+key]
	return v, ok
}

func (p *placeholderDeps) RegistryError(string) error { return p.regErr }

func (p *placeholderDeps) ApprovedPaths(string, string) (string, map[string]string) {
	return p.binding, p.targets
}

const placeholderDesc = `{"type":"stdio","command":"srv","args":["--directory","{{repo:tool-x}}"],"env_literal":{"HOME_DIR":"{{path:data}}"}}`

// approvedPlaceholderDeps approves desc for the paths given.
func approvedPlaceholderDeps(desc string, paths map[string]string) *placeholderDeps {
	entries := map[string]string{}
	spec, _ := contract.ParseMCPServerSpec("svc", []byte(desc))
	for _, id := range contract.MCPPlaceholders(spec) {
		entries[id] = paths[id]
	}
	return &placeholderDeps{fakeDeps: newDeps(desc), paths: paths, binding: contract.PlaceholderBinding(entries), targets: entries}
}

func TestResolveExpandsPlaceholdersOfTheApprovedPaths(t *testing.T) {
	root, data := t.TempDir(), filepath.Join(t.TempDir(), "d")
	d := approvedPlaceholderDeps(placeholderDesc, map[string]string{"repo:tool-x": root, "path:data": data})
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Args) != 2 || l.Args[1] != root || l.Spec.Args[1] != root {
		t.Fatalf("args = %q, want the resolved path", l.Args)
	}
	if v, _ := envOf(l, "HOME_DIR"); v != data {
		t.Fatalf("env_literal = %q", v)
	}
	for _, q := range d.asked {
		if !strings.HasPrefix(q, "kb-a/") {
			t.Errorf("resolved outside the descriptor's KB: %q", q)
		}
	}
}

func TestResolveRefusesAnUnresolvedPlaceholder(t *testing.T) {
	d := approvedPlaceholderDeps(placeholderDesc, map[string]string{"path:data": "/x"})
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "repo:tool-x") || !strings.Contains(err.Error(), "paths list") {
		t.Fatalf("err = %v, want the unresolved key named", err)
	}
	// AC-missing-local-path-5
	for _, want := range []string{"`cartographer paths set repo:tool-x \"<folder>\"`", "`cartographer sync`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}

// Past three keys the refusal names them all and prints the first three commands.
func TestResolvePrintsTheCommandsOfTheFirstThreeKeys(t *testing.T) {
	desc := `{"type":"stdio","command":"srv","args":["{{path:a}}","{{path:b}}","{{path:c}}","{{path:d}}"]}`
	_, err := Resolve(context.Background(), approvedPlaceholderDeps(desc, map[string]string{}), "kb-a/svc")
	if err == nil {
		t.Fatal("a launch with four unresolved keys started")
	}
	// AC-missing-local-path-5
	for _, want := range []string{"path:d", "paths list", "paths set path:a \"<folder>\"", "paths set path:b \"<folder>\"", "paths set path:c \"<folder>\""} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "paths set path:d") {
		t.Errorf("err = %v, want no command for the fourth key", err)
	}
}

// A key outside the grammar gets no `paths set`, which would refuse it.
func TestResolveAsksToRenameAnInvalidKey(t *testing.T) {
	desc := strings.ReplaceAll(placeholderDesc, "path:data", "path:a|b")
	d := approvedPlaceholderDeps(desc, map[string]string{"repo:tool-x": t.TempDir()})
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), `rename the key "path:a|b" in the KB`) || strings.Contains(err.Error(), "paths set") {
		t.Fatalf("err = %v, want the advice to rename the key", err)
	}
}

func TestResolveRefusesAResolutionThatMovedSinceTheApproval(t *testing.T) {
	root, data := t.TempDir(), t.TempDir()
	d := approvedPlaceholderDeps(placeholderDesc, map[string]string{"repo:tool-x": root, "path:data": data})
	moved := t.TempDir()
	d.paths = map[string]string{"repo:tool-x": moved, "path:data": data}
	d.secretHit = 0
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil {
		t.Fatal("a launch under a moved resolution started")
	}
	for _, want := range []string{"repo:tool-x", root + " -> " + moved, "cartographer approve mcp svc --kb kb-a"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}

func TestResolveRefusesAnApprovalThatBoundNoPaths(t *testing.T) {
	d := approvedPlaceholderDeps(placeholderDesc, map[string]string{"repo:tool-x": t.TempDir(), "path:data": t.TempDir()})
	d.binding, d.targets = "", nil
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "approve again") {
		t.Fatalf("err = %v, want a request to approve again", err)
	}
	// A descriptor that cites none needs no binding, and a Deps with no resolver is enough.
	if _, err := Resolve(context.Background(), newDeps(stdioDesc), "kb-a/svc"); err != nil {
		t.Fatal(err)
	}
}

// Nothing is fetched from the server for a launch that is refused.
func TestResolveRefusedPlaceholdersReadNoSecret(t *testing.T) {
	desc := `{"type":"stdio","command":"srv","args":["{{path:data}}"],"env":{"T":"${secret:svc#TOKEN}"}}`
	d := approvedPlaceholderDeps(desc, map[string]string{"path:data": "/a"})
	d.paths = map[string]string{"path:data": "/b"}
	d.secrets = map[string]string{"svc#TOKEN": "v"}
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("moved resolution launched")
	}
	if d.secretHit != 0 {
		t.Errorf("a refused launch resolved %d secret(s)", d.secretHit)
	}
}

func TestResolveRefusesAnExpandedValueThatBreaksTheRules(t *testing.T) {
	d := approvedPlaceholderDeps(`{"type":"stdio","command":"{{path:bin}}"}`, map[string]string{"path:bin": "relative/bin"})
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("a command resolving to a relative path started")
	}
	d = approvedPlaceholderDeps(`{"type":"stdio","command":"srv","env_literal":{"D":"{{path:d}}"}}`, map[string]string{"path:d": "a${HOME}b"})
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("an env_literal resolving to a ${ reference started")
	}
}

func TestResolveLeavesAnHTTPDescriptorsURLAlone(t *testing.T) {
	desc := `{"type":"http","url":"https://x.example.com/{{path:a}}"}`
	l, err := Resolve(context.Background(), newDeps(desc), "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if l.URL != "https://x.example.com/{{path:a}}" {
		t.Fatalf("url = %q", l.URL)
	}
}

func TestResolveUnescapesAnEscapedPlaceholderThatCitesNoRealOne(t *testing.T) {
	d := newDeps(`{"type":"stdio","command":"srv","args":["{{\\repo:x}}"]}`)
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Args) != 1 || l.Args[0] != "{{repo:x}}" {
		t.Fatalf("args = %q, want the unescaped text", l.Args)
	}
}

func TestResolveNamesAFailedRegistryPull(t *testing.T) {
	d := approvedPlaceholderDeps(placeholderDesc, map[string]string{"path:data": "/x"})
	d.regErr = errors.New("server down")
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "paths.yaml could not be read") || !strings.Contains(err.Error(), "server down") {
		t.Fatalf("err = %v", err)
	}
}
