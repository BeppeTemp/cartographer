package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// AC-text-refs-to-links-3
func TestCrossStampFollowsTextReferences(t *testing.T) {
	t.Parallel()
	a, b, plain := kbtest.New(t), kbtest.New(t), kbtest.New(t)
	a.AuthName, b.AuthName = "kb-a", "kb-b"
	m := kb.NewMounts(map[string]*kb.KB{"kb-a": a, "kb-b": b}, []string{"kb-a", "kb-b"}, nil)
	a.SetMounts(m)
	b.SetMounts(m)
	putThroughServer(t, a, "p", "See kb-b:ops/x.\n")
	before := crossStamp(a)
	if before == "" {
		t.Fatal("a mounted text reference is part of the stamp")
	}
	putThroughServer(t, b, "ops/x", "x\n")
	appeared := crossStamp(a)
	if appeared == before {
		t.Error("the target page appeared: the stamp must change")
	}
	putThroughServer(t, b, "ops/x", "")
	if crossStamp(a) != before {
		t.Error("the target page vanished: the stamp must return")
	}
	if s := crossStamp(plain); s != "" {
		t.Errorf("a KB with no reference has stamp %q", s)
	}
	// The cached lint is recomputed with it.
	cc := &conformanceCache{}
	fs, err := cc.lintFindings(a)
	if err != nil || stampHas(fs, "p.md", "kb_text_cross_ref") {
		t.Fatalf("no target yet: %v %v", fs, err)
	}
	putThroughServer(t, b, "ops/x", "x\n")
	if fs, _ = cc.lintFindings(a); !stampHas(fs, "p.md", "kb_text_cross_ref") {
		t.Error("the target appeared: the cached lint must report the reference")
	}
}

// textRefWorld is kb-a with a page holding a text reference to kb-b/ops/x, in
// the worlds of leakWorld; withRef false leaves the reference out.
func textRefWorld(t *testing.T, world string, withRef bool) *kb.KB {
	t.Helper()
	a, b := kbtest.New(t), kbtest.New(t)
	a.AuthName, b.AuthName = "kb-a", "kb-b"
	put := func(k *kb.KB, id, body string) {
		p := filepath.Join(k.DataRoot(), filepath.FromSlash(id)+".md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("---\ntype: Note\n---\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body := "See nothing.\n"
	if withRef {
		body = "See kb-b:ops/x.\n"
	}
	put(a, "p", body)
	byName, order := map[string]*kb.KB{"kb-a": a}, []string{"kb-a"}
	if world != "absent" {
		byName["kb-b"], order = b, append(order, "kb-b")
	}
	if world == "present" {
		put(b, "ops/x", "x\n")
	}
	m := kb.NewMounts(byName, order, nil)
	a.SetMounts(m)
	b.SetMounts(m)
	return a
}

// AC-text-refs-to-links-6
func TestTextReferenceLeakSurfaces(t *testing.T) {
	hidden := crossCallers()["a-only"]
	call := func(ctx context.Context, tool Tool) string {
		t.Helper()
		res, err := tool.Handler(ctx, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].Text
	}
	surfaces := map[string]func(k *kb.KB) string{
		"lint":       func(k *kb.KB) string { return call(hidden, toolLint(k)) },
		"gate_check": func(k *kb.KB) string { return call(hidden, toolGateCheck(k)) },
		"ui_findings": func(k *kb.KB) string {
			cc := &conformanceCache{}
			fs, err := cc.lintFindings(k)
			if err != nil {
				t.Fatal(err)
			}
			vis, err := uiVisibleFindingsFrom(hidden, k, "", fs)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(vis)
			return string(b)
		},
	}
	for name, surface := range surfaces {
		want := surface(textRefWorld(t, "present", false))
		for _, world := range []string{"absent", "present", "missing"} {
			if got := surface(textRefWorld(t, world, true)); got != want {
				t.Errorf("%s: world %q differs from a KB with no reference:\n%s\n%s", name, world, got, want)
			}
		}
	}
	reader := crossCallers()["reads-a-b"]
	if got := call(reader, toolLint(textRefWorld(t, "present", true))); !strings.Contains(got, "kb_text_cross_ref") {
		t.Errorf("a reader of kb-b is not told: %s", got)
	}
}

// AC-text-refs-to-links-5: a write is never refused because of a text reference.
func TestTextReferenceNeverRefusesAWrite(t *testing.T) {
	got := gateVerdict(t, gateRig(t, true), "reads-a-b", "See kb-b:ops/x.\n")
	if strings.Contains(got, "kb_text_cross_ref") {
		t.Errorf("a write was refused for a text reference: %s", got)
	}
}

// No repair rewrites a text reference yet: kb_repair refuses the check, so a
// writer of kb-a learns nothing of kb-b through a repair plan.
func TestKBRepairRefusesTextCrossRef(t *testing.T) {
	t.Parallel()
	a := textRefWorld(t, "present", true)
	res, err := toolKBRepair(a).Handler(crossCallers()["a-only"], json.RawMessage(`{"check":"kb_text_cross_ref"}`))
	if err != nil || !res.IsError {
		t.Fatalf("kb_repair accepted the check: %v %+v", err, res)
	}
}
