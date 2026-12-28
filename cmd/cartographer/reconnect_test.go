package main

// `cartographer reconnect` (D142): a full disconnect + connect cycle that
// rebuilds a provider's configuration, preserving every setting.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// treeSnapshot lists every file under root with its content, so two
// configurations can be compared byte for byte.
func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		// The client-state lock file (D172) is created by any mutating path
		// and is empty by construction: it is infrastructure, not part of
		// what a rebuild reproduces.
		if rel == provisioning.ClientLockFileName {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

// A rebuild leaves exactly what a fresh connect would, and every setting
// survives the cycle: it is a rebuild, not a reset.
func TestDoReconnect_RebuildsAndPreservesSettings(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()

	opts := connectOptions{
		Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp",
		Name: "cartographer", Token: "${TOKEN}",
		PinKeys: []string{"alpha=" + strings.Repeat("ab", 32)},
	}
	if _, err := doConnect(opts); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	before := treeSnapshot(t, dir)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if strings.Join(res.Providers, ",") != "claude" {
		t.Fatalf("rebuilt providers = %v, want [claude]", res.Providers)
	}
	if res.Disconnected == nil || res.Connected == nil {
		t.Fatal("both halves of the cycle must be reported")
	}
	if len(res.LeftDisconnected) != 0 {
		t.Errorf("a successful rebuild reported providers left disconnected: %v", res.LeftDisconnected)
	}

	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("file set changed: %d files before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed across the rebuild:\n--- before\n%s\n--- after\n%s", name, content, after[name])
		}
	}

	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ServerURL != srv.URL+"/mcp" || cfg.ServerName != "cartographer" || cfg.TokenEnv() != "TOKEN" {
		t.Errorf("server settings did not survive: %+v", cfg)
	}
	if len(cfg.SigningKeys["alpha"]) != 1 {
		t.Errorf("pinned signing keys did not survive: %+v", cfg.SigningKeys)
	}
	if strings.Join(cfg.Agents, ",") != "claude" {
		t.Errorf("agents after rebuild = %v, want [claude]", cfg.Agents)
	}
}

// AC-backup-before-restore-11
func TestReconnect_KeepsTheCopies(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	// A workspace scope, so the connect half's sweep of the global one is not in play.
	copied := plantCopy(t, dir, "claude", "ws-000000000000")
	if _, err := doReconnect(reconnectOptions{Target: "all", Dir: dir}); err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if _, err := os.Stat(copied); err != nil {
		t.Errorf("reconnect removed a copy: %v", err)
	}
}

