package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

func serversStatus(t *testing.T, dir string) statusSnapshot {
	t.Helper()
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return snapshotForConfig(dir, cfg, false)
}

func serversClaude(t *testing.T, s statusSnapshot) providerStatus {
	t.Helper()
	i := slices.IndexFunc(s.Providers, func(p providerStatus) bool { return p.Name == "claude" })
	if i < 0 {
		t.Fatalf("no claude provider: %+v", s)
	}
	return s.Providers[i]
}

// AC-client-multi-server-20
func TestStatus_TwoServersBlocks(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	s := serversStatus(t, dir)
	if p := serversClaude(t, s); s.State != "in_sync" || p.State != "in_sync" {
		t.Fatalf("state %s, provider %+v", s.State, p)
	}
	var out, errw bytes.Buffer
	printServerLines(&out, &errw, s)
	wantAll(t, out.String(), "server s1: "+a.url, "server s2: "+b.url, "kbs kb-a", "kbs kb-b", "mount mode: one endpoint per KB")

	b.set(func() { b.down = true })
	s = serversStatus(t, dir)
	out.Reset()
	printServerLines(&out, &errw, s)
	if p := serversClaude(t, s); s.State != "unavailable" || p.State != "in_sync" || s.Servers[1].Error == nil || s.Servers[0].Error != nil {
		t.Errorf("one server down: state %s, provider %+v\n%s", s.State, p, out.String())
	}
	wantAll(t, out.String(), "its KBs are held as they were", "kbs kb-b")

	a.set(func() { a.down = true })
	if s = serversStatus(t, dir); s.State != "unavailable" || len(s.Servers) != 2 || serversClaude(t, s).State != "unknown" {
		t.Errorf("every server down: %+v", s)
	}
}

// AC-surveyor-tray-warning-22
func TestStatus_TwoServersSurveyorFailing(t *testing.T) {
	a, b := newPullFixture(t, nil, "shared", "kb-a"), newPullFixture(t, nil, "shared", "kb-b")
	b.skill, b.failing = "other", "shared"
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	s := serversStatus(t, dir)
	if len(s.Servers[0].SurveyorFailing) != 0 || len(s.Servers[1].SurveyorFailing) != 1 || len(s.SurveyorFailing) != 1 {
		t.Fatalf("servers = %+v", s.Servers)
	}
	line := s.SurveyorFailing[0]
	if !strings.HasPrefix(line, "Surveyor on ") || strings.HasPrefix(line, "Surveyor on shared:") {
		t.Fatalf("not the merged name: %q", line)
	}
	var out, errw bytes.Buffer
	printServerLines(&out, &errw, s)
	if i := strings.Index(out.String(), "server s2:"); i < 0 || strings.Index(out.String(), "  "+line) < i {
		t.Errorf("line outside its server's block:\n%s", out.String())
	}
}

// AC-client-multi-server-20
func TestStatus_OneServerUnchanged(t *testing.T) {
	var out, errw bytes.Buffer
	printServerLines(&out, &errw, statusSnapshot{Reachable: true, State: "version_skew", Client: "1.0.0", Server: "1.1.0",
		ServerURL: "https://example.com", SkippedKBs: []client.SkippedKB{{Name: "kb-a", Reason: "broken"}}})
	want := "client 1.0.0 — server 1.1.0 (https://example.com)\n" +
		"version skew: client 1.0.0 ≠ server 1.1.0\n" +
		"KB not mounted: kb-a — broken\n"
	if out.String() != want || errw.Len() != 0 {
		t.Errorf("output = %q %q, want %q", out.String(), errw.String(), want)
	}
}

// AC-client-multi-server-28
func TestStatus_SkippedKBAgreesWithSync(t *testing.T) {
	list := map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"shared", "kb-b"}, KBsSet: true}}
	for name, bind := range map[string]func(*clientconfig.Config){
		"follower": func(*clientconfig.Config) {},
		"list":     func(c *clientconfig.Config) { c.Clients = list },
		"transversal": func(c *clientconfig.Config) {
			c.KBOptions = map[string]clientconfig.KBOption{"shared": {Transversal: true}}
		},
		"folder": func(c *clientconfig.Config) {
			c.Clients = map[string]clientconfig.ClientBinding{"claude": {}}
			c.Scopes = map[string]string{"claude": clientconfig.ScopeWorkspace}
			c.Workspaces = map[string][]clientconfig.WorkspaceBinding{"claude": {{Path: t.TempDir(), KBs: []string{"shared"}}}}
		},
		// shared comes only as what kb-a depends on.
		"lineage": func(c *clientconfig.Config) {
			c.Clients = map[string]clientconfig.ClientBinding{"claude": {KBs: []string{"kb-a"}, KBsSet: true}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := newPullFixture(t, nil, "shared", "kb-a"), newPullFixture(t, nil, "kb-b")
			b.skill = "other"
			if name == "lineage" {
				a.closure = map[string][]string{"kb-a": {"shared"}}
			}
			dir, run := fleetSync(t, a, b)
			editConfig(t, dir, bind)
			agree := func(step string) {
				t.Helper()
				out, err := run()
				s := serversStatus(t, dir)
				p := serversClaude(t, s)
				// Where sync leaves the provider out (a list or lineage naming a
				// skipped KB, a binding of a name two servers serve), status
				// says it of that provider only, in the same words.
				if err != nil && step != "synced" && name != "follower" && name != "transversal" {
					if s.State != "drift" || p.State != "drift" || p.Problem == "" || !strings.Contains(err.Error(), p.Problem) {
						t.Errorf("%s: sync %v, state %s, provider %+v\n%s", step, err, s.State, p, out)
					}
					return
				}
				if err != nil {
					t.Fatal(step, ": ", err, out)
				}
				if s.State != "in_sync" || p.State != "in_sync" {
					t.Errorf("%s: state %s (%+v), provider %+v", step, s.State, s.Error, p)
				}
			}
			agree("synced")
			if name == "lineage" {
				wantAll(t, strings.Join(managedSet(t, dir), "\n"), "kb:shared")
			}
			a.set(func() { a.kbs, a.skipped = []string{"kb-a"}, []string{"shared"} })
			agree("skipped")
			// The collision starts and ends while s1 cannot mount its own.
			b.set(func() { b.kbs = []string{"kb-b", "shared"} })
			agree("collision")
			b.set(func() { b.kbs = []string{"kb-b"} })
			agree("after")
		})
	}
}

// AC-client-multi-server-23
func TestPortability_ReservesEveryServerName(t *testing.T) {
	cfg := twoServers(&pullFixture{url: "https://example.com"}, &pullFixture{url: "https://gitlab.example.com"})
	got := portabilityFor(cfg, syncStreams{}, nil, nil, nil).MCPReservedNames
	if want := []string{"s1", "s2"}; !slices.Equal(got, want) {
		t.Errorf("reserved names = %q, want %q", got, want)
	}
}

// A folder whose lineage KB its server skips is held, not drifting.
func TestStatus_FolderWithASkippedLineageKB(t *testing.T) {
	a, b := newPullFixture(t, nil, "child", "notes"), newPullFixture(t, nil, "e2")
	a.closure = map[string][]string{"child": {"notes"}}
	dir, run := fleetSync(t, a, b)
	boundFolder(t, dir, "child")
	for range 2 {
		if out, err := run(); err != nil {
			t.Fatal(err, out)
		}
	}
	a.set(func() { a.kbs, a.skipped = []string{"child"}, []string{"notes"} })
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	if p := serversClaude(t, serversStatus(t, dir)); p.State == "drift" {
		t.Errorf("drift: %v", p.DriftReason)
	}
}
