package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// pullFixture is one server: its KBs, one skill each, and what it was sent.
type pullFixture struct {
	url  string
	mu   sync.Mutex
	seen []string // "<path> <Authorization>"
	// skill prefixes the artifact names; instructions adds a KB section.
	skill        string
	instructions bool
	down         bool
	// unlisted leaves kbs out of /health; skipped KBs could not be mounted.
	unlisted bool
	kbs      []string
	skipped  []string
}

func newPullFixture(t *testing.T, key ed25519.PrivateKey, kbs ...string) *pullFixture {
	t.Helper()
	f := &pullFixture{skill: "tool", kbs: kbs}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		down, unlisted, kbs, skipped := f.down, f.unlisted, f.kbs, f.skipped
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/health" {
			list, skip := []map[string]string{}, []map[string]string{}
			for _, kb := range kbs {
				list = append(list, map[string]string{"name": kb})
			}
			for _, kb := range skipped {
				skip = append(skip, map[string]string{"name": kb, "reason": "broken"})
			}
			health := map[string]any{"status": "ok", "version": "test", "kbs": list, "skipped_kbs": skip}
			if unlisted {
				delete(health, "kbs")
			}
			_ = json.NewEncoder(w).Encode(health)
			return
		}
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		kb := r.URL.Query().Get("kb")
		content := []byte("---\nname: tool-" + kb + "\n---\n" + f.url + "\n")
		a := contract.Artifact{Kind: "skill", Name: f.skill + "-" + kb, Source: "kb:" + kb,
			Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: content}}}
		a.ContentHash = provisioning.ContentHashFiles(a.Files)
		wire := map[string]any{"kind": a.Kind, "name": a.Name, "source": a.Source, "content_hash": a.ContentHash,
			"files": []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(content)}}}
		if key != nil {
			sig, err := artifactsig.Sign(key, artifactsig.Identity{Source: a.Source, Kind: a.Kind, Name: a.Name, ContentHash: a.ContentHash})
			if err != nil {
				t.Error(err)
			}
			wire["signature"] = sig
		}
		arts := []any{wire}
		if f.instructions {
			body := []byte("Read " + f.skill + " notes.\n")
			files := []contract.ArtifactFile{{Path: "instructions.md", Content: body}}
			arts = append(arts, map[string]any{"kind": "instructions", "name": kb, "source": "kb:" + kb, "content_hash": provisioning.ContentHashFiles(files),
				"files": []map[string]any{{"path": "instructions.md", "content_b64": base64.StdEncoding.EncodeToString(body)}}})
		}
		text, _ := json.Marshal(map[string]any{"artifacts": arts})
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}}})
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *pullFixture) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func twoServers(a, b *pullFixture) *clientconfig.Config {
	cfg := &clientconfig.Config{Servers: []clientconfig.Server{
		{Name: "s1", URL: a.url, Auth: true, Token: "token-one"},
		{Name: "s2", URL: b.url, Auth: true, Token: "token-two"},
	}}
	cfg.ServerName, cfg.ServerURL, cfg.Auth, cfg.Token = "s1", a.url, true, "token-one"
	return cfg
}

// AC-client-multi-server-15
func TestPullCandidates_TokenGoesToItsServerOnly(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	cfg := twoServers(a, b)
	if _, failed, err := pullServers(cfg, cfg.ServerNames(), nil, nil); err != nil || len(failed) > 0 {
		t.Fatal(err, failed)
	}
	for _, c := range []struct {
		f     *pullFixture
		other string
	}{{a, "token-two"}, {b, "token-one"}} {
		for _, line := range c.f.seen {
			if strings.Contains(line, c.other) {
				t.Errorf("saw the other server's token: %q", line)
			}
		}
		// The first request of a server is the anonymous /health probe.
		if len(c.f.seen) == 0 || c.f.seen[0] != "/health " {
			t.Errorf("requests = %q, want an anonymous /health first", c.f.seen)
		}
	}
}

func TestPullCandidates_TwoServersMergeQualified(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared", "only-a"), newPullFixture(t, nil, "shared")
	cfg := twoServers(a, b)
	cs, failed, err := pullServers(cfg, cfg.ServerNames(), nil, nil)
	if err != nil || len(failed) > 0 {
		t.Fatal(err, failed)
	}
	for _, name := range []string{"s1/shared", "s2/shared", "only-a"} {
		if len(cs.Named[name]) != 1 || cs.Named[name][0].Source != "kb:"+name {
			t.Errorf("Named[%q] = %+v", name, cs.Named[name])
		}
	}
	if len(cs.Named) != 3 {
		t.Errorf("Named has %d KBs, want 3", len(cs.Named))
	}
}