// reconnectArtifacts is a server's manifest of one skill, agent and hook, and
// the files claude gets for them.
func reconnectArtifacts(t *testing.T) (dir string, files map[string]string) {
	t.Helper()
	m := pulledManifestJSON{Revision: "rev1"}
	for _, a := range []struct{ kind, name, path, body string }{
		{"skill", "example", "SKILL.md", "# example"},
		{"agent", "helper", "helper.md", "---\nname: helper\ndescription: helps\n---\nhelp\n"},
		{"hook", "guard", "guard.sh", "#!/bin/sh\nexit 0\n"},
	} {
		bodies := []contract.ArtifactFile{{Path: a.path, Content: []byte(a.body)}}
		if a.kind == "hook" {
			bodies = append(bodies, contract.ArtifactFile{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"guard.sh"}`)})
		}
		art := pulledArtifactJSON{Kind: a.kind, Name: a.name, Source: "kb:alpha", ContentHash: contract.HashArtifactFiles(bodies)}
		for _, f := range bodies {
			art.Files = append(art.Files, pulledFileJSON{Path: f.Path, ContentB64: base64.StdEncoding.EncodeToString(f.Content)})
		}
		m.Artifacts = append(m.Artifacts, art)
	}
	manifest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`))
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(manifest)}},
		}})
	}))
	t.Cleanup(srv.Close)
	dir = t.TempDir()
	connect := func() {
		t.Helper()
		if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Token: "${TOKEN}"}); err != nil {
			t.Fatalf("doConnect: %v", err)
		}
	}
	connect()
	// A KB hook waits for an approval: give it, and connect again.
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range m.Artifacts {
		if a.Kind == "hook" {
			if err := cfg.ApproveMCP("alpha", "hook/"+a.Name, a.ContentHash, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	connect()
	lock, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	files = map[string]string{}
	for _, mf := range lock.ForProvider("claude").Managed {
		var path string
		switch mf.Kind + "/" + mf.Name {
		case "skill/example":
			path = filepath.Join(dir, ".claude", "skills", "example", "SKILL.md")
		case "agent/helper":
			path = filepath.Join(dir, ".claude", "agents", "helper.md")
		case "hook/guard":
			path = filepath.Join(dir, ".claude", "hooks", "guard", "guard.sh")
		default:
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[mf.Kind+"/"+mf.Name] = path + "\x00" + string(data)
	}
	if len(files) != 3 {
		t.Fatalf("installed %d of 3 artifacts: %v", len(files), files)
	}
	return dir, files
}

func editArtifacts(t *testing.T, files map[string]string) {
	t.Helper()
	for key, f := range files {
		path, _, _ := strings.Cut(f, "\x00")
		if err := os.WriteFile(path, []byte("mine "+key), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// AC-backup-before-restore-14
func TestReconnect_CopiesEditedArtifactsFirst(t *testing.T) {
	dir, files := reconnectArtifacts(t)
	root := filepath.Join(dir, provisioning.BackupDirName)
	if _, err := doReconnect(reconnectOptions{Target: "all", Dir: dir}); err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("a matching artifact was copied: %v", err)
	}
	editArtifacts(t, files)
	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	var out bytes.Buffer
	for _, c := range res.Copies {
		printEditedCopies(&out, c.Label, c.Copies, nil, nil)
	}
	for key, f := range files {
		path, server, _ := strings.Cut(f, "\x00")
		if data, _ := os.ReadFile(path); string(data) != server {
			t.Errorf("%s: installed file = %q, want the server's %q", key, data, server)
		}
		copied := filepath.Join(root, "claude", "global", filepath.FromSlash(key), "files", filepath.Base(path))
		if data, err := os.ReadFile(copied); string(data) != "mine "+key {
			t.Errorf("%s: copy = %q %v", key, data, err)
		}
		if !strings.Contains(out.String(), "kept a copy of your edits to "+key+" in ") {
			t.Errorf("no line for %s:\n%s", key, out.String())
		}
	}
}

// AC-backup-before-restore-15
func TestReconnect_CopyFailureRemovesNothing(t *testing.T) {
	dir, files := reconnectArtifacts(t)
	editArtifacts(t, files)
	// A file where the folder goes: no copy can be written, on every OS.
	if err := os.WriteFile(filepath.Join(dir, provisioning.BackupDirName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)
	_, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err == nil || !strings.HasPrefix(err.Error(), "reconnect stopped: could not keep a copy of your edits to ") ||
		!strings.HasSuffix(err.Error(), "; nothing was changed") {
		t.Errorf("error: %v", err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if code := cmdReconnect(nil); code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	after := treeSnapshot(t, dir)
	delete(after, ".cartographer-client.lock")
	delete(before, ".cartographer-client.lock")
	if !maps.Equal(before, after) {
		t.Errorf("files changed:\nbefore %v\nafter %v", before, after)
	}
}

// A dry run says what it would keep and writes nothing.
func TestReconnect_DryRunCopiesNothing(t *testing.T) {
	dir, files := reconnectArtifacts(t)
	editArtifacts(t, files)
	before := treeSnapshot(t, dir)
	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	var out bytes.Buffer
	for _, c := range res.Copies {
		printEditedCopies(&out, c.Label, c.Copies, nil, nil)
	}
	if !strings.Contains(out.String(), "would keep a copy of your edits to skill/example\n") {
		t.Errorf("no would keep line:\n%s", out.String())
	}
	if !maps.Equal(before, treeSnapshot(t, dir)) {
		t.Error("a dry run changed files")
	}
}

// A provider that was never connected is rebuilt anyway, and said to be.
func TestDoReconnect_ProviderNotPreviouslyConnected(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}

	res, err := doReconnect(reconnectOptions{Target: "codex", Dir: dir})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if strings.Join(res.Rebuilt, ",") != "codex" {
		t.Errorf("Rebuilt = %v, want [codex]", res.Rebuilt)
	}
	if _, err := os.Stat(filepath.Join(dir, ".codex", "config.toml")); err != nil {
		t.Errorf("codex was not configured: %v", err)
	}
}

// The invariant: a connect half that fails after a successful disconnect half
// must name the providers left without a configuration.
func TestDoReconnect_ConnectHalfFailsNamesDisconnected(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("CARTOGRAPHER_TEST_TOKEN", "a-token")
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", Auth: true, Token: "${CARTOGRAPHER_TEST_TOKEN}"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}

	// The private token file becomes a directory: the disconnect half keeps the
	// token and succeeds, the connect half cannot rewrite it and fails at its
	// last step.
	tokenPath := clientconfig.TokenPath(dir)
	if err := os.RemoveAll(tokenPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tokenPath, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err == nil {
		t.Fatal("doReconnect succeeded with an unwritable token file")
	}
	if strings.Join(res.LeftDisconnected, ",") != "claude" {
		t.Fatalf("LeftDisconnected = %v, want [claude]", res.LeftDisconnected)
	}
	recovery := reconnectRecoveryCommand(res.LeftDisconnected, res.ConnectOptions)
	for _, want := range []string{"cartographer connect", "claude", srv.URL} {
		if !strings.Contains(recovery, want) {
			t.Errorf("recovery command %q does not mention %q", recovery, want)
		}
	}
}

// --dry-run writes nothing at all: neither half touches disk.
func TestDoReconnect_DryRunWritesNothing(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","version":"1.4.0","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer"}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	before := treeSnapshot(t, dir)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir, DryRun: true})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if len(res.LeftDisconnected) != 0 {
		t.Errorf("a dry run cannot leave anything disconnected: %v", res.LeftDisconnected)
	}
	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Fatalf("dry run changed the file set: %d → %d", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("dry run rewrote %s", name)
		}
	}
}

// D142 WP1: the server version round-trips through the lockfile, and an
// unreachable server preserves what was recorded instead of erasing it.
func TestMaterializeForProviders_RecordsServerVersion(t *testing.T) {
	dir := t.TempDir()
	m := kbSkillManifest()

	if _, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "1.4.0", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materializeForProviders: %v", err)
	}
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("read lockfile: %v", err)
	}
	if got := lockFile.ForProvider("claude").ServerVersion; got != "1.4.0" {
		t.Fatalf("recorded server version = %q, want 1.4.0", got)
	}

	// An offline sync (empty version) must not erase the knowledge.
	if _, err := materializeForProviders(uniformManifests(m, []string{"claude"}), globalProjections([]string{"claude"}, dir), dir, "", false, false, portabilityOptions{}, nil); err != nil {
		t.Fatalf("materializeForProviders offline: %v", err)
	}
	lockFile, err = provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("read lockfile: %v", err)
	}
	if got := lockFile.ForProvider("claude").ServerVersion; got != "1.4.0" {
		t.Errorf("offline sync changed the recorded version to %q", got)
	}
}

// A lockfile written before D142 has no server_version and loads unchanged.
func TestLockFile_WithoutServerVersion(t *testing.T) {
	dir := t.TempDir()
	raw := `{"version":2,"providers":{"claude":{"applied_revision":"r1","provider":"claude","managed":[]}}}`
	if err := os.WriteFile(lockFilePath(dir), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		t.Fatalf("read lockfile: %v", err)
	}
	lock := lockFile.ForProvider("claude")
	if lock.ServerVersion != "" || lock.AppliedRevision != "r1" {
		t.Fatalf("pre-D142 lockfile changed meaning: %+v", lock)
	}
	// And it says nothing: an unknown version is never a server change.
	if notice := serverChangeNotice(dir, []string{"claude"}, "1.4.0"); notice != "" {
		t.Errorf("unknown recorded version produced a notice: %q", notice)
	}
}

// D142 WP2: one line, once per invocation, only when both versions are known
// and actually differ.
func TestServerChangeNotice(t *testing.T) {
	write := func(t *testing.T, versions map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		providers := map[string]any{}
		for p, v := range versions {
			entry := map[string]any{"applied_revision": "r1", "provider": p, "managed": []any{}}
			if v != "" {
				entry["server_version"] = v
			}
			providers[p] = entry
		}
		data, err := json.Marshal(map[string]any{"version": 2, "providers": providers})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lockFilePath(dir), data, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	for _, tc := range []struct {
		name     string
		recorded map[string]string
		live     string
		want     bool
	}{
		{"changed", map[string]string{"claude": "1.3.0"}, "1.4.0", true},
		{"equal", map[string]string{"claude": "1.4.0"}, "1.4.0", false},
		{"recorded unknown", map[string]string{"claude": ""}, "1.4.0", false},
		{"live unknown", map[string]string{"claude": "1.3.0"}, "", false},
		{"recorded dev", map[string]string{"claude": "dev"}, "1.4.0", false},
		{"live dev", map[string]string{"claude": "1.3.0"}, "dev", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, tc.recorded)
			notice := serverChangeNotice(dir, []string{"claude"}, tc.live)
			if (notice != "") != tc.want {
				t.Fatalf("notice = %q, want reported=%v", notice, tc.want)
			}
			if tc.want && !strings.Contains(notice, "cartographer reconnect") {
				t.Errorf("notice does not recommend reconnect: %q", notice)
			}
			// D220: `sync` phrases the same fact differently, but the two
			// wordings share one detection — they report on exactly the same
			// inputs.
			syncNotice := syncServerChangeNotice(dir, []string{"claude"}, tc.live)
			if (syncNotice != "") != tc.want {
				t.Fatalf("sync notice = %q, want reported=%v", syncNotice, tc.want)
			}
		})
	}

	// D220: the two wordings must not drift back into one. `status` and
	// `doctor` only observe, so they name the repairing command; `sync` is
	// already running the repair, so an imperative printed ahead of its output
	// reads as a prerequisite it is not.
	t.Run("sync wording carries no imperative", func(t *testing.T) {
		dir := write(t, map[string]string{"claude": "1.3.0"})
		notice := syncServerChangeNotice(dir, []string{"claude"}, "1.4.0")
		if strings.Contains(notice, "run `cartographer reconnect`") {
			t.Errorf("sync notice tells the user to reconnect: %q", notice)
		}
		for _, want := range []string{"the server changed", "1.3.0", "1.4.0", "this sync re-applies the current manifest", "cartographer reconnect"} {
			if !strings.Contains(notice, want) {
				t.Errorf("sync notice %q does not mention %q", notice, want)
			}
		}
		if notice == serverChangeNotice(dir, []string{"claude"}, "1.4.0") {
			t.Errorf("sync and status/doctor print the same sentence: %q", notice)
		}
	})

	// Several providers recording different old versions are one fact about
	// the server, so still exactly one line — naming both.
	dir := write(t, map[string]string{"claude": "1.3.0", "codex": "1.2.0"})
	notice := serverChangeNotice(dir, []string{"claude", "codex"}, "1.4.0")
	if strings.Count(notice, "\n") != 0 {
		t.Errorf("notice is not a single line: %q", notice)
	}
	for _, want := range []string{"1.3.0", "1.2.0", "1.4.0"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q does not mention %s", notice, want)
		}
	}
	// The same property holds for the `sync` wording: one line, both versions.
	syncNotice := syncServerChangeNotice(dir, []string{"claude", "codex"}, "1.4.0")
	if strings.Count(syncNotice, "\n") != 0 {
		t.Errorf("sync notice is not a single line: %q", syncNotice)
	}
	for _, want := range []string{"1.3.0", "1.2.0", "1.4.0"} {
		if !strings.Contains(syncNotice, want) {
			t.Errorf("sync notice %q does not mention %s", syncNotice, want)
		}
	}
}

// The recorded version reaches the status snapshot, and only a real difference
// is reported.
func TestSnapshotMaterializedVersions(t *testing.T) {
	s := statusSnapshot{
		Reachable: true, Server: "1.4.0",
		Providers: []providerStatus{
			{Name: "claude", Connected: true, ServerVersion: "1.3.0"},
			{Name: "codex", Connected: true, ServerVersion: "1.4.0"},
			{Name: "kiro", Connected: true, ServerVersion: ""},
			{Name: "opencode", Connected: false, ServerVersion: "1.1.0"},
		},
	}
	got := snapshotMaterializedVersions(s)
	sort.Strings(got)
	if strings.Join(got, ",") != "1.3.0" {
		t.Fatalf("snapshotMaterializedVersions = %v, want [1.3.0]", got)
	}
	s.Reachable = false
	if got := snapshotMaterializedVersions(s); got != nil {
		t.Errorf("unreachable server reported %v", got)
	}
}

const reconnectThreeKBs = `{"status":"ok","version":"1.4.0","kbs":[{"name":"kb-a"},{"name":"kb-b"},{"name":"kb-c"}]}`

// defaultBindingClient connects claude to three KBs, then returns the client to
// the shape an upgraded one has: no binding of its own, the three KBs known
// (#2763).
func defaultBindingClient(t *testing.T, srvURL string) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srvURL + "/mcp", Name: "cartographer", KBs: []string{"all"}}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ResetBinding("claude")
	// kb-gone is known but no longer mounted: a named list would fail on it.
	cfg.KnownKBs = []string{"kb-a", "kb-b", "kb-c", "kb-gone"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A client on the default binding with several KBs mounted ends connected with
// the same KBs and is never asked for --kb.
func TestDoReconnect_DefaultBindingKeepsKBs(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	defer srv.Close()
	dir := defaultBindingClient(t, srv.URL)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	if res.Connected == nil || len(res.LeftDisconnected) != 0 {
		t.Fatalf("not rebuilt: %+v", res)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cfg.BoundKBs("claude")
	if strings.Join(got, ",") != "kb-a,kb-b,kb-c" || strings.Join(cfg.Agents, ",") != "claude" {
		t.Errorf("bound KBs = %v, agents = %v", got, cfg.Agents)
	}
	if !cfg.FollowsServer("claude") {
		t.Error("the default binding must keep following the server (kbs: all)")
	}
}

// An explicit binding, with its lineage opt-outs, and a workspace binding come
// back as they were.
func TestDoReconnect_KeepsBindingLineageAndWorkspaces(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	defer srv.Close()
	dir := t.TempDir()
	ws := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer",
		KBs: []string{"kb-a", "kb-b"}, Exclude: []string{"kb-c"}}); err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-b"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := doReconnect(reconnectOptions{Target: "all", Dir: dir}); err != nil {
		t.Fatalf("doReconnect: %v", err)
	}
	after, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	own, explicit := after.BoundOwnKBs("claude")
	if !explicit || strings.Join(own, ",") != "kb-a,kb-b" || strings.Join(after.Clients["claude"].Exclude, ",") != "kb-c" {
		t.Errorf("binding = %v explicit=%v exclude=%v", own, explicit, after.Clients["claude"].Exclude)
	}
	if len(after.Workspaces["claude"]) != 1 {
		t.Errorf("workspace binding lost: %+v", after.Workspaces)
	}
}

