package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// searchPassRig is two KBs of one server, each with its own tool registry.
type searchPassRig struct {
	a, b   *kb.KB
	sa, sb *Server
}

func newSearchPassRig(t *testing.T) searchPassRig {
	t.Helper()
	r := searchPassRig{a: kbtest.New(t), b: kbtest.New(t)}
	r.a.AuthName, r.b.AuthName = "kb-a", "kb-b"
	m := kb.NewMounts(map[string]*kb.KB{"kb-a": r.a, "kb-b": r.b}, []string{"kb-a", "kb-b"}, nil)
	r.a.SetMounts(m)
	r.b.SetMounts(m)
	write := func(k *kb.KB, id, body string) {
		p := filepath.Join(k.DataRoot(), filepath.FromSlash(id)+".md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("---\ntype: Note\n---\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(r.b, "ops/zebra-one", "zebra crossing notes\n")
	write(r.b, "ops/zebra-two", "zebra zebra herd\n")
	write(r.b, "other/zebra-three", "a zebra outside the map\n")
	write(r.a, "p/zebra-local", "zebra in the named KB\n")
	r.sa, r.sb = New("test"), New("test")
	RegisterKBTools(r.sa, r.a, Deps{})
	RegisterKBTools(r.sb, r.b, Deps{})
	return r
}

func passResultIDs(t *testing.T, tr ToolResult) []string {
	t.Helper()
	if tr.IsError {
		t.Fatalf("search failed: %+v", tr.Content)
	}
	var out struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, h := range out.Results {
		ids = append(ids, h.ID)
	}
	return ids
}

// AC-lineage-search-5 is held by TestToolResultGolden and every search*_test.go,
// run unchanged on goldens this change does not regenerate.
// AC-lineage-search-6
func TestSearchKBFromAnotherKB(t *testing.T) {
	r := newSearchPassRig(t)
	callers := map[string]context.Context{
		"admin":     auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "adm", Policy: auth.Policy{Admin: true}}),
		"whole":     principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-b"}),
		"one-map-b": principal(auth.Permission{KB: "kb-a"}, auth.Permission{KB: "kb-b", Maps: []string{"ops"}}),
	}
	stB := searchStateFor(r.b)
	if stB == nil {
		t.Fatal("kb-b has no search state")
	}
	if searchStateFor(kbtest.New(t)) != nil {
		t.Fatal("a KB nobody registered has a search state")
	}
	passes := map[string][]string{}
	for name, ctx := range callers {
		// Run from kb-a's handler: the context is the call's, the state is kb-b's.
		res, err := searchKB(ctx, stB, &searchPass{}, "zebra", kbSearchOpts{Limit: 10, SkipArchived: true})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, h := range res.Hits {
			got = append(got, h.ID)
			if h.Bytes == 0 {
				t.Errorf("%s: %s not annotated from its own KB", name, h.ID)
			}
		}
		passes[name] = got
	}
	// No side effect in either KB: no surfaced stamp, no miss.
	for _, st := range []*kbSearchState{searchStateFor(r.a), stB} {
		for _, id := range []string{"ops/zebra-one", "ops/zebra-two", "other/zebra-three", "p/zebra-local"} {
			if _, ok := st.reads.lastSurfacedTime(id); ok {
				t.Errorf("%s surfaced by a pass", id)
			}
		}
		if _, err := os.Stat(st.misses.path); err == nil {
			t.Errorf("miss log %s exists after the passes", st.misses.path)
		}
	}
	for name, ctx := range callers {
		own := passResultIDs(t, r.sb.callTool(ctx, "search", json.RawMessage(`{"query":"zebra","limit":10}`)))
		if len(own) == 0 {
			t.Fatalf("%s: kb-b's own search found nothing", name)
		}
		if !reflect.DeepEqual(passes[name], own) {
			t.Fatalf("%s: pass over kb-b = %v, own search = %v", name, passes[name], own)
		}
	}
}