// AC-client-multi-server-25
func TestSync_SignedKBStampsQualifiedAfterVerify(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a, b := newPullFixture(t, key, "shared", "only-a"), newPullFixture(t, key, "shared")
	cfg := twoServers(a, b)
	cs, _, err := pullServers(cfg, cfg.ServerNames(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	pins := map[string][]ed25519.PublicKey{"shared": {pub}, "only-a": {pub}}
	var arts []contract.Artifact
	for _, name := range []string{"s1/shared", "only-a"} {
		arts = append(arts, cs.Named[name]...)
	}
	got, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, cs.Qualified)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"kb:s1/shared", "kb:only-a"} {
		v := got.Artifacts[i]
		if v.Source != want || !v.Signed || v.ContentHash != provisioning.ContentHashFiles(v.Files) {
			t.Errorf("artifact %d = source %q signed %v", i, v.Source, v.Signed)
		}
	}
	// A pin under the qualified name wins over the bare one.
	pins["s1/shared"] = []ed25519.PublicKey{other}
	if _, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, cs.Qualified); err == nil {
		t.Error("the qualified pin did not win")
	}
	delete(pins, "s1/shared")
	pins["s1/only-a"] = []ed25519.PublicKey{other}
	if _, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, cs.Qualified); err == nil {
		t.Error("the qualified pin of a KB that does not collide was ignored")
	}
}

// AC-client-multi-server-17
func TestQualifiedKBNameNeverBecomesPathSeparator(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared")
	cfg := twoServers(a, b)
	cs, _, err := pullServers(cfg, cfg.ServerNames(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := verifiedManifest(contract.MergeArtifacts(cs.Named["s1/shared"]), nil, cs.Qualified)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := provisioning.Apply(m, provisioning.ApplyOptions{BaseDir: dir, Provider: "claude-code", Lock: provisioning.Lock{}}); err != nil {
		t.Fatal(err)
	}
	var files int
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(p string) bool { return p == "s1" || p == "shared" }) {
			t.Errorf("a KB name became a path component: %s", rel)
		}
		if !d.IsDir() {
			files++
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("nothing was written (%v)", err)
	}
}

// fleetSync connects claude to both fixtures and returns a function that runs
// one sync as a fresh process would.
func fleetSync(t *testing.T, a, b *pullFixture) (string, func() (string, error)) {
	t.Helper()
	a.instructions, b.instructions = true, true
	dir := t.TempDir()
	cfg := twoServers(a, b)
	cfg.Agents = []string{"claude"}
	cfg.Servers[0].Auth, cfg.Servers[1].Auth, cfg.Auth = false, false, false
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir, func() (string, error) {
		cfg, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_, err = runSync(dir, cfg, syncOptions{Streams: syncStreams{Out: &out, Err: &out}})
		return out.String(), err
	}
}

func readAll(t *testing.T, dir string) string {
	t.Helper()
	files := treeSnapshot(t, dir)
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		b.WriteString("== " + name + "\n" + files[name] + "\n")
	}
	return b.String()
}