// A rebuild that cannot proceed stops before the disconnect: the provider stays
// connected and the config as it was.
func TestDoReconnect_CannotRebuildDisconnectsNothing(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	defer srv.Close()
	dir := defaultBindingClient(t, srv.URL)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.KnownKBs = nil // nothing to carry over: the connect would ask for --kb
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, dir)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err == nil {
		t.Fatal("doReconnect succeeded without a KB selection")
	}
	if !strings.Contains(err.Error(), "nothing was disconnected") || res.Disconnected != nil || len(res.LeftDisconnected) != 0 {
		t.Errorf("err = %v, res = %+v", err, res)
	}
	after := treeSnapshot(t, dir)
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed although nothing was rebuilt", name)
		}
	}
	if got, _ := clientconfig.Load(dir); got == nil || strings.Join(got.Agents, ",") != "claude" {
		t.Errorf("claude no longer connected: %+v", got)
	}
}

// The recovery command carries the KBs of the binding, so it works as printed.
func TestReconnectRecoveryCommand_CarriesKBs(t *testing.T) {
	cmd := reconnectRecoveryCommand([]string{"claude"}, connectOptions{ServerURL: "http://example.com/mcp", KBs: []string{"kb-a", "kb-b"}, NoLineage: true, Exclude: []string{"kb-c"}})
	for _, want := range []string{"--kb kb-a --kb kb-b", "--no-lineage", "--exclude kb-c"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("%q lacks %q", cmd, want)
		}
	}
}

