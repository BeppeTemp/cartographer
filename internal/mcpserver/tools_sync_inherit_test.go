package mcpserver

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// inhFixture is a relFixture whose servers sign with one key per KB and can
// look up each other's keys, as serve.go wires them.
type inhFixture struct {
	*relFixture
	keys map[string]ed25519.PrivateKey
}

func newInhFixture(t *testing.T, names []string, deps map[string][][2]string, fresh ...string) *inhFixture {
	t.Helper()
	f := &inhFixture{relFixture: newRelFixture(t, names, deps, fresh...), keys: map[string]ed25519.PrivateKey{}}
	for _, n := range names {
		seed := sha256.Sum256([]byte("inherit-test-" + n))
		f.keys[n] = ed25519.NewKeyFromSeed(seed[:])
	}
	for _, n := range names {
		s := New("test")
		RegisterKBTools(s, f.byName[n], Deps{BundleFS: fstest.MapFS{}, ArtifactSigner: f.keys[n], SignerFor: func(x string) ed25519.PrivateKey { return f.keys[x] }})
		f.srv[n] = s
	}
	f.warm()
	return f
}

// warm reads what a request reads an unreadable KB from (kb.PeekRelations).
func (f *inhFixture) warm() {
	for _, k := range f.byName {
		k.WarmRelations()
	}
}

// commitFile writes rel under the KB's root and commits it (a tracked file).
func commitFile(t *testing.T, k *kb.KB, rel, content string) {
	t.Helper()
	p := filepath.Join(k.Root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	relGit(t, k, "add", "-A")
	relGit(t, k, "commit", "-q", "-m", "add "+rel)
	relGit(t, k, "update-ref", "refs/remotes/origin/main", "HEAD")
	// A write ends in WithGitLock, which makes the next relations read look at
	// git again; the commit above went around it.
	if err := k.WithGitLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	k.WarmRelations()
}

func setDescent(t *testing.T, k *kb.KB, deps, descent string) {
	t.Helper()
	commitFile(t, k, kb.SettingsFile, deps+"descent: "+descent+"\n")
}

const markedSkill = "---\nname: shared\ndescription: A skill the ancestor hands down.\ninherit: true\n---\nBody of the shared skill.\n"
const plainSkill = "---\nname: private\ndescription: A skill that stays in its KB.\n---\nBody of the private skill.\n"

type pulled struct {
	Revision    string `json:"revision"`
	Inheritance struct {
		Ancestors []struct {
			Name      string   `json:"name"`
			Mode      string   `json:"mode"`
			Parents   []string `json:"parents"`
			Artifacts []struct {
				Kind      string                 `json:"kind"`
				Name      string                 `json:"name"`
				Source    string                 `json:"source"`
				Signature *artifactsig.Signature `json:"signature"`
				Files     []struct {
					Path       string `json:"path"`
					ContentB64 string `json:"content_b64"`
				} `json:"files"`
				ContentHash string `json:"content_hash"`
				Version     string `json:"version"`
			} `json:"artifacts"`
		} `json:"ancestors"`
	} `json:"inheritance"`
	Raw map[string]json.RawMessage `json:"-"`
}

func (f *inhFixture) pull(t *testing.T, ctx context.Context, name string) (pulled, string) {
	t.Helper()
	text, isErr := callJSON(t, f.srv[name], ctx, "sync_pull", `{}`)
	if isErr {
		t.Fatalf("sync_pull: %s", text)
	}
	var p pulled
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text), &p.Raw); err != nil {
		t.Fatal(err)
	}
	return p, text
}

// projectedFixture: kb-self -> kb-b -> kb-a, kb-a projecting, with a marked and
// an unmarked skill; the caller reads kb-self and kb-b.
func projectedFixture(t *testing.T) *inhFixture {
	f := newInhFixture(t, []string{"kb-self", "kb-b", "kb-a"}, map[string][][2]string{
		"kb-self": {{"kb-b", "kb-b"}},
		"kb-b":    {{"kb-a", "kb-a"}},
	})
	setDescent(t, f.byName["kb-a"], "", "projected")
	commitFile(t, f.byName["kb-a"], "skills/shared/SKILL.md", markedSkill)
	commitFile(t, f.byName["kb-a"], "skills/private/SKILL.md", plainSkill)
	return f
}

