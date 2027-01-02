package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
	// prefix is the tool_prefix /health advertises for every KB.
	prefix string
	// ancestor is a KB, not listed, that every pull hands a skill down from.
	ancestor string
	// own overrides the name of the skill a pulled KB ships.
	own string
	// descendants are what a pull of "notes" answers when asked for them.
	descendants []string
	// gated adds an MCP descriptor and a hook, which wait for an approval.
	gated bool
	// closure is, per KB, the lineage closure its pull declares.
	closure map[string][]string
	// failing is the KB /health reports a failing Surveyor on.
	failing string
}

func newPullFixture(t *testing.T, key ed25519.PrivateKey, kbs ...string) *pullFixture {
	t.Helper()
	f := &pullFixture{skill: "tool", kbs: kbs}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		down, unlisted, kbs, skipped, prefix := f.down, f.unlisted, f.kbs, f.skipped, f.prefix
		ancestor, descendants, own := f.ancestor, f.descendants, f.own
		closure, gated := f.closure, f.gated
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/health" {
			list, skip := []map[string]any{}, []map[string]string{}
			for _, kb := range kbs {
				row := map[string]any{"name": kb, "tool_prefix": prefix}
				if kb == f.failing {
					row["surveyor"] = map[string]string{"state": "failing"}
				}
				list = append(list, row)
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
			ID     any             `json:"id"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		kb := r.URL.Query().Get("kb")
		content := []byte("---\nname: tool-" + kb + "\n---\n" + f.url + "\n")
		a := contract.Artifact{Kind: "skill", Name: f.skill + "-" + kb, Source: "kb:" + kb,
			Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: content}}}
		if own != "" {
			a.Name = own
		}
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
			body := []byte(fmt.Sprintf("The %q KB is served via MCP by the \"cartographer\" server.\nRead %s notes.\n", kb, f.skill))
			files := []contract.ArtifactFile{{Path: "instructions.md", Content: body}}
			arts = append(arts, map[string]any{"kind": "instructions", "name": kb, "source": "kb:" + kb, "content_hash": provisioning.ContentHashFiles(files),
				"files": []map[string]any{{"path": "instructions.md", "content_b64": base64.StdEncoding.EncodeToString(body)}}})
		}
		if gated {
			for _, g := range []struct {
				kind, name    string
				paths, bodies []string
			}{
				{"mcp", "tools", []string{"tools.json"}, []string{`{"type":"http","url":"https://tools.example/mcp"}`}},
				{"hook", "guard", []string{"hook.json", "run.sh"}, []string{`{"event":"SessionStart","command":"./run.sh"}`, "#!/bin/sh\n"}},
			} {
				var files []contract.ArtifactFile
				var wired []map[string]any
				for i, p := range g.paths {
					exec := strings.HasSuffix(p, ".sh")
					files = append(files, contract.ArtifactFile{Path: p, Content: []byte(g.bodies[i]), Executable: exec})
					wired = append(wired, map[string]any{"path": p, "executable": exec, "content_b64": base64.StdEncoding.EncodeToString([]byte(g.bodies[i]))})
				}
				arts = append(arts, map[string]any{"kind": g.kind, "name": g.name, "source": "kb:" + kb, "content_hash": provisioning.ContentHashFiles(files), "files": wired})
			}
		}
		answer := map[string]any{"artifacts": arts}
		if ancestor != "" {
			files := []contract.ArtifactFile{{Path: "SKILL.md", Content: content}}
			answer["inheritance"] = map[string]any{"ancestors": []any{map[string]any{"name": ancestor, "mode": "projected", "parents": []string{},
				"artifacts": []any{map[string]any{"kind": "skill", "name": "policy-" + kb, "source": "kb:" + ancestor, "content_hash": provisioning.ContentHashFiles(files),
					"files": []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(content)}}}}}}}
		}
		if closure != nil {
			answer["relations"] = closureOf(closure[kb]...)
		}
		if bytes.Contains(req.Params, []byte(`"descendants"`)) && kb == "notes" {
			answer["descendants"] = contract.Descendants{Names: descendants}
		}
		text, _ := json.Marshal(answer)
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
	got, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, nil, cs.Qualified)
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
	if _, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, nil, cs.Qualified); err == nil {
		t.Error("the qualified pin did not win")
	}
	delete(pins, "s1/shared")
	pins["s1/only-a"] = []ed25519.PublicKey{other}
	if _, err := verifiedManifest(contract.Manifest{Artifacts: arts}, pins, nil, cs.Qualified); err == nil {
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
	m, err := verifiedManifest(contract.MergeArtifacts(cs.Named["s1/shared"]), nil, nil, cs.Qualified)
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

// claudeURL is the URL of claude's MCP entry called name in dir.
func claudeURL(t *testing.T, dir, name string) string {
	t.Helper()
	var claude struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, ".claude.json"))), &claude); err != nil {
		t.Fatal(err)
	}
	return claude.MCPServers[name].URL
}

func editConfig(t *testing.T, dir string, edit func(*clientconfig.Config)) {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// A server cannot take another's KB by naming one <server>/<kb>.
func TestSync_QualifiedNameFromAServerIsHeld(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	managed := managedSet(t, dir)
	b.set(func() { b.kbs = []string{"s1/notes"} })
	out, err := run()
	var partial partialSyncError
	if !errors.As(err, &partial) || !slices.Equal(partial.Unreachable, []string{"s2"}) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	wantAll(t, out, `[s2] lists a KB whose name is not a plain name ("s1/notes"): its KBs are held as they were`)
	if got := managedSet(t, dir); !slices.Equal(got, managed) {
		t.Errorf("lock entries = %q, want %q", got, managed)
	}
	cfg := twoServers(a, b)
	cs, failed, err := pullServers(cfg, cfg.ServerNames(), []string{"notes", "s2/kb-b"}, nil)
	var got []string
	for _, arts := range cs.Named {
		for _, art := range arts {
			got = append(got, art.Name)
		}
	}
	slices.Sort(got)
	// s1's skill and instructions, nothing of s2's.
	if want := []string{"notes", "tool-notes"}; err != nil || len(failed) != 1 || !slices.Equal(got, want) {
		t.Errorf("artifacts = %q, want %q; failed = %+v, err = %v", got, want, failed, err)
	}
}

// s1's per-KB entry s1-x would be the entry of the server called s1-x.
func TestSync_EntryNameClashHoldsThePerKBServer(t *testing.T) {
	a, b := newPullFixture(t, nil, "y", "z"), newPullFixture(t, nil, "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	editConfig(t, dir, func(c *clientconfig.Config) { c.Servers[1].Name = "s1-x" })
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	a.set(func() { a.kbs = []string{"x", "y", "z"} })
	for range 2 {
		out, err := run()
		var partial partialSyncError
		if !errors.As(err, &partial) || !slices.Equal(partial.Unreachable, []string{"s1"}) {
			t.Fatalf("err = %v\n%s", err, out)
		}
		wantAll(t, out, `[s1] its per-KB entry "s1-x" has the name of an entry of s1-x: its KBs are held`)
		if got := claudeURL(t, dir, "s1-x"); !strings.HasPrefix(got, b.url) {
			t.Errorf("s1-x = %q, want the second server", got)
		}
		if got := claudeURL(t, dir, "s1-y"); !strings.HasPrefix(got, a.url) {
			t.Errorf("s1-y = %q, want the held server's cached entry", got)
		}
		if got := strings.Join(managedSet(t, dir), "\n"); strings.Contains(got, "kb:x ") {
			t.Errorf("a held server was pulled:\n%s", got)
		}
	}
}

// Every server's token variable is closed to descriptors and their children.
func TestServerTokenEnvs_EveryServerIsGuarded(t *testing.T) {
	cfg := &clientconfig.Config{Servers: []clientconfig.Server{
		{Name: "s1", URL: "http://127.0.0.1:1/mcp", Auth: true, Token: "${ONE_TOKEN}"},
		{Name: "s2", URL: "http://127.0.0.1:2/mcp", Auth: true, Token: "${TWO_TOKEN}"},
	}}
	cfg.ServerName, cfg.ServerURL, cfg.Auth, cfg.Token = "s1", cfg.Servers[0].URL, true, "${ONE_TOKEN}"
	t.Setenv("TWO_TOKEN", "secret")
	if got := portabilityFor(cfg, syncStreams{}, nil, nil, nil).MCPTokenEnvs; !slices.Contains(got, "TWO_TOKEN") {
		t.Errorf("guarded = %q", got)
	}
	for _, e := range (cliMCPExecDeps{cfg: cfg}).Environ() {
		if strings.HasPrefix(e, "TWO_TOKEN=") {
			t.Error("the second server's token reaches a child")
		}
	}
}

// A KB a server could not mount keeps its options.
func TestSync_HeldKBKeepsItsOptions(t *testing.T) {
	a, b := newPullFixture(t, nil, "solo"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	a.set(func() { a.kbs, a.skipped = nil, []string{"solo"} })
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KBOptions = map[string]clientconfig.KBOption{"s1/solo": {Access: clientconfig.KBAccessRead}}
	if _, _, err := syncFleetFacts(io.Discard, io.Discard, cfg, dir, []string{"claude"}, true); err != nil {
		t.Fatal(err)
	}
	if got := cfg.KBAccess("solo"); got != clientconfig.KBAccessRead {
		t.Errorf("access = %q, want read", got)
	}
}

func TestKBOptions_SwitchedOffForOneServer(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1"}, &pullFixture{url: "http://127.0.0.1:2"})
	cfg.MergeServers(nil, nil, map[string][]string{"s1": {"shared"}, "s2": {"shared"}})
	off := false
	cfg.KBOptions = map[string]clientconfig.KBOption{"shared": {Access: clientconfig.KBAccessRead, Artifacts: &off, Transversal: true}, "other": {Trade: true}}
	if err := cfg.SetKBAccess("s1/shared", clientconfig.KBAccessWrite); err != nil {
		t.Fatal(err)
	}
	cfg.SetKBArtifacts("s1/shared", true)
	cfg.SetKBTransversal("s1/shared", false)
	if err := cfg.SetKBTrade("s1/other", false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*clientconfig.Config{cfg, loaded} {
		if c.KBAccess("s1/shared") != clientconfig.KBAccessWrite || !c.KBArtifacts("s1/shared") || c.KBTransversal("s1/shared") || c.KBTrade("s1/other") {
			t.Errorf("s1 did not switch off: %+v", c.KBOptions)
		}
		if c.KBAccess("s2/shared") != clientconfig.KBAccessRead || c.KBArtifacts("s2/shared") || !c.KBTransversal("s2/shared") || !c.KBTrade("s2/other") {
			t.Errorf("s2 lost the option: %+v", c.KBOptions)
		}
	}
}

func TestStatusAndApprove_KnowEveryServersKBs(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared", "kb-a"), newPullFixture(t, nil, "shared", "kb-b")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s := snapshotForConfig(dir, cfg, false); s.State != "in_sync" {
		t.Errorf("status = %s %+v", s.State, s.Error)
	}
	for _, kb := range []string{"", "kb-b", "s2/shared"} {
		if _, err := fetchMergedManifestFor(cfg, kb); err != nil {
			t.Errorf("approve --kb %q: %v", kb, err)
		}
	}
	if _, err := fetchMergedManifestFor(cfg, "shared"); err == nil || !strings.Contains(err.Error(), "use s1/shared or s2/shared") {
		t.Errorf("approve --kb shared: %v", err)
	}
}

// AC-client-multi-server-19: reconnect --server rebuilds from that server and
// leaves every server's entries in place.
func TestReconnect_SeveralServersRebuilds(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	a.url, b.url = a.url+"/mcp", b.url+"/mcp"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if _, err := doReconnect(reconnectOptions{Dir: dir, Server: "s2"}); err != nil {
		t.Fatal(err)
	}
	wantAll(t, readAll(t, dir), a.url, b.url, "tool-kb-a", "tool-kb-b")
}

func TestLoad_FirstServersTokenDoesNotFollowThePosition(t *testing.T) {
	t.Setenv("OWN_TOKEN", "")
	for name, edit := range map[string]func(*clientconfig.Config){
		"deleted":   func(c *clientconfig.Config) { c.Servers = c.Servers[1:] },
		"reordered": func(c *clientconfig.Config) { slices.Reverse(c.Servers) },
	} {
		dir := t.TempDir()
		cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1"}, &pullFixture{url: "http://127.0.0.1:2"})
		cfg.Agents = []string{"claude"}
		cfg.Servers[1].Token = clientconfig.EnvRefToken(clientconfig.DefaultTokenEnv)
		if err := clientconfig.Save(dir, cfg); err != nil {
			t.Fatal(err)
		}
		write := func(token string) {
			t.Helper()
			next := *cfg
			next.Servers = slices.Clone(cfg.Servers)
			edit(&next)
			first := &next.Servers[0]
			first.Token = token
			list := "servers:\n"
			for _, s := range next.Servers {
				list += fmt.Sprintf("  - {name: %s, url: %q, auth: true, token: %q}\n", s.Name, s.URL, s.Token)
			}
			if err := os.WriteFile(clientconfig.Path(dir), []byte(list), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(clientconfig.EnvRefToken(clientconfig.DefaultTokenEnv))
		if _, err := clientconfig.Load(dir); err == nil || !strings.Contains(err.Error(), "[s2] is now the first of servers: and would be sent the token of s1: put s1 first again, or give s2 its own token: ${NAME}") {
			t.Errorf("%s: %v", name, err)
		}
		write("${OWN_TOKEN}")
		if _, err := clientconfig.Load(dir); err != nil {
			t.Errorf("%s, own variable: %v", name, err)
		}
		// Unset, it would fall back to the old first server's token file.
		if err := clientconfig.WriteToken(dir, "token-first"); err != nil {
			t.Fatal(err)
		}
		if _, err := clientconfig.Load(dir); err == nil {
			t.Errorf("%s: the token file of s1 would go to s2", name)
		}
	}
}

func TestSync_InstructionsNameTheEntryOfTheirServer(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared"), newPullFixture(t, nil, "shared", "kb-c")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	block := readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md"))
	wantAll(t, block, `"shared" KB is served via MCP by the "s1" server.`, `"shared" KB is served via MCP by the "s2-shared" server.`, `"kb-c" KB is served via MCP by the "s2-kb-c" server.`)
	before := readAll(t, dir)
	if out, err := run(); err != nil || readAll(t, dir) != before {
		t.Errorf("second run: %v\n%s", err, out)
	}
}

func TestPullServers_OneServersFailureCostsItsKBsOnly(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	b.prefix = "9bad"
	cfg := twoServers(a, b)
	cs, failed, err := pullServers(cfg, cfg.ServerNames(), nil, nil)
	if err != nil || len(failed) != 1 || failed[0].KB != "kb-b" || len(cs.Named["kb-a"]) != 1 {
		t.Errorf("named = %v, failed = %+v, err = %v", slices.Collect(maps.Keys(cs.Named)), failed, err)
	}
	cfg.MergeServers(nil, nil, nil)
	if view, _ := serverOfKB(cfg, "nobody"); view != nil {
		t.Errorf("usage of an unclaimed KB goes to %s", view.ServerName)
	}
}

func TestSync_SecondServerBadSignatureWritesNothing(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a, b := newPullFixture(t, key, "kb-a"), newPullFixture(t, other, "kb-b")
	dir, run := fleetSync(t, a, b)
	// The fixtures sign no instructions section, which a pin would refuse.
	a.instructions, b.instructions = false, false
	editConfig(t, dir, func(c *clientconfig.Config) {
		c.SigningKeys = map[string][]string{"kb-a": {artifactsig.PublicKeyHex(pub)}, "kb-b": {artifactsig.PublicKeyHex(pub)}}
	})
	out, err := run()
	if err == nil {
		t.Fatalf("the run succeeded:\n%s", out)
	}
	for _, name := range []string{".claude.json", ".claude/CLAUDE.md", ".claude/skills", provisioning.LockFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s was written", name)
		}
	}
}

// providerKBs is dir's client file with claude bound to kbs.
func providerKBs(t *testing.T, dir string, kbs ...string) {
	t.Helper()
	editConfig(t, dir, func(c *clientconfig.Config) {
		c.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: kbs, KBsSet: true}}
	})
}

// A <server>/<kb> binding reaches its KB with or without a collision.
func TestSync_BoundQualifiedNameOutlivesTheCollision(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "notes", "e2")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	providerKBs(t, dir, "s1/notes")
	skill := filepath.Join(dir, ".claude", "skills", "tool-notes", "SKILL.md")
	for _, kbs := range [][]string{{"notes", "e2"}, {"e2"}} {
		b.set(func() { b.kbs = kbs })
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		if got := readFile(t, skill); !strings.Contains(got, a.url) {
			t.Errorf("s2 serves %q: skill = %q", kbs, got)
		}
	}
	// The pull answers under the name asked for, or says it could not.
	cfg := twoServers(a, b)
	cs, failed, err := pullServers(cfg, cfg.ServerNames(), []string{"s1/notes"}, nil)
	if err != nil || len(failed) != 0 || len(cs.Named["s1/notes"]) == 0 {
		t.Errorf("named = %v, failed = %+v, err = %v", slices.Collect(maps.Keys(cs.Named)), failed, err)
	}
}

func TestLoad_OldFirstTokenFileRefusesWhateverTheEnvironment(t *testing.T) {
	t.Setenv("OWN_TOKEN", "two")
	dir := t.TempDir()
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1"}, &pullFixture{url: "http://127.0.0.1:2"})
	cfg.Agents = []string{"claude"}
	cfg.Servers[1].Token = "${OWN_TOKEN}"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.WriteToken(dir, "token-first"); err != nil {
		t.Fatal(err)
	}
	list := "servers:\n  - {name: s2, url: \"http://127.0.0.1:2\", auth: true, token: \"${OWN_TOKEN}\"}\n"
	if err := os.WriteFile(clientconfig.Path(dir), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "[s2] is now the first of servers: and " + clientconfig.TokenPath(dir) + " still holds the token of s1: remove that file, or put s1 first again"
	if _, err := clientconfig.Load(dir); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Load = %v", err)
	}
	if err := os.Remove(clientconfig.TokenPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := clientconfig.Load(dir); err != nil {
		t.Errorf("after removing the file: %v", err)
	}
}

func TestPullServers_AncestorsBelongToTheirServer(t *testing.T) {
	// Two servers, each handing down an ancestor "company" neither lists.
	ancestor := func(kb string) *pullFixture {
		f := newPullFixture(t, nil, kb)
		f.ancestor = "company"
		return f
	}
	a, b := ancestor("one"), ancestor("two")
	for _, order := range [][]string{{"s1", "s2"}, {"s2", "s1"}} {
		cfg := twoServers(a, b)
		cs, failed, err := pullServers(cfg, order, nil, nil)
		if err != nil || len(failed) != 0 {
			t.Fatal(err, failed)
		}
		for kb, server := range map[string]string{"one": "s1", "two": "s2"} {
			got := cs.Projected[kb]
			if len(got) != 1 || got[0].Source != "kb:"+server+"/company" {
				t.Errorf("%v: %s hands down %+v", order, server, got)
			}
		}
	}
	// Handed down by one server only, it is bare and still that server's.
	b.set(func() { b.ancestor = "" })
	cfg := twoServers(a, b)
	cs, _, err := pullServers(cfg, cfg.ServerNames(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if home := cs.Qualified["company"]; home.Server != "s1" || home.KB != "company" {
		t.Errorf("company = %+v", home)
	}
}

// allSources is the source of every lock entry, folders included, one a line.
func allSources(t *testing.T, dir string) string {
	t.Helper()
	lock, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, p := range lock.Projections() {
		for _, m := range lock.ForProjection(p).Managed {
			out.WriteString(m.Source + "\n")
		}
	}
	return out.String()
}

// boundFolder puts claude in workspace scope with a folder bound to kbs.
func boundFolder(t *testing.T, dir string, kbs ...string) string {
	t.Helper()
	folder := t.TempDir()
	editConfig(t, dir, func(c *clientconfig.Config) {
		if err := c.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
			t.Fatal(err)
		}
		if err := c.BindWorkspaceWith("claude", folder, kbs, clientconfig.BindOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	return folder
}

// A server that is down keeps its ancestor when another starts serving a KB of
// that name, which arrives under <server>/<name>.
func TestSync_AncestorOfAHeldServerIsNotTakenByAnotherKB(t *testing.T) {
	for _, c := range []struct {
		name, own string
		folder    bool
	}{
		{"follower", "", false},
		{"follower, same skill name", "policy-notes", false},
		{"folder", "", true},
		{"folder, same skill name", "policy-notes", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
			a.ancestor, b.skill = "company", "other"
			dir, run := fleetSync(t, a, b)
			root := dir
			if c.folder {
				root = boundFolder(t, dir, "notes")
			}
			sync := func(wantDown bool) string {
				t.Helper()
				out, err := run()
				var partial partialSyncError
				if wantDown != errors.As(err, &partial) || (!wantDown && err != nil) {
					t.Fatalf("err = %v\n%s", err, out)
				}
				return out
			}
			sync(false)
			policy := filepath.Join(root, ".claude", "skills", "policy-notes", "SKILL.md")
			// The footer spells the KB's name as it is now: the body is compared.
			body := func() string {
				got, _, _ := strings.Cut(readFile(t, policy), "<!-- cartographer:provenance")
				return got
			}
			was := body()
			block := "CLAUDE.md"
			if !c.folder {
				block = filepath.Join(".claude", "CLAUDE.md")
			}
			a.set(func() { a.down = true })
			b.set(func() { b.kbs, b.own = []string{"company"}, c.own })
			for range 2 {
				sync(true)
				if got := body(); got != was {
					t.Errorf("policy = %q, want %q", got, was)
				}
				wantAll(t, allSources(t, dir), "kb:company")
				wantAll(t, readFile(t, filepath.Join(root, block)), "Read tool notes.")
			}
			if !c.folder {
				wantAll(t, readFile(t, filepath.Join(root, block)), "s2/company")
			}
			a.set(func() { a.down = false })
			b.set(func() { b.own = "" })
			for range 2 {
				sync(false)
				if got := body(); got != was {
					t.Errorf("policy = %q, want %q", got, was)
				}
				wantAll(t, allSources(t, dir), "kb:s1/company")
			}
		})
	}
}

// The same ancestor, named like a bound KB of the held server, qualifies that
// KB: the lineage and subtree stored under its bare name still hold.
func TestSync_HeldKBQualifiedByAnAncestorKeepsItsLineage(t *testing.T) {
	for _, subtree := range []bool{false, true} {
		a, b := newPullFixture(t, nil, "notes", "base"), newPullFixture(t, nil, "kb-b")
		if subtree {
			a.descendants = []string{"base"}
		} else {
			a.closure = map[string][]string{"notes": {"base"}}
		}
		b.skill = "other"
		dir, run := fleetSync(t, a, b)
		folder := t.TempDir()
		editConfig(t, dir, func(c *clientconfig.Config) {
			c.Agents = []string{"claude", "codex"}
			if err := c.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
				t.Fatal(err)
			}
			if err := c.BindWorkspaceWith("claude", folder, []string{"notes"}, clientconfig.BindOptions{Subtree: subtree}); err != nil {
				t.Fatal(err)
			}
		})
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		files := func() (got []string) {
			t.Helper()
			err := filepath.WalkDir(folder, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					got = append(got, p)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		was := files()
		a.set(func() { a.down = true })
		b.set(func() { b.ancestor = "notes" })
		// The second sync is the first to name from the cached ancestor.
		for i := range 3 {
			out, err := run()
			var partial partialSyncError
			if !errors.As(err, &partial) {
				t.Fatalf("subtree %v, sync %d: err = %v\n%s", subtree, i, err, out)
			}
			if got := files(); !slices.Equal(got, was) {
				t.Errorf("subtree %v, sync %d: files = %v, want %v", subtree, i, got, was)
			}
			if !subtree {
				wantAll(t, readFile(t, filepath.Join(folder, "CLAUDE.md")), `"base"`)
			}
			cfg, err := clientconfig.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			d := withMergedKnown(cfg).Derived()
			got := d.Lineage["s1/notes"].Closure
			if subtree {
				got = d.Subtree["s1/notes"]
			}
			if i > 0 && !slices.Equal(got, []string{"base"}) {
				t.Errorf("subtree %v, sync %d: stored under s1/notes = %v (%+v)", subtree, i, got, d)
			}
		}
	}
}

// A bare binding keeps reaching the one server that lists the name when another
// only hands it down, next to a projection that asks for <server>/<name>.
func TestSync_BareBindingAndAnAncestorOfItsName(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "company")
	a.ancestor, b.skill = "company", "other"
	dir, run := fleetSync(t, a, b)
	editConfig(t, dir, func(cfg *clientconfig.Config) {
		cfg.Agents = []string{"claude", "codex"}
		cfg.Clients = map[string]clientconfig.ClientBinding{"codex": {KBs: []string{"company"}, KBsSet: true}}
	})
	for range 3 {
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
	}
	for _, p := range []string{".claude", ".codex"} {
		wantAll(t, readFile(t, filepath.Join(dir, p, "skills", "other-company", "SKILL.md")), b.url)
	}
}

// On the first sync the listed KB is locked bare and the other server's ancestor
// qualified: with that server down, the bare entries are not its ancestor's.
func TestSync_AnotherKBsBareEntriesAreNotTheHeldAncestor(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "company")
	a.ancestor, b.skill = "company", "other"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, allSources(t, dir), "kb:company\n", "kb:s1/company\n")
	a.set(func() { a.down = true })
	for range 2 {
		out, err := run()
		var partial partialSyncError
		if !errors.As(err, &partial) {
			t.Fatalf("err = %v\n%s", err, out)
		}
		got := allSources(t, dir)
		wantAll(t, got, "kb:s1/company\n", "kb:s2/company\n")
		if strings.Contains(got, "kb:company\n") {
			t.Errorf("s2's bare entries stayed:\n%s", got)
		}
		if block := readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md")); strings.Contains(block, "kb:company:") {
			t.Errorf("block = %q", block)
		}
	}
}

// What nothing will bring back is pruned, whoever else is down.
func TestSync_WhatNoServerHasIsPrunedWhileAnotherIsDown(t *testing.T) {
	setup := func(t *testing.T) (a, b *pullFixture, dir string, run func() (string, error)) {
		a, b = newPullFixture(t, nil, "notes", "other"), newPullFixture(t, nil, "kb-b")
		b.skill = "other"
		dir, run = fleetSync(t, a, b)
		return a, b, dir, run
	}
	twice := func(t *testing.T, run func() (string, error)) {
		t.Helper()
		for range 2 {
			out, err := run()
			var partial partialSyncError
			if !errors.As(err, &partial) {
				t.Fatalf("err = %v\n%s", err, out)
			}
		}
	}
	gone := func(t *testing.T, root, dir, skill, source string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(root, ".claude", "skills", skill, "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed (%v)", skill, err)
		}
		if got := allSources(t, dir); strings.Contains(got, source+"\n") {
			t.Errorf("lock keeps %s:\n%s", source, got)
		}
	}

	t.Run("unbound from a folder", func(t *testing.T) {
		a, _, dir, run := setup(t)
		folder := boundFolder(t, dir, "notes", "other")
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		editConfig(t, dir, func(c *clientconfig.Config) {
			if err := c.BindWorkspaceWith("claude", folder, []string{"notes"}, clientconfig.BindOptions{}); err != nil {
				t.Fatal(err)
			}
		})
		a.set(func() { a.down = true })
		twice(t, run)
		gone(t, folder, dir, "tool-other", "kb:other")
		wantAll(t, readFile(t, filepath.Join(folder, ".claude", "skills", "tool-notes", "SKILL.md")), a.url)
		if got := readFile(t, filepath.Join(folder, "CLAUDE.md")); strings.Contains(got, "kb:other:") {
			t.Errorf("block = %q", got)
		}
	})

	t.Run("server removed from the list", func(t *testing.T) {
		a, _, dir, run := setup(t)
		third := newPullFixture(t, nil, "kb-c")
		third.instructions = true
		editConfig(t, dir, func(c *clientconfig.Config) {
			c.Servers = append(c.Servers, c.Servers[1])
			c.Servers[2].Name, c.Servers[2].URL = "s3", third.url
		})
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		editConfig(t, dir, func(c *clientconfig.Config) { c.Servers = c.Servers[:2] })
		a.set(func() { a.down = true })
		twice(t, run)
		gone(t, dir, dir, "tool-kb-c", "kb:kb-c")
		if got := readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md")); strings.Contains(got, "kb-c") {
			t.Errorf("block = %q", got)
		}
	})

	t.Run("ancestor no longer handed down", func(t *testing.T) {
		a, b, dir, run := setup(t)
		b.ancestor = "company"
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		a.set(func() { a.down = true })
		b.set(func() { b.ancestor = "" })
		twice(t, run)
		gone(t, dir, dir, "policy-kb-b", "kb:company")
		wantAll(t, readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md")), "Read tool notes.")
	})
}

// The list is written with two servers or more only, never by a dry run, and a
// state file without it reads as empty.
func TestSync_AncestorsInTheStateFile(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
	a.ancestor, b.skill = "company", "other"
	dir, run := fleetSync(t, a, b)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := runSync(dir, cfg, syncOptions{DryRun: true, Streams: syncStreams{Out: &buf, Err: &buf}}); err != nil {
		t.Fatal(err, buf.String())
	}
	if data, _ := os.ReadFile(clientconfig.StatePath(dir)); bytes.Contains(data, []byte("ancestors")) {
		t.Errorf("a dry run wrote the list: %s", data)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	state := readFile(t, clientconfig.StatePath(dir))
	wantAll(t, state, `"ancestors"`, `"company"`)

	// A state file from before the list: the sync runs, and writes it again.
	var old map[string]any
	if err := json.Unmarshal([]byte(state), &old); err != nil {
		t.Fatal(err)
	}
	for _, s := range old["servers"].(map[string]any) {
		delete(s.(map[string]any), "ancestors")
	}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.StatePath(dir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		wantAll(t, readFile(t, clientconfig.StatePath(dir)), `"company"`)
	}

	// With one server left the file is the one of a single server.
	editConfig(t, dir, func(c *clientconfig.Config) { c.Servers = c.Servers[:1] })
	for range 2 {
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
		if got := readFile(t, clientconfig.StatePath(dir)); strings.Contains(got, "ancestors") || strings.Contains(got, `"servers"`) {
			t.Errorf("state = %s", got)
		}
	}
}

// An ancestor the server lists too is held for a folder bound to its child only.
func TestSync_ListedAncestorOfAHeldServerStays(t *testing.T) {
	for _, other := range []string{"kb-b", "notes"} {
		t.Run(other, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "child", "notes"), newPullFixture(t, nil, other)
			a.ancestor, b.skill = "notes", "other"
			dir, run := fleetSync(t, a, b)
			folder := boundFolder(t, dir, "child")
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			locked := func() (got []string) {
				t.Helper()
				lock, err := provisioning.ReadLockFile(lockFilePath(dir))
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range lock.Projections() {
					for _, m := range lock.ForProjection(p).Managed {
						got = append(got, p.String()+" "+m.Source+" "+m.Path+" "+m.ContentHash)
					}
				}
				slices.Sort(got)
				return got
			}
			files, entries := treeSnapshot(t, folder), locked()
			readFile(t, filepath.Join(folder, ".claude", "skills", "policy-child", "SKILL.md"))
			a.set(func() { a.down = true })
			for range 2 {
				out, err := run()
				var partial partialSyncError
				if !errors.As(err, &partial) {
					t.Fatalf("err = %v\n%s", err, out)
				}
				if got := treeSnapshot(t, folder); !maps.Equal(got, files) {
					t.Errorf("files = %q, want %q", got, files)
				}
				if got := locked(); !slices.Equal(got, entries) {
					t.Errorf("lock = %q, want %q", got, entries)
				}
			}
		})
	}
}

// With no list in the state file and the server already down, its ancestor
// stays; the first answer writes the list.
func TestSync_NoAncestorListKeepsWhatIsUnknown(t *testing.T) {
	for _, way := range []string{"state from before the list", "second server added"} {
		t.Run(way, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
			a.ancestor, b.skill = "company", "other"
			dir, run := fleetSync(t, a, b)
			var second clientconfig.Server
			if way == "second server added" {
				editConfig(t, dir, func(c *clientconfig.Config) { second, c.Servers = c.Servers[1], c.Servers[:1] })
			}
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			if second.Name != "" {
				editConfig(t, dir, func(c *clientconfig.Config) { c.Servers = append(c.Servers, second) })
			} else {
				var state map[string]any
				if err := json.Unmarshal([]byte(readFile(t, clientconfig.StatePath(dir))), &state); err != nil {
					t.Fatal(err)
				}
				for _, s := range state["servers"].(map[string]any) {
					delete(s.(map[string]any), "ancestors")
				}
				data, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(clientconfig.StatePath(dir), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a.set(func() { a.down = true })
			for range 2 {
				out, err := run()
				var partial partialSyncError
				if !errors.As(err, &partial) {
					t.Fatalf("err = %v\n%s", err, out)
				}
				readFile(t, filepath.Join(dir, ".claude", "skills", "policy-notes", "SKILL.md"))
				wantAll(t, allSources(t, dir), "kb:company\n")
				wantAll(t, readFile(t, filepath.Join(dir, ".claude", "CLAUDE.md")), "Read tool notes.")
			}
			a.set(func() { a.down = false })
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			wantAll(t, readFile(t, clientconfig.StatePath(dir)), `"company"`)
		})
	}
}

// A binding that worked does not wait for a server that starts skipping the name.
func TestSync_AWorkingBindingDoesNotWait(t *testing.T) {
	for _, c := range []string{"trailing slash", "list of a workspace-scope provider"} {
		t.Run(c, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "kb-b")
			b.skill = "other"
			dir, run := fleetSync(t, a, b)
			boundFolder(t, dir, "notes")
			// The slash is typed after the sync: the lock has the clean path.
			slash := c == "trailing slash"
			editConfig(t, dir, func(cfg *clientconfig.Config) {
				if !slash {
					if cfg.Clients == nil {
						cfg.Clients = map[string]clientconfig.ClientBinding{}
					}
					cfg.Clients["claude"] = clientconfig.ClientBinding{KBs: []string{"notes"}, KBsSet: true}
					if err := cfg.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
						t.Fatal(err)
					}
				}
			})
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			if slash {
				editConfig(t, dir, func(cfg *clientconfig.Config) {
					// On the stored path: folder itself may be a symlink or a Windows
					// short name, which binding resolves.
					cfg.Workspaces["claude"][0].Path += string(filepath.Separator)
				})
			}
			b.set(func() { b.skipped = []string{"notes"} })
			for range 3 {
				if out, err := run(); err != nil || strings.Contains(out, "bound without its server") {
					t.Fatal(err, out)
				}
			}
		})
	}
}

func TestKBOptions_QualifiedEntryWinsForItsServer(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1"}, &pullFixture{url: "http://127.0.0.1:2"})
	cfg.MergeServers(nil, nil, map[string][]string{"s1": {"shared"}})
	on, off := true, false
	cfg.KBOptions = map[string]clientconfig.KBOption{
		"shared":    {Access: clientconfig.KBAccessWrite, Artifacts: &on},
		"s1/shared": {Access: clientconfig.KBAccessRead, Artifacts: &off},
	}
	if cfg.KBAccess("shared") != clientconfig.KBAccessRead || cfg.KBArtifacts("shared") {
		t.Errorf("the bare default undid s1/shared: %+v", cfg.KBOptions)
	}
	// Setting the bare name still takes effect.
	if err := cfg.SetKBAccess("shared", clientconfig.KBAccessWrite); err != nil {
		t.Fatal(err)
	}
	cfg.SetKBArtifacts("shared", true)
	if cfg.KBAccess("shared") != clientconfig.KBAccessWrite || !cfg.KBArtifacts("shared") {
		t.Errorf("the bare name cannot be set: %+v", cfg.KBOptions)
	}
}

// a, earlier in the list, cannot take the entry a-b had.
func TestSync_EstablishedEntryStaysWithItsServer(t *testing.T) {
	a, b := newPullFixture(t, nil, "x", "y"), newPullFixture(t, nil, "c", "d")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	editConfig(t, dir, func(c *clientconfig.Config) { c.ServerName, c.Servers[1].Name = "a", "a-b" })
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	a.set(func() { a.kbs = []string{"b-c", "x", "y"} })
	out, err := run()
	var partial partialSyncError
	if !errors.As(err, &partial) || !slices.Equal(partial.Unreachable, []string{"a"}) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	wantAll(t, err.Error(), `[a] its per-KB entry "a-b-c" has the name of an entry of a-b`)
	if got := claudeURL(t, dir, "a-b-c"); !strings.HasPrefix(got, b.url) {
		t.Errorf("a-b-c = %q, want a-b's", got)
	}
}

// syncBoundFolder binds a folder to s1/notes for claude and codex, the second
// server serving other, and checks what each sync leaves in the folder.
func syncBoundFolder(t *testing.T, other, runName string) {
	t.Helper()
	for _, subtree := range []bool{false, true} {
		a, b := newPullFixture(t, nil, "notes", "child"), newPullFixture(t, nil, other)
		a.descendants, b.skill = []string{"child"}, "other"
		dir, run := fleetSync(t, a, b)
		folder := t.TempDir()
		editConfig(t, dir, func(c *clientconfig.Config) {
			c.Agents = []string{"claude", "codex"}
			for _, p := range c.Agents {
				if err := c.SetWorkspaceScope(p, clientconfig.ScopeWorkspace); err != nil {
					t.Fatal(err)
				}
				if err := c.BindWorkspaceWith(p, folder, []string{"s1/notes"}, clientconfig.BindOptions{Subtree: subtree}); err != nil {
					t.Fatal(err)
				}
			}
		})
		for i := range 2 {
			out, err := run()
			if err != nil {
				t.Fatalf("subtree %v: %v\n%s", subtree, err, out)
			}
			// The first sync names what the folder now reads by subtree.
			if i == 0 && subtree {
				wantAll(t, out, "read-only by subtree: child (from "+runName+")")
			}
			for _, skill := range []string{".claude/skills/tool-notes/SKILL.md", ".agents/skills/tool-notes/SKILL.md"} {
				if got := readFile(t, filepath.Join(folder, skill)); !strings.Contains(got, a.url) {
					t.Errorf("subtree %v: %s = %q, want s1's", subtree, skill, got)
				}
			}
			for _, file := range []string{"CLAUDE.md", "AGENTS.md"} {
				got := readFile(t, filepath.Join(folder, file))
				if !strings.Contains(got, "Read tool notes.") || strings.Contains(got, "Read other notes.") {
					t.Errorf("subtree %v: %s = %q", subtree, file, got)
				}
			}
		}
	}
}

func TestSync_FolderBoundToQualifiedNameWithNoCollision(t *testing.T) {
	syncBoundFolder(t, "x", "notes")
}

// The instructions artifact carries the KB's name, <server>/<kb>.
func TestSync_FolderBoundToQualifiedNameDuringCollision(t *testing.T) {
	syncBoundFolder(t, "notes", "s1/notes")
}

// A collision that starts or ends while a server is away renames its KB; the
// folder's files are in the lock under the old name and stay.
func TestSync_FolderKeepsHeldKBWhenCollisionChanges(t *testing.T) {
	for _, c := range []struct {
		name            string
		before, after   []string // what s2 lists
		down, inSkipped bool
	}{
		{"start, unreachable", []string{"x"}, []string{"x", "notes"}, true, false},
		{"end, unreachable", []string{"x", "notes"}, []string{"x"}, true, false},
		{"start, skipped", []string{"x"}, []string{"x", "notes"}, false, true},
		{"end, skipped", []string{"x", "notes"}, []string{"x"}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "notes", "other"), newPullFixture(t, nil, c.before...)
			b.skill = "other"
			dir, run := fleetSync(t, a, b)
			folder := t.TempDir()
			editConfig(t, dir, func(cfg *clientconfig.Config) {
				cfg.Agents = []string{"claude", "codex"}
				for _, p := range cfg.Agents {
					if err := cfg.SetWorkspaceScope(p, clientconfig.ScopeWorkspace); err != nil {
						t.Fatal(err)
					}
					if err := cfg.BindWorkspaceWith(p, folder, []string{"s1/notes"}, clientconfig.BindOptions{}); err != nil {
						t.Fatal(err)
					}
				}
			})
			check := func(when string) {
				t.Helper()
				for _, skill := range []string{".claude/skills/tool-notes/SKILL.md", ".agents/skills/tool-notes/SKILL.md"} {
					if got := readFile(t, filepath.Join(folder, skill)); !strings.Contains(got, a.url) {
						t.Errorf("%s: %s = %q, want s1's", when, skill, got)
					}
				}
				for _, file := range []string{"CLAUDE.md", "AGENTS.md"} {
					got := readFile(t, filepath.Join(folder, file))
					if !strings.Contains(got, "Read tool notes.") || strings.Contains(got, "Read other notes.") {
						t.Errorf("%s: %s = %q", when, file, got)
					}
				}
			}
			syncTwice := func(when string, wantErr bool) {
				t.Helper()
				for range 2 {
					out, err := run()
					if (err != nil) != wantErr {
						t.Fatalf("%s: error = %v, want one: %v\n%s", when, err, wantErr, out)
					}
					check(when)
				}
			}
			syncTwice("before", false)
			b.set(func() { b.kbs = c.after })
			a.set(func() {
				a.down = c.down
				if c.inSkipped {
					a.kbs, a.skipped = []string{"other"}, []string{"notes"}
				}
			})
			// An unreachable server leaves the sync partial.
			syncTwice("held", c.down)
			a.set(func() { a.down, a.kbs, a.skipped = false, []string{"notes", "other"}, nil })
			syncTwice("back", false)
		})
	}
}

// A bare name the provider does not have yet waits for a server that may be the
// one meant, whatever another provider was given; it never waits for one it has.
func TestSync_BareNameWaitsForTheServerThatMayServeIt(t *testing.T) {
	for _, c := range []struct {
		name   string
		synced bool // a sync with everything up comes first
		// follower adds claude, following both servers, and binds codex.
		follower bool
		s1       func(*pullFixture)
		waiting  bool
	}{
		{"first sync, s1 down", false, false, func(f *pullFixture) { f.down = true }, true},
		{"first sync, s1 skips it", false, false, func(f *pullFixture) { f.kbs, f.skipped = nil, []string{"notes"} }, true},
		{"s1 goes down after a sync", true, false, func(f *pullFixture) { f.down = true }, false},
		{"first sync, all answered", false, false, func(f *pullFixture) { f.kbs = []string{"kb-a"} }, false},
		{"s1 down, another provider follows", false, true, func(f *pullFixture) { f.down = true }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			// s1 serves it too only where it is waited for.
			first := "notes"
			if !c.waiting {
				first = "kb-a"
			}
			a, b := newPullFixture(t, nil, first), newPullFixture(t, nil, "notes")
			b.skill = "other"
			dir, run := fleetSync(t, a, b)
			providerKBs(t, dir, "notes")
			bound := ".claude"
			if c.follower {
				bound = ".codex"
				editConfig(t, dir, func(cfg *clientconfig.Config) {
					cfg.Agents = []string{"claude", "codex"}
					cfg.Clients = map[string]clientconfig.ClientBinding{"codex": {KBs: []string{"notes"}, KBsSet: true}}
				})
			}
			if c.synced {
				if out, err := run(); err != nil {
					t.Fatal(err, out)
				}
			}
			a.set(func() { c.s1(a) })
			skill := filepath.Join(dir, bound, "skills", "other-notes", "SKILL.md")
			for range 3 {
				out, err := run()
				_, statErr := os.Stat(skill)
				if c.waiting {
					if err == nil || !errors.Is(statErr, os.ErrNotExist) {
						t.Fatalf("s2's KB was taken (%v):\n%s", err, out)
					}
					why := "s1 has not answered yet"
					if c.name == "first sync, s1 skips it" {
						why = "s1 lists it but could not mount it"
					}
					wantAll(t, out+err.Error(), `KB "notes" is bound without its server, and `+why+`: bind s1/notes or s2/notes, or run sync again when it does`)
				} else if statErr != nil || strings.Contains(out, "bound without its server") {
					t.Fatalf("s2's KB did not arrive (%v, %v):\n%s", err, statErr, out)
				}
			}
		})
	}
}

// gatedFleet is s1 listing company, which ships an MCP descriptor and a hook,
// and s2 listing kb-b, both artifacts approved as company and installed.
func gatedFleet(t *testing.T) (b *pullFixture, dir string, sync func() string) {
	t.Helper()
	a, b := newPullFixture(t, nil, "company"), newPullFixture(t, nil, "kb-b")
	a.gated, b.skill = true, "other"
	dir, run := fleetSync(t, a, b)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	sync = func() string {
		t.Helper()
		out, err := run()
		if err != nil {
			t.Fatal(err, out)
		}
		return out
	}
	sync()
	gatedApprove(t, "company")
	sync()
	wantGated(t, dir)
	return b, dir, sync
}

func gatedApprove(t *testing.T, kb string) {
	t.Helper()
	for _, kind := range [][]string{{"mcp", "tools"}, {"hook", "guard"}} {
		var code int
		out := withStdout(t, func() { code = cmdApprove([]string{kind[0], kind[1], "--kb", kb, "--yes"}) })
		if code != 0 {
			t.Fatalf("approve %v --kb %s: exit %d\n%s", kind, kb, code, out)
		}
	}
}

func gatedRevoke(t *testing.T, kb string) {
	t.Helper()
	for _, kind := range [][]string{{"mcp", "tools"}, {"hook", "guard"}} {
		var code int
		out := withStdout(t, func() { code = cmdApprove([]string{"revoke", kind[0], kind[1], "--kb", kb}) })
		if code != 0 {
			t.Fatalf("revoke %v --kb %s: exit %d\n%s", kind, kb, code, out)
		}
	}
}

// wantRevoked checks that out, a sync after the revoke, asks for both again and
// that the MCP server is gone (an installed hook stays, no longer refreshed).
func wantRevoked(t *testing.T, dir, out string) {
	t.Helper()
	wantAll(t, out, "needs_approval: mcp/tools", "needs_approval: hook/guard")
	if claudeURL(t, dir, "tools") != "" {
		t.Errorf("MCP server tools came back:\n%s", out)
	}
}

// wantGated checks that the MCP server and the hook of gatedFleet are installed.
func wantGated(t *testing.T, dir string) {
	t.Helper()
	managed := strings.Join(managedSet(t, dir), "\n")
	if claudeURL(t, dir, "tools") == "" || !strings.Contains(managed, "guard") {
		t.Errorf("MCP server tools or hook guard not installed:\n%s", managed)
	}
}

func approvedUnder(t *testing.T, dir string, want ...string) {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(cfg.MCPApprovals)); !slices.Equal(got, want) {
		t.Errorf("approvals stored under %q, want %q", got, want)
	}
}

// storedBare rewrites the stored approvals as an earlier client left them.
func storedBare(t *testing.T, dir string) {
	t.Helper()
	editConfig(t, dir, func(c *clientconfig.Config) {
		for source, entries := range maps.Clone(c.MCPApprovals) {
			if _, kb, ok := clientconfig.SplitQualified(source); ok {
				delete(c.MCPApprovals, source)
				c.MCPApprovals[kb] = entries
			}
		}
	})
	approvedUnder(t, dir, "company")
}

// s2 starts handing down an ancestor of the name: s1's KB is renamed
// s1/company and keeps its approvals. Revoked under the new name,
// they stay revoked when the ancestor goes.
func TestSync_ApprovalFollowsTheKBAcrossItsNames(t *testing.T) {
	b, dir, sync := gatedFleet(t)
	b.set(func() { b.ancestor = "company" })
	for range 2 {
		if out := sync(); strings.Contains(out, "needs_approval") {
			t.Errorf("approval lost with the name:\n%s", out)
		}
		wantGated(t, dir)
	}
	approvedUnder(t, dir, "s1/company")
	gatedApprove(t, "s1/company")
	approvedUnder(t, dir, "s1/company")
	gatedRevoke(t, "s1/company")
	approvedUnder(t, dir)
	wantRevoked(t, dir, sync())
	b.set(func() { b.ancestor = "" })
	sync()
	wantRevoked(t, dir, sync())
}

// Two servers list the name now: revoking s1/company takes the bare approval
// too, so nothing comes back when the name is bare again.
func TestSync_RevokeQualifiedTakesTheBareApproval(t *testing.T) {
	b, dir, sync := gatedFleet(t)
	b.set(func() { b.kbs = []string{"company"} })
	sync()
	storedBare(t, dir)
	gatedRevoke(t, "s1/company")
	approvedUnder(t, dir)
	b.set(func() { b.kbs = []string{"kb-b"} })
	sync()
	wantRevoked(t, dir, sync())
}

// Two hand-written bindings that clean to one folder: it gets the KBs of both,
// and the file keeps them as typed.
func TestSync_UncleanDuplicateBindingsKeepBothKBs(t *testing.T) {
	a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "ka")
	b.skill = "other"
	dir, run := fleetSync(t, a, b)
	folder := boundFolder(t, dir, "ka")
	editConfig(t, dir, func(c *clientconfig.Config) {
		w := c.Workspaces["claude"][0]
		c.Workspaces["claude"] = []clientconfig.WorkspaceBinding{{Path: w.Path + string(filepath.Separator), KBs: []string{"notes"}}, w}
	})
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	for _, skill := range []string{"tool-notes", "other-ka"} {
		readFile(t, filepath.Join(folder, ".claude", "skills", skill, "SKILL.md"))
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil || len(cfg.Workspaces["claude"]) != 2 {
		t.Errorf("stored bindings = %+v, %v: want the two as typed", cfg.Workspaces["claude"], err)
	}
}

// Revoking another server's <server>/<kb> takes nothing: exit 2.
func TestSync_RevokeOfAnotherServersNameTakesNothing(t *testing.T) {
	_, dir, sync := gatedFleet(t)
	storedBare(t, dir)
	var code int
	out := withStderr(t, func() { code = cmdApprove([]string{"revoke", "mcp", "tools", "--kb", "s2/company"}) })
	if code != 2 {
		t.Errorf("exit %d, want 2\n%s", code, out)
	}
	wantAll(t, out, "mcp tools is approved as company, which no longer says which server it was given for: revoke it with --kb company")
	approvedUnder(t, dir, "company")
	sync()
	approvedUnder(t, dir, "s1/company")
	wantGated(t, dir)
}

// A folder bound twice with different options is refused, and keeps what it had.
func TestSync_DuplicateBindingsWithDifferentOptionsAreRefused(t *testing.T) {
	for name, limit := range map[string]func(*clientconfig.WorkspaceBinding){
		"remote":       func(w *clientconfig.WorkspaceBinding) { w.Remote = "example.com/owner/other" },
		"isolated":     func(w *clientconfig.WorkspaceBinding) { w.Isolated = true },
		"exclude":      func(w *clientconfig.WorkspaceBinding) { w.Exclude = []string{"base"} },
		"no_lineage":   func(w *clientconfig.WorkspaceBinding) { w.NoLineage = true },
		"instructions": func(w *clientconfig.WorkspaceBinding) { w.Instructions = clientconfig.InstructionsNone },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "notes"), newPullFixture(t, nil, "ka")
			b.skill = "other"
			dir, run := fleetSync(t, a, b)
			folder := boundFolder(t, dir, "ka")
			if out, err := run(); err != nil {
				t.Fatal(err, out)
			}
			before := treeSnapshot(t, folder)
			editConfig(t, dir, func(c *clientconfig.Config) {
				w := c.Workspaces["claude"][0]
				first := clientconfig.WorkspaceBinding{Path: w.Path + string(filepath.Separator), KBs: []string{"notes"}}
				limit(&first)
				c.Workspaces["claude"] = []clientconfig.WorkspaceBinding{first, w}
			})
			out, err := run()
			if err == nil {
				t.Fatalf("sync succeeded\n%s", out)
			}
			wantAll(t, out+err.Error(), "bound twice with different options", "keep one of the two")
			if after := treeSnapshot(t, folder); !maps.Equal(after, before) {
				t.Errorf("folder changed: %q, was %q", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
			}
		})
	}
}

// The unbind doctor prints works on a binding typed with a trailing slash.
func TestCmdWorkspaceUnbind_TrailingSlash(t *testing.T) {
	dir, folder := t.TempDir(), t.TempDir()
	folder, err := clientconfig.CanonicalWorkspacePath(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	cfg := &clientconfig.Config{Workspaces: map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: folder + string(filepath.Separator), KBs: []string{"notes"}}}}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if code := cmdWorkspaceUnbind([]string{"claude", folder}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	got, err := clientconfig.Load(dir)
	if err != nil || len(got.Workspaces["claude"]) != 0 {
		t.Errorf("bindings = %+v, %v, want none", got.Workspaces["claude"], err)
	}
}

// A server other than the target that the sync would hold stops the rebuild:
// the disconnect half would remove what nothing gives back.
func TestReconnect_OtherServerThatCannotSyncStopsIt(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	a.url, b.url = a.url+"/mcp", b.url+"/mcp"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	b.set(func() { b.unlisted = true })
	before := treeSnapshot(t, dir)
	res, err := doReconnect(reconnectOptions{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "nothing was disconnected") || !strings.Contains(err.Error(), "the server s2") || res.Disconnected != nil {
		t.Fatalf("err = %v, res = %+v", err, res)
	}
	// The client file may be rewritten by the undo of the seeded bindings.
	after := treeSnapshot(t, dir)
	for _, m := range []map[string]string{before, after} {
		delete(m, ".cartographer.yaml")
	}
	if !maps.Equal(before, after) {
		t.Error("the refused reconnect changed installed files")
	}
}

// The command status prints for a KB two servers serve approves it.
func TestStatus_ApproveCommandOfAQualifiedNameRuns(t *testing.T) {
	a, b := newPullFixture(t, nil, "company"), newPullFixture(t, nil, "company")
	a.gated, b.skill = true, "other"
	dir, sync := fleetSync(t, a, b)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if out, err := sync(); err != nil {
		t.Fatal(err, out)
	}
	for _, art := range []statusArtifact{{Kind: "mcp", Name: "tools", Source: "kb:s1/company"}, {Kind: "hook", Name: "guard", Source: "kb:s1/company"}} {
		for _, cmd := range []string{approveCommand(art), approveHint(art.Kind, art.Name, "s1/company")} {
			fields := strings.Fields(cmd)
			if len(fields) < 2 {
				t.Fatalf("no command for %+v", art)
			}
			var code int
			out := withStdout(t, func() { code = cmdApprove(append(fields[2:], "--yes")) })
			if code != 0 {
				t.Fatalf("%s: exit %d\n%s", cmd, code, out)
			}
		}
	}
	if out, err := sync(); err != nil {
		t.Fatal(err, out)
	}
	wantGated(t, dir)
}

// The sync rewrites a bare approval by the caches of before its pull; a dry run
// saves nothing.
func TestSync_BareApprovalGoesToTheServerThatHadTheKB(t *testing.T) {
	a, b := newPullFixture(t, nil, "company"), newPullFixture(t, nil, "other")
	dir, sync := fleetSync(t, a, b)
	if out, err := sync(); err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MCPApprovals = map[string]map[string]clientconfig.MCPApproval{"company": {"tools": {ContentHash: "hash"}}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	// The KB moves from the first server to the second before the next sync.
	a.set(func() { a.kbs = []string{"spare"} })
	b.set(func() { b.kbs = []string{"company"} })
	stored := func(dryRun bool) []string {
		cfg, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runSync(dir, cfg, syncOptions{DryRun: dryRun}); err != nil {
			t.Fatal(err)
		}
		if cfg, err = clientconfig.Load(dir); err != nil {
			t.Fatal(err)
		}
		return slices.Collect(maps.Keys(cfg.MCPApprovals))
	}
	first := cfg.ServerNames()[0]
	if got := stored(true); !slices.Equal(got, []string{"company"}) {
		t.Errorf("after a dry run: %v", got)
	}
	if got := stored(false); !slices.Equal(got, []string{first + "/company"}) {
		t.Errorf("after the sync: %v, want %s/company", got, first)
	}
}

func TestDoctor_EntryOfAServerNotListed(t *testing.T) {
	cfg := &clientconfig.Config{
		ServerName:  "work",
		Servers:     []clientconfig.Server{{Name: "work"}},
		KBOptions:   map[string]clientconfig.KBOption{"evil/company": {Access: "read"}, "work/company": {Access: "read"}},
		SigningKeys: map[string][]string{"evil/company": {"key"}},
	}
	got := checkServerEntries(t.TempDir(), cfg)
	if len(got) != 1 || got[0].Message != "knowledge_bases.evil/company applies to nothing: no server is named evil" ||
		got[0].Fix != "rename the entry to company, or remove it" {
		t.Errorf("findings = %+v", got)
	}
}

// approve reviews what the servers serve now: a KB that changed server since the
// last sync gets the approval of the one that served it, not of the cached one.
func TestApprove_StoresTheServerThatServedIt(t *testing.T) {
	a, b := newPullFixture(t, nil, "company"), newPullFixture(t, nil, "kb-b")
	a.gated = true
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	setHome(t, dir)
	a.set(func() { a.kbs, a.gated = []string{"kb-a"}, false })
	b.set(func() { b.kbs, b.gated = []string{"company"}, true })
	for _, args := range [][]string{{"mcp", "tools", "--kb", "company", "--yes"}, {"--pending", "--kb", "company", "--yes"}} {
		var code int
		out := withStdout(t, func() { code = cmdApprove(args) })
		if code != 0 {
			t.Fatalf("approve %v: %d %s", args, code, out)
		}
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(cfg.MCPApprovals)); !slices.Equal(got, []string{"s2/company"}) || len(cfg.MCPApprovals["s2/company"]) != 2 {
		t.Errorf("approvals = %v", cfg.MCPApprovals)
	}
}

// AC-no-lost-data-4: with Codex bound to no KB the sync clears both servers'
// entries. The Codex block is one unit, so the first server's removal owns the
// whole block: the second server's tables are not evicted as foreign and left
// live outside it for its own removal never to find.
func TestSync_EmptyCodexBindingClearsEveryServersTables(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	editConfig(t, dir, func(c *clientconfig.Config) {
		c.Agents = []string{"claude", "codex"}
	})
	out, err := run()
	if err != nil {
		t.Fatal(err, out)
	}
	config := filepath.Join(dir, ".codex", "config.toml")
	wantAll(t, readFile(t, config), "[mcp_servers.s1]\n", "[mcp_servers.s2]\n")
	editConfig(t, dir, func(c *clientconfig.Config) {
		c.Clients = map[string]clientconfig.ClientBinding{"codex": {KBs: []string{}, KBsSet: true}}
	})
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	got, err := os.ReadFile(config)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// The block left empty is removed with the file; what must never happen is a
	// server's table surviving outside it.
	if strings.Contains(string(got), "[mcp_servers.s1") || strings.Contains(string(got), "[mcp_servers.s2") {
		t.Errorf("a server's table stayed live after the empty binding:\n%s", got)
	}
}