// A connect half that fails after the disconnect prints a command with --kb.
func TestDoReconnect_ConnectHalfFailureRecoveryHasKBs(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	defer srv.Close()
	dir := defaultBindingClient(t, srv.URL)
	t.Setenv("CARTOGRAPHER_TEST_TOKEN", "a-token")
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth, cfg.Token = true, "${CARTOGRAPHER_TEST_TOKEN}"
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	tokenPath := clientconfig.TokenPath(dir)
	_ = os.RemoveAll(tokenPath)
	if err := os.MkdirAll(filepath.Join(tokenPath, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err == nil {
		t.Skip("the token file did not block the connect half on this platform")
	}
	if len(res.LeftDisconnected) == 0 {
		t.Fatalf("the failure was caught by the preflight, not the connect half: %v", err)
	}
	if cmd := reconnectRecoveryCommand(res.LeftDisconnected, res.ConnectOptions); !strings.Contains(cmd, "--kb all") {
		t.Errorf("recovery command %q has no --kb", cmd)
	}
}

// A value that came from the server or the config never reaches a shell as code.
func TestReconnectRecoveryCommand_QuotesAndRefusesUnsafeNames(t *testing.T) {
	for _, bad := range []string{"kb;rm -rf x", "kb$(id)", "a`b`", "a|b", "a b"} {
		if cmd := recoveryCommandFor("linux", []string{"claude"}, connectOptions{ServerURL: "http://example.com/mcp", KBs: []string{"kb-a", bad}}); cmd != "" {
			t.Errorf("KB name %q printed: %q", bad, cmd)
		}
		if cmd := recoveryCommandFor("linux", []string{"claude"}, connectOptions{KBs: []string{"kb-a"}, Exclude: []string{bad}}); cmd != "" {
			t.Errorf("excluded name %q printed: %q", bad, cmd)
		}
	}
	cmd := recoveryCommandFor("linux", []string{"claude"}, connectOptions{ServerURL: "http://example.com/mcp?x=$(id);y", CAFile: "/tmp/my ca.pem"})
	for _, want := range []string{"--server-url 'http://example.com/mcp?x=$(id);y'", "--ca-file '/tmp/my ca.pem'"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("%q lacks %q", cmd, want)
		}
	}
	if cmd := recoveryCommandFor("windows", []string{"claude"}, connectOptions{ServerURL: "http://example.com/mcp?a=1;b"}); cmd != "" {
		t.Errorf("a Windows-unsafe URL printed: %q", cmd)
	}
}

// The workspace bindings stay in the file through the disconnect half.
func TestDoReconnect_DisconnectHalfKeepsWorkspaceBindings(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	defer srv.Close()
	dir := t.TempDir()
	ws := t.TempDir()
	if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a", "kb-b"}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspaceWith("claude", ws, []string{"kb-b"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := doDisconnectLocked(disconnectOptions{Providers: []string{"claude"}, Dir: dir, KeepToken: true, KeepTray: true, KeepBindings: true}); err != nil {
		t.Fatal(err)
	}
	after, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Workspaces["claude"]) != 1 {
		t.Errorf("workspace binding dropped by the disconnect half: %+v", after.Workspaces)
	}
}