// AC-kb-inheritance-7
func TestSyncPullInheritance(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	p, text := f.pull(t, readsOnly("kb-self", "kb-b"), "kb-self")
	if len(p.Inheritance.Ancestors) != 2 {
		t.Fatalf("ancestors: %s", text)
	}
	b, a := p.Inheritance.Ancestors[0], p.Inheritance.Ancestors[1]
	if b.Name != "kb-b" || b.Mode != "full" || len(b.Artifacts) != 0 {
		t.Fatalf("kb-b: %+v", b)
	}
	if a.Name != "kb-a" || a.Mode != "projected" || len(a.Parents) != 1 || a.Parents[0] != "kb-b" {
		t.Fatalf("kb-a: %+v", a)
	}
	got := map[string]bool{}
	for _, art := range a.Artifacts {
		got[art.Kind+"/"+art.Name] = true
		if art.Source != "kb:kb-a" {
			t.Errorf("%s/%s source %q", art.Kind, art.Name, art.Source)
		}
		// Signed by the ancestor, never by the KB that is pulled.
		if art.Signature == nil {
			t.Fatalf("%s/%s unsigned", art.Kind, art.Name)
		}
		id := artifactsig.Identity{Source: art.Source, Kind: art.Kind, Name: art.Name, Version: art.Version, ContentHash: art.ContentHash}
		if err := artifactsig.Verify(f.keys["kb-a"].Public().(ed25519.PublicKey), id, art.Signature); err != nil {
			t.Errorf("%s/%s not signed by kb-a: %v", art.Kind, art.Name, err)
		}
		if artifactsig.Verify(f.keys["kb-self"].Public().(ed25519.PublicKey), id, art.Signature) == nil {
			t.Errorf("%s/%s verifies against the pulled KB's key", art.Kind, art.Name)
		}
	}
	if len(got) != 2 || !got["skill/shared"] || !got["instructions/kb-a"] {
		t.Fatalf("projected artifacts: %v", got)
	}
	// The fields an older client reads stay: no artifact of kb-a at the top level.
	var top []struct{ Source string }
	if err := json.Unmarshal(p.Raw["artifacts"], &top); err != nil {
		t.Fatal(err)
	}
	for _, art := range top {
		if art.Source == "kb:kb-a" {
			t.Fatalf("a projected artifact leaked into artifacts: %s", p.Raw["artifacts"])
		}
	}
	// Empty when there is none, present like relations.
	q, qtext := f.pull(t, readsOnly("kb-a"), "kb-a")
	if len(q.Inheritance.Ancestors) != 0 || !strings.Contains(qtext, `"inheritance":{"ancestors":[]}`) {
		t.Fatalf("a KB with no ancestor: %s", qtext)
	}
}

// AC-kb-inheritance-8
func TestSyncPullProjectionDiscloses(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	ctx := readsOnly("kb-self", "kb-b")
	_, before := f.pull(t, ctx, "kb-self")

	a := f.byName["kb-a"]
	commitFile(t, a, "data/notes/secret-page.md", "---\ntitle: Secret page\n---\nBody.\n")
	commitFile(t, a, "skills/another-private/SKILL.md", strings.Replace(plainSkill, "name: private", "name: another-private", 1))
	commitFile(t, a, "agents/spy.md", "---\nname: spy\ndescription: An agent.\n---\nDo things.\n")
	commitFile(t, a, "hooks/h1/hook.json", `{"event":"SessionStart","command":"true"}`)
	_, after := f.pull(t, ctx, "kb-self")
	if before != after {
		t.Fatalf("the response moved with kb-a's pages, archives, unmarked skills, agents and hooks:\n%s\n%s", before, after)
	}
	for _, leak := range []string{"secret-page", "Secret page", "another-private", "spy", "notes"} {
		if strings.Contains(after, leak) {
			t.Errorf("the response names %q of kb-a", leak)
		}
	}

	// With descent: full the response equals the one with kb-a absent.
	setDescent(t, a, "", "full")
	_, full := f.pull(t, ctx, "kb-self")
	absent := newInhFixture(t, []string{"kb-self", "kb-b"}, map[string][][2]string{
		"kb-self": {{"kb-b", "kb-b"}},
		"kb-b":    {{"kb-a", "kb-a"}},
	})
	_, gone := absent.pull(t, ctx, "kb-self")
	if full != gone {
		t.Fatalf("descent: full differs from kb-a absent:\n%s\n%s", full, gone)
	}
}

// One projected ancestor reached through two carrier KBs (kb-self and kb-b)
// is one artifact: the same content hash and signature, which is what the
// client's "same ancestor from two carriers" check requires.
func TestSyncPullProjectedAncestorIsCarrierIndependent(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	commitFile(t, f.byName["kb-a"], "instructions.md", "<!-- cartographer: rules: locked -->\nAlways be kind.\n")
	ctx := readsOnly("kb-self", "kb-b")
	instr := func(carrier string) (string, string, string) {
		p, text := f.pull(t, ctx, carrier)
		for _, an := range p.Inheritance.Ancestors {
			if an.Name != "kb-a" {
				continue
			}
			for _, art := range an.Artifacts {
				if art.Kind != "instructions" {
					continue
				}
				if art.Signature == nil {
					t.Fatalf("%s: unsigned", carrier)
				}
				var content string
				for _, fl := range art.Files {
					raw, err := base64.StdEncoding.DecodeString(fl.ContentB64)
					if err != nil {
						t.Fatal(err)
					}
					content += string(raw)
				}
				return art.ContentHash, art.Signature.Value, content
			}
		}
		t.Fatalf("%s: no projected instructions of kb-a: %s", carrier, text)
		return "", "", ""
	}
	h1, s1, c1 := instr("kb-self")
	h2, s2, c2 := instr("kb-b")
	if h1 != h2 || s1 != s2 {
		t.Fatalf("kb-a's instructions differ by carrier:\n%s\n%s", c1, c2)
	}
	// The fixture's roots share one base name, which is what the server takes
	// for a KB's name, so the text is pinned whole: the ancestor is named, a
	// carrier never is.
	const want = "KB is an ancestor KB: its rules and the skills it marks as inheritable reach you through the KBs that depend on it (kb_guide)."
	if !strings.Contains(c1, want) || strings.Contains(c1, "ancestor of the") {
		t.Errorf("the projected text names a carrier:\n%s", c1)
	}
}