func wantAll(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

// AC-client-multi-server-11
func TestSync_TwoServersDistinctKBsBareNames(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	got := readAll(t, dir)
	wantAll(t, got, `"s1"`, `"s2"`, "kb:kb-a", "kb:kb-b", "tool-kb-a", "tool-kb-b")
	if strings.Contains(got, "s1/kb-a") {
		t.Errorf("a distinct name was qualified:\n%s", got)
	}
	// A second run changes nothing.
	if out, err := run(); err != nil || readAll(t, dir) != got {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

// AC-client-multi-server-12
func TestSync_TwoServersSameKBNameQualified(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared", "kb-a"), newPullFixture(t, nil, "shared")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	got := readAll(t, dir)
	wantAll(t, got, `"s1-shared"`, `"s2"`)
	wantAll(t, strings.Join(managedSet(t, dir), "\n"), "kb:s1/shared", "kb:s2/shared", "kb:kb-a")
	wantAll(t, readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md")), "s1/shared", "s2/shared", "kb-a")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	known := mergedKnownKBs(cfg)
	slices.Sort(known)
	if want := []string{"kb-a", "s1/shared", "s2/shared"}; !slices.Equal(known, want) {
		t.Errorf("known_kbs = %q, want %q", known, want)
	}
	if strings.Contains(got, "s1/kb-a") {
		t.Errorf("a name served once was qualified:\n%s", got)
	}
}

// AC-client-multi-server-13
func TestSync_SecondServerDownHoldsItsState(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	beforeFiles, managed := treeSnapshot(t, dir), managedSet(t, dir)
	b.mu.Lock()
	b.down = true
	b.mu.Unlock()
	out, err := run()
	var partial partialSyncError
	if !errors.As(err, &partial) || !slices.Equal(partial.Unreachable, []string{"s2"}) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	wantAll(t, out, "[s2] unreachable: its KBs are held as they were")
	after := readAll(t, dir)
	wantAll(t, after, `"s2"`, "kb:kb-b", "tool-kb-b/SKILL.md")
	// Every file is as it was. The lock lists the held entries after the pulled
	// ones and records the revision of the pull, as for one held KB.
	now := treeSnapshot(t, dir)
	for name, was := range beforeFiles {
		if filepath.Base(name) != provisioning.LockFileName && now[name] != was {
			t.Errorf("a held server changed %s:\nBEFORE\n%s\nAFTER\n%s", name, was, now[name])
		}
	}
	if got := managedSet(t, dir); !slices.Equal(got, managed) {
		t.Errorf("lock entries = %q, want %q", got, managed)
	}

	a.mu.Lock()
	a.down = true
	a.mu.Unlock()
	if out, err := run(); err == nil || readAll(t, dir) != after {
		t.Errorf("with every server down: %v\n%s", err, out)
	}
}

// AC-client-multi-server-14
func TestSync_BareBindingBecomesAmbiguousIsHeld(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"shared"}, KBsSet: true}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	before, managed := treeSnapshot(t, dir), managedSet(t, dir)
	b.set(func() { b.kbs = []string{"shared"} })
	out, err := run()
	if err == nil {
		t.Fatalf("the run succeeded:\n%s", out)
	}
	wantAll(t, out+err.Error(), `KB "shared" is now served by s1 and s2: bind s1/shared or s2/shared`)
	now := treeSnapshot(t, dir)
	for name, was := range before {
		// The provider's files and entries stay; only the caches move.
		if strings.HasPrefix(filepath.ToSlash(name), ".claude") && now[name] != was {
			t.Errorf("%s changed", name)
		}
	}
	if got := managedSet(t, dir); !slices.Equal(got, managed) {
		t.Errorf("lock entries = %q, want %q", got, managed)
	}
}

// A second server's auth never reads the first server's token, from its file,
// its variable or an agent's entry.
func TestSync_LaterServerNeverGetsFirstToken(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	for _, spec := range []string{"${CARTOGRAPHER_TEST_UNSET}", "${CARTOGRAPHER_TOKENS}", "literal-two"} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv(clientconfig.DefaultTokenEnv, "")
		if err := clientconfig.WriteToken(home, "token-first"); err != nil {
			t.Fatal(err)
		}
		cfg := twoServers(a, b)
		cfg.Agents = []string{"claude"}
		cfg.Servers[1].Token = spec
		if err := clientconfig.Save(home, cfg); err != nil {
			t.Fatal(err)
		}
		cfg, err := clientconfig.Load(home)
		if err != nil {
			t.Fatal(err)
		}
		want := "CARTOGRAPHER_TOKENS_S2"
		if spec == "${CARTOGRAPHER_TEST_UNSET}" {
			want = "CARTOGRAPHER_TEST_UNSET"
		}
		var out bytes.Buffer
		sync := func() error {
			_, err := runSync(home, cfg, syncOptions{Streams: syncStreams{Out: &out, Err: &out}})
			return err
		}
		if spec != "literal-two" {
			// Nothing sets the second server's variable: the run is refused,
			// and a pull sends no token at all.
			t.Setenv(want, "")
			if err := sync(); err == nil || !strings.Contains(err.Error(), "$"+want) {
				t.Errorf("%s: err = %v, want it to name $%s", spec, err, want)
			}
			if _, _, err := pullServers(cfg, cfg.ServerNames(), nil, nil); err != nil {
				t.Fatal(err)
			}
			t.Setenv(want, "token-two")
		}
		if err := sync(); err != nil {
			t.Fatal(err, out.String())
		}
		for _, line := range b.seen {
			if strings.Contains(line, "token-first") || strings.Contains(line, "token-one") {
				t.Fatalf("%s: the second server saw %q", spec, line)
			}
		}
		var claude struct {
			MCPServers map[string]struct {
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(home, ".claude.json"))), &claude); err != nil {
			t.Fatal(err)
		}
		if got := claude.MCPServers["s2"].Headers["Authorization"]; got != "Bearer ${"+want+"}" {
			t.Errorf("%s: s2 entry sends %q, want ${%s}", spec, got, want)
		}
	}
}