// Two providers on Windows: a comma is not printable, so one command each.
func TestReconnectRecoveryCommand_WindowsTwoProviders(t *testing.T) {
	cmd := recoveryCommandFor("windows", []string{"claude", "codex"}, connectOptions{ServerURL: "http://example.com/mcp"})
	lines := strings.Split(cmd, "\n")
	if len(lines) != 2 || strings.Contains(cmd, ",") || !strings.Contains(lines[0], "--agents claude") || !strings.Contains(lines[1], "--agents codex") {
		t.Errorf("command = %q", cmd)
	}
	if got := recoveryCommandFor("linux", []string{"claude", "codex"}, connectOptions{}); got != "cartographer connect --agents 'claude,codex'" {
		t.Errorf("posix = %q", got)
	}
}

// A server that does not answer is a rebuild that cannot proceed: nothing is
// pruned, the provider stays connected.
func TestDoReconnect_UnreachableServerDisconnectsNothing(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	dir := defaultBindingClient(t, srv.URL)
	srv.Close() // the port is closed from here on
	before := treeSnapshot(t, dir)

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir})
	if err == nil {
		t.Fatal("doReconnect succeeded against a closed port")
	}
	if !strings.Contains(err.Error(), "nothing was disconnected") || !strings.Contains(err.Error(), "unreachable") || res.Disconnected != nil {
		t.Errorf("err = %v, res = %+v", err, res)
	}
	after := treeSnapshot(t, dir)
	if len(before) != len(after) {
		t.Errorf("files pruned: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed", name)
		}
	}
}

