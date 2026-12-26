package main

import (
	"strings"
	"testing"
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