// A server that does not name its KBs is held; the others are synced.
func TestSync_UnlistedServerIsHeld(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	managed := managedSet(t, dir)
	b.set(func() { b.unlisted = true })
	a.set(func() { a.kbs = []string{"kb-a", "kb-c"} })
	out, err := run()
	var partial partialSyncError
	if !errors.As(err, &partial) || !slices.Equal(partial.Unreachable, []string{"s2"}) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	now := managedSet(t, dir)
	for _, m := range managed {
		if strings.Contains(m, "kb:kb-b") && !slices.Contains(now, m) {
			t.Errorf("lost %q", m)
		}
	}
	wantAll(t, strings.Join(now, "\n"), "kb:kb-c")
}

// A KB one server could not mount does not cost the other its same-named KB.
func TestSync_MountFailureKeepsOtherServersKB(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	managed := managedSet(t, dir)
	a.set(func() { a.kbs, a.skipped = nil, []string{"shared"} })
	out, err := run()
	if err != nil {
		t.Fatal(err, out)
	}
	if got := managedSet(t, dir); !slices.Equal(got, managed) {
		t.Errorf("lock entries = %q, want %q\n%s", got, managed, out)
	}
}

// A held KB keeps its files when a collision renames it, on every later run.
func TestSync_HeldKBSurvivesRename(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	a.set(func() { a.down = true })
	b.set(func() { b.kbs = []string{"kb-b", "shared"} })
	for range 2 {
		out, _ := run()
		wantAll(t, strings.Join(managedSet(t, dir), "\n"), ".claude/skills/tool-shared/SKILL.md")
		if !strings.Contains(strings.Join(managedSet(t, dir), "\n"), " kb:shared ") {
			t.Fatalf("the held entries left:\n%s", out)
		}
	}
}

// artifacts: false and access: read, written under the bare name, survive a
// collision.
func TestSync_OptionsSurviveCollision(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared")
	off := false
	for _, opt := range []clientconfig.KBOption{{Artifacts: &off}, {Access: clientconfig.KBAccessRead}} {
		dir, run := fleetSync(t, a, b)
		cfg, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg.KBOptions = map[string]clientconfig.KBOption{"shared": opt}
		if err := clientconfig.Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		out, err := run()
		if opt.Access != "" {
			// These fixtures have no routed endpoint: read-only is refused.
			if err == nil || !strings.Contains(err.Error(), "access is read") {
				t.Errorf("access: read was dropped: %v\n%s", err, out)
			}
			continue
		}
		if err != nil {
			t.Fatal(err, out)
		}
		if got := strings.Join(managedSet(t, dir), "\n"); strings.Contains(got, "skills/tool-shared") {
			t.Errorf("artifacts: false was dropped:\n%s", got)
		}
	}
}

// A later server's ca_file is trusted as the first one's is.
func TestLoad_RegistersEveryServersCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","version":"test","kbs":[]}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &clientconfig.Config{Servers: []clientconfig.Server{
		{Name: "s1", URL: "http://127.0.0.1:1/mcp"},
		{Name: "s2", URL: srv.URL + "/mcp", CAFile: ca},
	}}
	cfg.ServerName, cfg.ServerURL = "s1", cfg.Servers[0].URL
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	view, err := cfg.ForServer("s2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := serverClient(view).Health(probeTimeout); err != nil {
		t.Fatal(err)
	}
}

func TestSync_PerServerEntryNames(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a", "kb-b"), newPullFixture(t, nil, "kb-c", "kb-d")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, readAll(t, dir), `"s1-kb-a"`, `"s1-kb-b"`, `"s2-kb-c"`, `"s2-kb-d"`)
}

func managedSet(t *testing.T, dir string) []string {
	t.Helper()
	lock, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for key, p := range lock.Providers {
		for _, m := range p.Managed {
			out = append(out, key+" "+m.Source+" "+m.Path+" "+m.ContentHash)
		}
	}
	slices.Sort(out)
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
