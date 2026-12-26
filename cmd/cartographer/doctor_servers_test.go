package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// AC-client-multi-server-20
func TestDoctor_FindingNamesServer(t *testing.T) {
	a, b := newPullFixture(t, nil, "kb-a"), newPullFixture(t, nil, "kb-b")
	b.set(func() { b.skipped = []string{"broken"} })
	dir, run := fleetSync(t, a, b)
	if out, err := run(); err != nil {
		t.Fatal(err, out)
	}
	messages := func() (all string) {
		for _, f := range runDoctor(dir, "").Findings {
			all += f.Check + " " + f.Message + "\n"
		}
		return all
	}

	got := messages()
	wantAll(t, got, `kb-not-mounted server s2: KB "broken"`)
	if strings.Contains(got, "mcp-entries") || strings.Contains(got, "server s1: KB") {
		t.Errorf("after a sync with both up:\n%s", got)
	}

	b.set(func() { b.down = true })
	got = messages()
	wantAll(t, got, "server server s2: ")
	if n := strings.Count(got, "server server s2:"); n != 1 || strings.Contains(got, "server server s1:") || strings.Contains(got, "mcp-entries") {
		t.Errorf("one server down, %d findings:\n%s", n, got)
	}

	a.set(func() { a.down = true })
	wantAll(t, messages(), "server server s1: ", "server server s2: ")
}

// AC-client-multi-server-20: with one server no finding names it.
func TestDoctor_OneServerUnchanged(t *testing.T) {
	a := newPullFixture(t, nil, "kb-a")
	a.set(func() { a.skipped = []string{"broken"} })
	dir := t.TempDir()
	setHome(t, dir)
	cfg := clientconfig.Default()
	cfg.ServerURL, cfg.ServerName, cfg.Auth = a.url, "s1", false
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	var skipped []string
	for _, f := range runDoctor(dir, "").Findings {
		if strings.HasPrefix(f.Message, "server s1: ") {
			t.Errorf("finding names the only server: %+v", f)
		}
		if f.Check == "kb-not-mounted" {
			skipped = append(skipped, f.Message)
		}
	}
	if want := []string{`KB "broken" is not mounted on the server: broken`}; !slices.Equal(skipped, want) {
		t.Errorf("kb-not-mounted = %q, want %q", skipped, want)
	}
}
