package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io/fs"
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
}

func newPullFixture(t *testing.T, key ed25519.PrivateKey, kbs ...string) *pullFixture {
	t.Helper()
	f := &pullFixture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.URL.Path == "/health" {
			var list []map[string]string
			for _, kb := range kbs {
				list = append(list, map[string]string{"name": kb})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "test", "kbs": list})
			return
		}
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		kb := r.URL.Query().Get("kb")
		content := []byte("---\nname: tool-" + kb + "\n---\n" + f.url + "\n")
		a := contract.Artifact{Kind: "skill", Name: "tool-" + kb, Source: "kb:" + kb,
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
		text, _ := json.Marshal(map[string]any{"artifacts": []any{wire}})
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}}})
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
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
