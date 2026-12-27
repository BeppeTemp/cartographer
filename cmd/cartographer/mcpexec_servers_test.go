package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const launchDesc = `{"type":"stdio","command":"sh","env":{"API_TOKEN":"${secret:svc#TOKEN}"}}`

// launchServerFake is one server of the list: it records what it is asked, and
// with which token, and answers its own secret.
type launchServerFake struct {
	name, token, url string
	kbs              []string
	arts             map[string][]contract.Artifact // by KB
	mu               sync.Mutex
	asked            []string // "tool kb"
	auth             []string
}

func (f *launchServerFake) secret() string { return "value-of-" + f.name }

func (f *launchServerFake) log() (asked, auth []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...), append([]string(nil), f.auth...)
}

func (f *launchServerFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked, f.auth = nil, nil
}

func newLaunchServer(t *testing.T, name string, kbs ...string) *launchServerFake {
	t.Helper()
	f := &launchServerFake{name: name, token: "token-" + name, kbs: kbs, arts: map[string][]contract.Artifact{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.URL.Path == "/health" {
			var list []map[string]string
			for _, kb := range f.kbs {
				list = append(list, map[string]string{"name": kb})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "test", "mount_mode": "routed", "routed_path": "/mcp/routed", "kbs": list})
			return
		}
		var req struct {
			ID     any `json:"id"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		kb, _ := req.Params.Arguments["kb"].(string)
		if kb == "" {
			kb = r.URL.Query().Get("kb")
		}
		tool := req.Params.Name
		f.mu.Lock()
		f.asked = append(f.asked, tool+" "+kb)
		f.mu.Unlock()
		var answer any
		switch {
		case strings.HasSuffix(tool, "secret_resolve"):
			answer = map[string]any{"TOKEN": map[string]string{"target": "secrets/" + f.name, "value": f.secret()}}
		case strings.HasSuffix(tool, "artifact_read"):
			answer = map[string]string{"content": launchDesc}
		default:
			wired := []any{}
			for _, a := range f.arts[kb] {
				var files []map[string]any
				for _, file := range a.Files {
					files = append(files, map[string]any{"path": file.Path, "executable": file.Executable, "content_b64": base64.StdEncoding.EncodeToString(file.Content)})
				}
				wired = append(wired, map[string]any{"kind": a.Kind, "name": a.Name, "source": a.Source, "content_hash": a.ContentHash, "files": files})
			}
			answer = map[string]any{"artifacts": wired}
		}
		text, _ := json.Marshal(answer)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}}})
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func launchArtifact(kind, name, kb string, files ...contract.ArtifactFile) contract.Artifact {
	return contract.Artifact{Kind: kind, Name: name, Source: "kb:" + kb, ContentHash: provisioning.ContentHashFiles(files), Files: files}
}

// launchHome is a client of the two servers, its caches as a sync leaves them.
func launchHome(t *testing.T, a, b *launchServerFake) string {
	t.Helper()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{Agents: []string{"claude"}, Servers: []clientconfig.Server{
		{Name: a.name, URL: a.url, Auth: true, Token: a.token},
		{Name: b.name, URL: b.url, Auth: true, Token: b.token},
	}}
	cfg.ServerName, cfg.ServerURL, cfg.Auth, cfg.Token = a.name, a.url, true, a.token
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var views []*clientconfig.Config
	serves := map[string][]string{}
	for _, f := range []*launchServerFake{a, b} {
		v, err := cfg.ForServer(f.name)
		if err != nil {
			t.Fatal(err)
		}
		v.KnownKBs, v.ServerRoutedPath = f.kbs, "/mcp/routed"
		views, serves[f.name] = append(views, v), f.kbs
	}
	names, _ := kbHome(serves, nil)
	cfg.MergeServers(views, names, serves)
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return dir
}

// approveLaunch records the approval of launchDesc for kb, bound to the secret
// of server f.
func approveLaunch(t *testing.T, dir, kb string, f *launchServerFake) {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	hash := contract.HashArtifactFiles([]contract.ArtifactFile{{Path: "svc.json", Content: []byte(launchDesc)}})
	binding := contract.SecretBinding(map[string]string{"svc#TOKEN": "secrets/" + f.name})
	if err := cfg.ApproveBound(kb, "svc", hash, "", "", binding, "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// execRef runs `mcp exec ref` with the production dependencies.
func execRef(t *testing.T, ref string) (int, string, *mcpexec.Launch) {
	t.Helper()
	old := mcpExecRun
	defer func() { mcpExecRun = old }()
	var started *mcpexec.Launch
	mcpExecRun = func(l *mcpexec.Launch) (int, error) { started = l; return 0, nil }
	var code int
	errOut := withStderr(t, func() { code = cmdMCPExec([]string{ref}) })
	return code, errOut, started
}

func wantOnlyOwnToken(t *testing.T, servers ...*launchServerFake) {
	t.Helper()
	for _, f := range servers {
		_, auth := f.log()
		for _, got := range auth {
			if got != "" && got != "Bearer "+f.token {
				t.Errorf("%s was sent %q", f.name, got)
			}
		}
	}
}

func launchEnvHas(l *mcpexec.Launch, want string) bool {
	return l != nil && strings.Contains(strings.Join(l.Env, "\n")+"\n", want+"\n")
}

func TestMCPExecAsksTheServerOfTheKB(t *testing.T) {
	a, b := newLaunchServer(t, "work", "company"), newLaunchServer(t, "evil", "company", "tools")
	dir := launchHome(t, a, b)
	approveLaunch(t, dir, "tools", b)
	approveLaunch(t, dir, "work/company", a)
	approveLaunch(t, dir, "evil/company", b)

	for ref, f := range map[string]*launchServerFake{"tools/svc": b, "work/company/svc": a, "evil/company/svc": b, "evil/tools/svc": b} {
		a.reset()
		b.reset()
		code, errOut, l := execRef(t, ref)
		if code != 0 || !launchEnvHas(l, "API_TOKEN="+f.secret()) {
			t.Fatalf("%s: code %d, stderr %q", ref, code, errOut)
		}
		other := a
		if f == a {
			other = b
		}
		if asked, _ := other.log(); len(asked) != 0 {
			t.Errorf("%s: %s was asked %v", ref, other.name, asked)
		}
		asked, _ := f.log()
		for _, q := range asked {
			if strings.Contains(q, "/") {
				t.Errorf("%s: the request carries the prefix: %q", ref, q)
			}
		}
		wantOnlyOwnToken(t, a, b)
	}

	a.reset()
	b.reset()
	code, errOut, l := execRef(t, "company/svc")
	if code != 1 || l != nil || !strings.Contains(errOut, `KB "company" is served by work and evil`) {
		t.Fatalf("bare name: code %d, stderr %q", code, errOut)
	}
	askedA, _ := a.log()
	askedB, _ := b.log()
	if len(askedA)+len(askedB) != 0 {
		t.Errorf("a refused name was asked: %v %v", askedA, askedB)
	}
	if code, errOut, _ := execRef(t, "gone/company/svc"); code != 1 || !strings.Contains(errOut, `no server named "gone"`) {
		t.Errorf("unlisted server: code %d, stderr %q", code, errOut)
	}
}

func TestLaunchServer_HandedDownAndUnknownNames(t *testing.T) {
	a, b := newLaunchServer(t, "work", "notes"), newLaunchServer(t, "evil", "tools")
	dir := launchHome(t, a, b)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	view, err := cfg.ForServer("evil")
	if err != nil {
		t.Fatal(err)
	}
	view.Ancestors = []string{"base"}
	work, err := cfg.ForServer("work")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MergeServers([]*clientconfig.Config{work, view}, cfg.KnownKBs, map[string][]string{"work": {"notes"}, "evil": {"tools"}})
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if cfg, err = clientconfig.Load(dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"base": "evil", "nobody": "", "notes": "work"} {
		if server, _, err := launchServer(cfg, name); err != nil || server != want {
			t.Errorf("launchServer(%q) = %q, %v; want %q", name, server, err, want)
		}
	}
	if namesServerOnly(cfg, "notes") || !namesServerOnly(cfg, "work") {
		t.Error("namesServerOnly")
	}
}

// The commands that approve, probe and start an MCP descriptor, and the entry
// sync writes, all reach the server of the KB.
func TestApprovedDescriptorOfTheSecondServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the descriptor runs sh")
	}
	// sync writes the launcher entry only when the command is on PATH.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "cartographer"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	a, b := newLaunchServer(t, "work", "company"), newLaunchServer(t, "evil", "company")
	file := contract.ArtifactFile{Path: "svc.json", Content: []byte(launchDesc)}
	b.arts["company"] = []contract.Artifact{launchArtifact("mcp", "svc", "company", file)}
	dir := launchHome(t, a, b)
	sync := func() {
		t.Helper()
		cfg, err := clientconfig.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runSync(dir, cfg, syncOptions{Streams: syncStreams{Out: os.Stdout, Err: os.Stdout}}); err != nil {
			t.Fatal(err)
		}
	}
	sync()

	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() { code = cmdApprove([]string{"mcp", "svc", "--kb", "evil/company", "--yes"}) })
	})
	if code != 0 || !strings.Contains(out, "secrets/evil") {
		t.Fatalf("approve: code %d, out %q, stderr %q", code, out, errOut)
	}
	sync()

	raw, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	args := written.MCPServers["svc"].Args
	if len(args) != 3 || args[2] != "evil/company/svc" {
		t.Fatalf("entry args = %v in %s", args, raw)
	}
	a.reset()
	code, errOut, l := execRef(t, args[2])
	if code != 0 || !launchEnvHas(l, "API_TOKEN="+b.secret()) {
		t.Fatalf("the written entry: code %d, stderr %q", code, errOut)
	}
	if asked, _ := a.log(); len(asked) != 0 {
		t.Errorf("work was asked %v", asked)
	}
	resolved, err := probeResolve(context.Background(), "evil/company/svc")
	if err != nil || !launchEnvHas(resolved, "API_TOKEN="+b.secret()) {
		t.Fatalf("probe resolution: %v", err)
	}
	out = withStdout(t, func() {
		errOut = withStderr(t, func() { code = cmdMCPProbe([]string{"--timeout", "1s", "evil/company/svc"}) })
	})
	if !strings.Contains(out, "probe evil/company/svc") {
		t.Errorf("probe: code %d, out %q, stderr %q", code, out, errOut)
	}
	wantOnlyOwnToken(t, a, b)
}

func TestRunAsksTheServerOfTheKB(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("run is not supported on windows")
	}
	a, b := newLaunchServer(t, "work", "company"), newLaunchServer(t, "evil", "company")
	skill := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: deploy\ndescription: Use when testing.\nrun_env:\n  - \"V=${secret:svc#TOKEN}\"\n---\nbody\n")},
		{Path: "scripts/go.sh", Content: []byte("#!/bin/sh\necho \"${#V}\"\n"), Executable: true},
	}
	b.arts["company"] = []contract.Artifact{launchArtifact("skill", "deploy", "company", skill...)}
	dir := launchHome(t, a, b)
	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() { code = cmdApprove([]string{"skill", "deploy", "--kb", "evil/company", "--yes"}) })
	})
	if code != 0 || !strings.Contains(out, "secrets/evil") {
		t.Fatalf("approve: code %d, out %q, stderr %q", code, out, errOut)
	}
	old := runDepsFn
	defer func() { runDepsFn = old }()
	runDepsFn = func() (mcpexec.RunDeps, error) {
		d, err := productionRunDeps()
		d.ClientDir = dir
		return d, err
	}
	a.reset()
	out = withStdout(t, func() {
		errOut = withStderr(t, func() { code = run([]string{"run", "evil/company/deploy/scripts/go.sh"}) })
	})
	if want := "13\n"; code != 0 || out != want {
		t.Fatalf("run: code %d, out %q, stderr %q", code, out, errOut)
	}
	asked, _ := a.log()
	for _, q := range asked {
		if !strings.HasSuffix(q, "sync_pull company") {
			t.Errorf("work was asked %q", q)
		}
	}
	errOut = withStderr(t, func() { code = run([]string{"run", "company/deploy/scripts/go.sh"}) })
	if code != 125 || !strings.Contains(errOut, "served by work and evil") {
		t.Errorf("bare name: code %d, stderr %q", code, errOut)
	}
	wantOnlyOwnToken(t, a, b)
}

// A KB that changed server since the last sync: approve asks the server that
// served the descriptor for its secret targets, never the cached one.
func TestApprove_AsksTheServingServerForTheTargets(t *testing.T) {
	a, b := newLaunchServer(t, "work", "company"), newLaunchServer(t, "evil", "other")
	file := contract.ArtifactFile{Path: "svc.json", Content: []byte(launchDesc)}
	b.arts["company"] = []contract.Artifact{launchArtifact("mcp", "svc", "company", file)}
	dir := launchHome(t, a, b)
	a.kbs, b.kbs = []string{"more"}, []string{"company", "other"}

	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() { code = cmdApprove([]string{"mcp", "svc", "--kb", "company", "--yes"}) })
	})
	if code != 0 || !strings.Contains(out, "secrets/evil") {
		t.Fatalf("approve: code %d, out %q, stderr %q", code, out, errOut)
	}
	asked, _ := a.log()
	if slices.ContainsFunc(asked, func(s string) bool { return strings.Contains(s, "secret_resolve") }) {
		t.Errorf("work was asked %v", asked)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.MCPApprovals["evil/company"]["svc"]; !ok || len(cfg.MCPApprovals) != 1 {
		t.Errorf("approvals = %v", cfg.MCPApprovals)
	}
}

// A KB that changed server since the last sync: the approval given for the old
// one does not let run, probe or approve --pending take the new one's copy.
func TestAnotherServersApprovalDoesNotStandBeforeTheSync(t *testing.T) {
	a, b := newLaunchServer(t, "work", "company"), newLaunchServer(t, "evil", "other")
	file := contract.ArtifactFile{Path: "svc.json", Content: []byte(launchDesc)}
	skill := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("---\nname: deploy\ndescription: Use when testing.\n---\nbody\n")},
		{Path: "scripts/go.sh", Content: []byte("#!/bin/sh\necho ran\n"), Executable: true},
	}
	b.arts["company"] = []contract.Artifact{launchArtifact("mcp", "svc", "company", file), launchArtifact("skill", "deploy", "company", skill...)}
	dir := launchHome(t, a, b)
	approveLaunch(t, dir, "work/company", a)
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.ApproveMCP("work/company", "skill/deploy", contract.HashArtifactFiles(skill), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	a.kbs, b.kbs = []string{"more"}, []string{"company", "other"}

	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() { code = run([]string{"mcp", "probe", "company/svc"}) })
	})
	if code == 0 || !strings.Contains(errOut, "is not approved") {
		t.Errorf("probe: code %d, out %q, stderr %q", code, out, errOut)
	}
	out = withStdout(t, func() {
		errOut = withStderr(t, func() { code = cmdApprove([]string{"--pending", "--kb", "company", "--yes"}) })
	})
	if !strings.Contains(out, "svc") || !strings.Contains(out, "deploy") {
		t.Errorf("pending: code %d, out %q, stderr %q", code, out, errOut)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// The approvals just given are evil's: take them back, work's stay.
	if cfg, err = clientconfig.Load(dir); err != nil {
		t.Fatal(err)
	}
	delete(cfg.MCPApprovals, "evil/company")
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	old := runDepsFn
	defer func() { runDepsFn = old }()
	runDepsFn = func() (mcpexec.RunDeps, error) {
		d, err := productionRunDeps()
		d.ClientDir = dir
		return d, err
	}
	out = withStdout(t, func() {
		errOut = withStderr(t, func() { code = run([]string{"run", "company/deploy/scripts/go.sh"}) })
	})
	if code != 125 || out != "" || !strings.Contains(errOut, "not approved") {
		t.Errorf("run: code %d, out %q, stderr %q", code, out, errOut)
	}
}
