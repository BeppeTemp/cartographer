package main

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// connectServer runs a connect of claude against one server of dir's list.
func connectServer(dir, name, url string, add bool, kbs ...string) (string, error) {
	var out bytes.Buffer
	_, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, Name: name, ServerURL: url,
		AddServer: add, KBs: kbs, Out: &out})
	return out.String(), err
}

func loadFor(t *testing.T, dir string) *clientconfig.Config {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// AC-client-multi-server-18
func TestConnect_ServerNameNotInListAdds(t *testing.T) {
	a, b, c := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b"), newPullFixture(t, nil, "kb-c")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	out, err := connectServer(dir, "s3", c.url+"/mcp", true)
	if err != nil {
		t.Fatal(err, out)
	}
	wantAll(t, out, "added server s3 ("+c.url+"/mcp)")
	wantAll(t, readAll(t, dir), "tool-kb-a", "tool-kb-b", "tool-kb-c")
	if got := loadFor(t, dir).ServerNames(); strings.Join(got, " ") != "s1 s2 s3" {
		t.Errorf("servers = %v", got)
	}
	// An existing name updates its entry.
	moved := newPullFixture(t, nil, "kb-c")
	if out, err = connectServer(dir, "s3", moved.url+"/mcp", false); err != nil {
		t.Fatal(err, out)
	}
	view, err := loadFor(t, dir).ForServer("s3")
	if err != nil || view.ServerURL != moved.url+"/mcp" || len(view.ServerNames()) != 3 || strings.Contains(out, "added server") {
		t.Errorf("update: %v %v\n%s", view, err, out)
	}
}

// AC-client-multi-server-18
func TestConnect_NoServerNameTargetsFirst(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1/mcp"}, &pullFixture{url: "http://127.0.0.1:2/mcp"})
	view, add, err := connectTarget(cfg, "", "", false)
	if err != nil || add || view.ServerName != "s1" {
		t.Fatal(view, add, err)
	}
	cfg.Servers = cfg.Servers[:1]
	if _, add, err = connectTarget(cfg, "", "http://127.0.0.1:9/mcp", true); err != nil || add {
		t.Errorf("a sole server still moves: %v %v", add, err)
	}
}

// AC-client-multi-server-18
func TestConnect_SeveralServersNoNameIsError(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "http://127.0.0.1:1/mcp"}, &pullFixture{url: "http://127.0.0.1:2/mcp"})
	_, _, err := connectTarget(cfg, "", "http://127.0.0.1:9/mcp", true)
	if err == nil {
		t.Fatal("accepted")
	}
	wantAll(t, err.Error(), "s1, s2", "--server-name <name>")
}

func TestConnect_LeavesTheOtherServersAlone(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b", "kb-x")
	dir, run := fleetSync(t, a, b)
	cfg := loadFor(t, dir)
	if err := cfg.Bind("claude", "kb-a"); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if out, err := connectServer(dir, "s2", b.url+"/mcp", false, "kb-x"); err != nil {
		t.Fatal(err, out)
	}
	bound, _ := loadFor(t, dir).BoundOwnKBs("claude")
	if strings.Join(bound, " ") != "kb-a kb-x" {
		t.Errorf("bound = %v", bound)
	}
	got := readAll(t, dir)
	wantAll(t, got, "tool-kb-a", "tool-kb-x")
	if strings.Contains(got, "tool-kb-b") {
		t.Error("a KB outside the binding arrived")
	}
}

func TestConnect_NeverSavesAListThatDoesNotLoad(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	before := treeSnapshot(t, dir)
	for name, url := range map[string]string{"s3": a.url, "S1": "http://127.0.0.1:1/mcp"} {
		if out, err := connectServer(dir, name, url, true); err == nil {
			t.Errorf("%s accepted: %s", name, out)
		}
	}
	after := treeSnapshot(t, dir)
	delete(before, ".cartographer.lock")
	delete(after, ".cartographer.lock")
	if !maps.Equal(before, after) {
		t.Error("a refused connect wrote")
	}
}