// AC-kb-inheritance-9
func TestSyncPullRevisionFollowsProjection(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	ctx := readsOnly("kb-self", "kb-b")
	revs := func() (string, string) {
		p, _ := f.pull(t, ctx, "kb-self")
		text, isErr := callJSON(t, f.srv["kb-self"], ctx, "sync_check", `{}`)
		if isErr {
			t.Fatalf("sync_check: %s", text)
		}
		var c struct {
			Revision string `json:"revision"`
		}
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			t.Fatal(err)
		}
		return p.Revision, c.Revision
	}
	pull0, check0 := revs()
	if pull0 != check0 {
		t.Fatalf("pull %s and check %s disagree", pull0, check0)
	}
	commitFile(t, f.byName["kb-a"], "skills/shared/SKILL.md", markedSkill+"A new line.\n")
	pull1, check1 := revs()
	if pull1 == pull0 || check1 == check0 || pull1 != check1 {
		t.Fatalf("a projected skill's change must move both revisions alike: %s %s -> %s %s", pull0, check0, pull1, check1)
	}
	// An unmarked skill is not projected: its change moves nothing.
	commitFile(t, f.byName["kb-a"], "skills/private/SKILL.md", plainSkill+"More.\n")
	if pull2, check2 := revs(); pull2 != pull1 || check2 != check1 {
		t.Fatalf("an unmarked skill moved the revision")
	}
}

// A chain that cannot be read is never an empty chain: the field is replaced by
// inheritance_unavailable and one fixed line, and the artifacts are still served.
func TestSyncPullChainUnavailableOnTheServer(t *testing.T) {
	t.Parallel()
	f := newInhFixture(t, []string{"kb-self", "kb-b"}, map[string][][2]string{"kb-self": {{"kb-b", "kb-b"}}}, "kb-self")
	p, text := f.pull(t, readsOnly("kb-self", "kb-b"), "kb-self")
	if _, has := p.Raw["inheritance"]; has {
		t.Fatalf("inheritance present while the chain is unreadable: %s", text)
	}
	if string(p.Raw["inheritance_unavailable"]) != "true" || !strings.Contains(text, inheritanceUnavailableIssue) {
		t.Fatalf("want inheritance_unavailable and its issue line: %s", text)
	}
	if _, has := p.Raw["artifacts"]; !has {
		t.Fatalf("artifacts must still be served")
	}
}

// An isolated reader of a descendant gets no ancestor outside its set from
// sync_pull, projected ones included, and sync_check's revision hashes none.
func TestSyncPullIsolatedDropsAncestorsOutsideTheSet(t *testing.T) {
	t.Parallel()
	f := projectedFixture(t)
	isolated := func(set ...string) context.Context {
		return withRoutedSet(withIsolated(readsOnly("kb-self", "kb-b")), set)
	}
	check := func(ctx context.Context) string {
		text, isErr := callJSON(t, f.srv["kb-self"], ctx, "sync_check", `{}`)
		if isErr {
			t.Fatalf("sync_check: %s", text)
		}
		var c struct {
			Revision string `json:"revision"`
		}
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			t.Fatal(err)
		}
		return c.Revision
	}
	// Without isolated the projected kb-a is in the chain (the test has teeth).
	if _, text := f.pull(t, readsOnly("kb-self", "kb-b"), "kb-self"); !strings.Contains(text, `"kb-a"`) {
		t.Fatalf("the open pull lost its projected ancestor: %s", text)
	}
	ctx := isolated("kb-self")
	p, text := f.pull(t, ctx, "kb-self")
	if len(p.Inheritance.Ancestors) != 0 || strings.Contains(text, "kb-a") || strings.Contains(text, "kb-b") {
		t.Fatalf("an isolated pull names an ancestor outside its set: %s", text)
	}
	rev0 := check(ctx)
	if p.Revision != rev0 {
		t.Fatalf("pull %s and check %s disagree", p.Revision, rev0)
	}
	// What an out-of-set projection hands down moves nothing.
	commitFile(t, f.byName["kb-a"], "skills/shared/SKILL.md", markedSkill+"A new line.\n")
	if rev1 := check(ctx); rev1 != rev0 {
		t.Fatalf("an out-of-set projected skill moved the isolated revision")
	}
	// kb-b in the set stays, and its parent kb-a is not named.
	p2, text2 := f.pull(t, isolated("kb-self", "kb-b"), "kb-self")
	if len(p2.Inheritance.Ancestors) != 1 || p2.Inheritance.Ancestors[0].Name != "kb-b" || strings.Contains(text2, "kb-a") {
		t.Fatalf("an isolated pull with kb-b in its set: %s", text2)
	}
}