// A dry run refuses like the real command when the server does not answer.
func TestDoReconnect_DryRunRefusesWhenServerDown(t *testing.T) {
	srv := multiKBServer(t, reconnectThreeKBs)
	dir := defaultBindingClient(t, srv.URL)
	srv.Close()

	res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir, DryRun: true})
	if err == nil {
		t.Fatal("dry run planned a rebuild against a closed port")
	}
	if !strings.Contains(err.Error(), "nothing was disconnected") || !strings.Contains(err.Error(), "unreachable") || res.Disconnected != nil {
		t.Errorf("err = %v, res = %+v", err, res)
	}
}

// A reachable server that no longer advertises a configured KB is a rebuild
// that cannot proceed: nothing is pruned, in a dry run too.
func TestDoReconnect_StaleKBDisconnectsNothing(t *testing.T) {
	for _, dry := range []bool{false, true} {
		health := reconnectThreeKBs
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				mu.Lock()
				h := health
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(h))
				return
			}
			var req struct {
				ID int `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"content": []map[string]string{{"type": "text", "text": `{"revision":"test","artifacts":[]}`}},
			}})
		}))
		dir := t.TempDir()
		if _, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"kb-a", "kb-c"}}); err != nil {
			t.Fatalf("doConnect: %v", err)
		}
		before := treeSnapshot(t, dir)
		mu.Lock()
		health = `{"status":"ok","version":"1.4.0","kbs":[{"name":"kb-a"},{"name":"kb-b"}]}`
		mu.Unlock()

		res, err := doReconnect(reconnectOptions{Target: "all", Dir: dir, DryRun: dry})
		if err == nil {
			t.Fatalf("dry=%v: doReconnect succeeded with kb-c no longer advertised", dry)
		}
		if !strings.Contains(err.Error(), "nothing was disconnected") || !strings.Contains(err.Error(), "kb-c") || res.Disconnected != nil {
			t.Errorf("dry=%v: err = %v, res = %+v", dry, err, res)
		}
		after := treeSnapshot(t, dir)
		if len(before) != len(after) {
			t.Errorf("dry=%v: files pruned: %d before, %d after", dry, len(before), len(after))
		}
		for name, content := range before {
			if after[name] != content {
				t.Errorf("dry=%v: %s changed", dry, name)
			}
		}
		srv.Close()
	}
}

// A workspace is copied only where the disconnect half removes: an edited
// artifact it keeps, and an unbound section, are not copied and cannot stop the
// rebuild; an edit hidden behind a missing registration is pruned, so it is.
func TestReconnect_WorkspaceCopiesOnlyWhatItRemoves(t *testing.T) {
	dir := t.TempDir()
	// Canonical, as sync records it: a temp path may go through a link or a
	// Windows short name, and would then match no binding.
	ws, err := clientconfig.CanonicalWorkspacePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := provisioning.Apply(contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{
		{Kind: "agent", Name: "helper", Source: "bundle", BuiltIn: true, ContentHash: "h-agent",
			Files: []contract.ArtifactFile{{Path: "helper.md", Content: []byte("---\nname: helper\ndescription: helps\n---\nhelp\n")}}},
		{Kind: "hook", Name: "guard", Source: "bundle", BuiltIn: true, ContentHash: "h-hook",
			Files: []contract.ArtifactFile{
				{Path: "guard.sh", Content: []byte("#!/bin/sh\nexit 0\n")},
				{Path: "hook.json", Content: []byte(`{"event":"SessionStart","command":"guard.sh"}`)},
			}},
	}}, provisioning.ApplyOptions{
		Provider: configurator.ProviderClaudeCode, BaseDir: ws, Scope: contract.ScopeProject,
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	lock := res.NewLock
	lock.BaseDir = ws
	lf := provisioning.LockFile{}
	lf.SetProjection(provisioning.Projection{Provider: "claude", Workspace: ws}, lock)
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(ws, ".claude", "agents", "helper.md")
	script := filepath.Join(ws, ".claude", "hooks", "guard", "guard.sh")
	for _, path := range []string{agent, script} {
		if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The hook's registration goes: the prune takes it, edit and all.
	if err := os.Remove(filepath.Join(ws, ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	bound := &clientconfig.Config{}
	if err := bound.BindWorkspaceWith("claude", ws, []string{"alpha"}, clientconfig.BindOptions{}); err != nil {
		t.Fatal(err)
	}

	got, err := keepReconnectCopies(dir, bound, []string{"claude"}, false)
	if err != nil {
		t.Fatalf("keepReconnectCopies: %v", err)
	}
	if len(got) != 1 || len(got[0].Copies) != 1 || got[0].Copies[0].Name != "guard" {
		t.Errorf("copies = %+v, want the pruned hook alone", got)
	}
	got, err = keepReconnectCopies(dir, &clientconfig.Config{}, []string{"claude"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("unbound workspace: copies = %+v, err = %v, want none", got, err)
	}

	// Only the kept agent is edited and no copy can be written: nothing to stop.
	if err := os.RemoveAll(filepath.Dir(script)); err != nil {
		t.Fatal(err)
	}
	blocked := t.TempDir()
	if err := provisioning.WriteLockFile(lockFilePath(blocked), lf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, provisioning.BackupDirName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = keepReconnectCopies(blocked, bound, []string{"claude"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("kept artifact: copies = %+v, err = %v, want none", got, err)
	}
}

// A skill two projections of a workspace share is not pruned when one of them
// is rebuilt, but the connect half rewrites it: the edit is copied first. With
// both rebuilt the edited file is kept and nothing overwrites it.
func TestReconnect_CopiesAnEditedSharedWorkspaceSkill(t *testing.T) {
	ws, dir := t.TempDir(), t.TempDir()
	cfg := &clientconfig.Config{}
	for _, p := range []string{"codex", "antigravity"} {
		if err := cfg.BindWorkspaceWith(p, ws, []string{"alpha"}, clientconfig.BindOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	ws = cfg.WorkspaceBindings("codex")[0].Path
	res, err := provisioning.Apply(contract.Manifest{Revision: "r", Artifacts: []contract.Artifact{
		{Kind: "skill", Name: "notes", Source: "bundle", BuiltIn: true, ContentHash: "h-skill",
			Files: []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte("---\nname: notes\ndescription: notes\n---\nnotes\n")}}},
	}}, provisioning.ApplyOptions{Provider: configurator.ProviderCodex, BaseDir: ws, Scope: contract.ScopeProject})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	lock := res.NewLock
	lock.BaseDir = ws
	lf := provisioning.LockFile{}
	lf.SetProjection(provisioning.Projection{Provider: "codex", Workspace: ws}, lock)
	lf.SetProjection(provisioning.Projection{Provider: "antigravity", Workspace: ws}, lock)
	if err := provisioning.WriteLockFile(lockFilePath(dir), lf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".agents", "skills", "notes", "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := keepReconnectCopies(dir, cfg, []string{"codex"}, false)
	if err != nil {
		t.Fatalf("keepReconnectCopies: %v", err)
	}
	if len(got) != 1 || len(got[0].Copies) != 1 {
		t.Fatalf("copies = %+v, want the shared skill", got)
	}
	data, err := os.ReadFile(filepath.Join(got[0].Copies[0].Dir, "files", "SKILL.md"))
	if err != nil || string(data) != "mine" {
		t.Errorf("copy = %q, %v, want the edit", data, err)
	}

	got, err = keepReconnectCopies(dir, cfg, []string{"codex", "antigravity"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("both rebuilt: copies = %+v, err = %v, want none", got, err)
	}
}
