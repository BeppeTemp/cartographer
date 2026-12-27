package surveyor

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/surveyor/synthesis"
)

// tokenServer serves k as kb-a over HTTP to an admin token and to a
// Surveyor's, and returns the client of each.
func tokenServer(t *testing.T, k *kb.KB) (admin, own *client.MCPClient) {
	t.Helper()
	m := mcpserver.NewMultiKBServer("test")
	m.MountKB("kb-a", func(s *mcpserver.Server) { mcpserver.RegisterKBTools(s, k, mcpserver.Deps{}) })
	store := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "admin-token", Policy: auth.Policy{Admin: true}},
		{Token: "surveyor-token", Kind: auth.KindSurveyor, Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true}}}},
	})
	ts := httptest.NewServer(store.Middleware(m.Handler()))
	t.Cleanup(ts.Close)
	return client.New(ts.URL+"/mcp", "admin-token").WithKB("kb-a"), client.New(ts.URL+"/mcp", "surveyor-token").WithKB("kb-a")
}

// AC-synthesis-writes-with-its-token-1
func TestSynthesisWritesItsGapWithASurveyorToken(t *testing.T) {
	k := kbtest.New(t)
	for _, m := range []string{"c", "gaps"} {
		if err := k.CreateMap(m, m, "map", nil); err != nil {
			t.Fatal(err)
		}
	}
	for id, text := range map[string]string{
		"c/1": "---\ntype: Note\ntitle: One\n---\n# One\n\nUses the term. See [[c/2]].\n",
		"c/2": "---\ntype: Note\ntitle: Two\n---\n# Two\n\nUses the term too. See [[c/1]].\n",
	} {
		if err := os.WriteFile(filepath.Join(k.DataRoot(), filepath.FromSlash(id)+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := kbCommit(k); err != nil {
		t.Fatal(err)
	}
	_, own := tokenServer(t, k)

	h := synthesisHyp()
	g := &synthesis.Guard{Inner: own, Target: h.ID()}
	args := map[string]any{"id": h.ID(), "frontmatter": h.Frontmatter(), "body": h.Body(), "index_entry": true}
	out, err := g.CallTool("concept_write", args)
	if err != nil || out.IsError || g.Written != h.ID() {
		t.Fatalf("the gap was not written: %+v %v", out, err)
	}
	out, err = g.CallTool("concept_write", args)
	if err != nil || !out.IsError || !strings.Contains(out.Text, "the concept exists") {
		t.Fatalf("second write: %+v %v", out, err)
	}
}

// AC-synthesis-writes-with-its-token-3
func TestKBWithoutALogReadsTheSameWithBothTokens(t *testing.T) {
	k := kbtest.New(t)
	if err := os.Remove(filepath.Join(k.DataRoot(), "log.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	admin, own := tokenServer(t, k)
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	type result struct {
		last     time.Time
		future   bool
		spent    map[string]int
		bad      int
		examined map[string]bool
	}
	read := func(c ToolCaller) result {
		t.Helper()
		out, err := c.CallTool("log_tail", map[string]any{"path": "surveyor/p/doctor", "n": 1})
		if err != nil || !out.IsError {
			t.Fatalf("the KB has a log: %+v %v", out, err)
		}
		var r result
		if r.last, r.future, err = (&promptTask{perimeter: "p", name: "task"}).lastRun("kb-a", c, now); err != nil {
			t.Fatal("prompt:", err)
		}
		b := &Budget{name: "p", callers: func(string) ToolCaller { return c }}
		if r.spent, r.bad, err = b.readKB("kb-a", "2026-01-10"); err != nil {
			t.Fatal("budget:", err)
		}
		if r.examined, err = (&doctorInstance{perimeter: "p", now: func() time.Time { return now }}).examined(c); err != nil {
			t.Fatal("doctor:", err)
		}
		return r
	}
	if a, s := read(admin), read(own); !reflect.DeepEqual(a, s) {
		t.Errorf("admin %+v, surveyor %+v", a, s)
	}
}
