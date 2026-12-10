package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// fakeTools are two tools whose Run does what the test says through the KB
// adapter: "lookup" (writes=False) and "note" (writes=True) each call the core
// tool kbTool with kbArgs, and answer its text.
func fakeTools(kbTool, kbArgs string) []PluginTool {
	run := func(ctx context.Context, _ json.RawMessage, kb PluginKB) (string, error) {
		var args map[string]any
		_ = json.Unmarshal([]byte(kbArgs), &args)
		return kb.Call(ctx, kbTool, args)
	}
	params := json.RawMessage(`{"type":"object","properties":{}}`)
	return []PluginTool{
		{Plugin: "acme-svc", Name: "lookup", Description: "Look up.", Params: params, Run: run},
		{Plugin: "acme-svc", Name: "note", Description: "Note.", Params: params, Writes: true, Run: run},
	}
}

func ptCtx(p auth.Principal) context.Context {
	return auth.ContextWithPrincipal(context.Background(), p)
}

func readerOf(kb string) auth.Principal {
	return auth.Principal{ID: "reader", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kb}}}}
}
func writerOf(kb string) auth.Principal {
	return auth.Principal{ID: "writer", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kb, Write: true}}}}
}

// AC-PSS-20: a plugin tool is served on the KB that registers it, and a sibling
// that does not answers tool not found.
func TestPluginToolIsServedOnItsKBsOnly(t *testing.T) {
	ka, kbb := setupTestKB(t), setupTestKB(t)
	a, b := New("test"), New("test")
	a.SetKBName("kb-a")
	b.SetKBName("kb-b")
	RegisterKBTools(a, ka, Deps{PluginTools: fakeTools("atlas_overview", `{}`)})
	RegisterKBTools(b, kbb, Deps{})
	admin := ptCtx(botPrincipal)

	if res := a.callTool(admin, "acme_svc_lookup", json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("on the pinned KB: %s", resultText(res))
	}
	res := b.callTool(admin, "acme_svc_lookup", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "not found") && !strings.Contains(resultText(res), "unknown") {
		t.Fatalf("on a sibling: %q", resultText(res))
	}
	for _, n := range a.toolsOrd {
		if n == "acme_svc_note" {
			if tl := a.tools[n]; tl.Plugin != "acme-svc" || tl.ReadOnly || tl.ResourceClass != resourceWhole || !strings.HasPrefix(tl.Description, "[plugin acme-svc] ") {
				t.Errorf("registration: %+v", tl)
			}
		}
	}
}

// AC-PSS-24: a read-only token calls a writes=False tool and not a writes=True
// one; a path-scoped principal calls neither.
func TestPluginToolAuthorizationFollowsItsWritesFlag(t *testing.T) {
	k := setupTestKB(t)
	s := New("test")
	s.SetKBName("kb-a")
	RegisterKBTools(s, k, Deps{PluginTools: fakeTools("atlas_overview", `{}`)})

	r := ptCtx(readerOf(kbName(k)))
	if res := s.callTool(r, "acme_svc_lookup", json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("a read-only token on a writes=False tool: %s", resultText(res))
	}
	if res := s.callTool(r, "acme_svc_note", json.RawMessage(`{}`)); !res.IsError || !strings.Contains(resultText(res), "read_only_token") {
		t.Fatalf("a read-only token on a writes=True tool: %q", resultText(res))
	}
	w := ptCtx(writerOf(kbName(k)))
	if res := s.callTool(w, "acme_svc_note", json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("a writer on a writes=True tool: %s", resultText(res))
	}
	scoped := ptCtx(auth.Principal{ID: "scoped", Policy: auth.Policy{Permissions: []auth.Permission{{KB: kbName(k), Write: true, Maps: []string{"infra"}}}}})
	for _, tool := range []string{"acme_svc_lookup", "acme_svc_note"} {
		if res := s.callTool(scoped, tool, json.RawMessage(`{}`)); !res.IsError || !strings.Contains(resultText(res), "needs_whole_kb") {
			t.Errorf("%s for a path-scoped principal: %q", tool, resultText(res))
		}
	}
	if !s.toolWrites("acme_svc_note") || s.toolWrites("acme_svc_lookup") {
		t.Error("toolWrites does not follow the registration")
	}
}

// AC-PSS-21: kb.call runs under the caller's principal: a caller without write
// gets the ordinary denial for a write tool, whatever the plugin may ask.
func TestPluginKBCallIsTheCallersOwn(t *testing.T) {
	k := setupTestKB(t)
	s := New("test")
	s.SetKBName("kb-a")
	// The reading tool tries a write: the caller holds none.
	RegisterKBTools(s, k, Deps{PluginTools: fakeTools("concept_write", `{"id":"x/y","body":"b"}`)})
	res := s.callTool(ptCtx(readerOf(kbName(k))), "acme_svc_lookup", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "read_only_token") {
		t.Fatalf("a caller without write: %q", resultText(res))
	}
}

// AC-PSS-22: a script's write goes through the write veto and the audit of the
// target KB: a hook that denies denies it, and the audit shows the plugin call
// and the inner call, the first bracketing the second.
func TestPluginWriteIsVetoedAndAudited(t *testing.T) {
	h := vetoServer(t, answer(`{"version":1,"decision":"deny","reason":"frozen"}`), nil)
	RegisterPluginTools(h.s, h.k, fakeTools("concept_write", vetoWriteArgs))
	before := h.head(t)
	res := h.s.callTool(ptCtx(botPrincipal), "acme_svc_note", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "denied_by_hook") {
		t.Fatalf("result = %q", resultText(res))
	}
	if h.head(t) != before {
		t.Fatal("a vetoed write committed")
	}
	if h.hits.Load() != 1 {
		t.Errorf("the hook was called %d times, want once (for the inner write)", h.hits.Load())
	}
	es := auditEntries(t, h.audit)
	var tools []string
	for _, e := range es {
		tools = append(tools, e.Tool+"/"+e.Phase)
	}
	// attempt of the plugin call, then the inner call's pair, then the plugin's completion
	if len(es) < 4 || es[0].Tool != "acme_svc_note" || es[len(es)-1].Tool != "acme_svc_note" || es[1].Tool != "concept_write" {
		t.Fatalf("audit = %v", tools)
	}
}

// AC-PSS-23 (server half): the adapter refuses a tool served by a plugin and an
// argument naming another KB; it accepts the KB of the call.
func TestPluginKBAdapterRefusals(t *testing.T) {
	k := setupTestKB(t)
	s := New("test")
	s.SetKBName("kb-a")
	RegisterKBTools(s, k, Deps{PluginTools: fakeTools("atlas_overview", `{}`)})
	a := pluginKB{s: s, name: "kb-a"}
	ctx := ptCtx(botPrincipal)
	if _, err := a.Call(ctx, "acme_svc_lookup", map[string]any{}); err == nil || !strings.Contains(err.Error(), "served by a plugin") {
		t.Errorf("a plugin tool: %v", err)
	}
	if _, err := a.Call(ctx, "atlas_overview", map[string]any{"kb": "kb-b"}); err == nil || !strings.Contains(err.Error(), "not the KB of this call") {
		t.Errorf("another KB: %v", err)
	}
	if _, err := a.Call(ctx, "atlas_overview", map[string]any{"kbs": []any{"kb-a", "kb-b"}}); err == nil || !strings.Contains(err.Error(), "not one of the KBs") {
		t.Errorf("a list naming another KB: %v", err)
	}
	if _, err := a.Call(ctx, "atlas_overview", map[string]any{"kb": "kb-a"}); err != nil {
		t.Errorf("the KB of the call: %v", err)
	}
	if ro, _ := a.ReadOnly(ctx, "atlas_overview"); !ro {
		t.Error("atlas_overview is read-only")
	}
	// A read-only tool or session asks ReadOnly first: a plugin's tool is named
	// as a plugin's, not reported as "not a read-only tool".
	if ro, err := a.ReadOnly(ctx, "acme_svc_lookup"); ro || err == nil || !strings.Contains(err.Error(), "served by a plugin") {
		t.Errorf("ReadOnly of a plugin tool: %v %v", ro, err)
	}
	if ro, _ := a.ReadOnly(ctx, "no_such"); ro {
		t.Error("an unknown tool is a write")
	}
}

func TestPluginToolErrorsAreShownAndHostFailuresAreInternal(t *testing.T) {
	k := setupTestKB(t)
	s := New("test")
	s.SetKBName("kb-a")
	boom := func(err error) PluginTool {
		return PluginTool{Plugin: "acme-svc", Name: "boom", Params: json.RawMessage(`{"type":"object"}`),
			Run: func(context.Context, json.RawMessage, PluginKB) (string, error) { return "", err }}
	}
	RegisterKBTools(s, k, Deps{PluginTools: []PluginTool{boom(errors.New("the script failed"))}})
	res := s.callTool(ptCtx(botPrincipal), "acme_svc_boom", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "the script failed") {
		t.Errorf("%q", resultText(res))
	}
	s2 := New("test")
	RegisterKBTools(s2, setupTestKB(t), Deps{PluginTools: []PluginTool{boom(&PluginInternalError{Msg: "secret detail"})}})
	res = s2.callTool(ptCtx(botPrincipal), "acme_svc_boom", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(resultText(res), "internal error") {
		t.Errorf("a host failure is an internal error: %q", resultText(res))
	}
}

// AC-PSS-28 (mcpserver half): on the routed endpoint a tool pinned to one KB is
// listed for a caller that reads both, runs with kb=kbx and is refused with kb=kby.
func TestRoutedEndpointServesAPluginToolOnItsKBOnly(t *testing.T) {
	multi := NewMultiKBServer("test")
	for _, name := range []string{"kbx", "kby"} {
		k := setupNamedTestKB(t, name)
		name := name
		multi.MountKB(name, func(s *Server) {
			d := Deps{}
			if name == "kbx" {
				d.PluginTools = fakeTools("atlas_overview", `{}`)
			}
			RegisterKBTools(s, k, d)
		})
	}
	if err := multi.EnableRoutedMount("test", nil); err != nil {
		t.Fatal(err)
	}
	h := routedTokenStore("kbx", "kby").Middleware(multi.Handler())
	path := provisionedPath(RoutedMountPath)
	list := routedPost(t, h, path, toolsListBody).Body.String()
	if !strings.Contains(list, "acme_svc_lookup") || !strings.Contains(list, "acme_svc_note") {
		t.Fatalf("tools/list lacks the plugin tools: %.300s", list)
	}
	call := func(kbName, tool string) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": map[string]any{"kb": kbName}}})
		return routedPost(t, h, path, string(b)).Body.String()
	}
	if out := call("kbx", "acme_svc_lookup"); strings.Contains(out, `"isError":true`) {
		t.Errorf("kb=kbx: %.300s", out)
	}
	if out := call("kby", "acme_svc_lookup"); !strings.Contains(out, "not found") {
		t.Errorf("kb=kby: %.300s", out)
	}
}

// AC-PSS-25: the one place a dispatch gate asks whether a tool writes is
// Server.toolShape (toolWrites); no production file of this package calls
// ToolRequiresWrite but readonly.go, which holds the static table and
// coreToolShape, the shape of a core tool by its name.
func TestNoStrayToolRequiresWriteInDispatch(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "readonly.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "ToolRequiresWrite(") {
			t.Errorf("%s calls ToolRequiresWrite: ask Server.toolWrites (a plugin tool is not in the table, so the name reads as a write)", f)
		}
	}
}

// A script never calls a secrets tool, even for a caller whose scopes allow it.
func TestPluginKBAdapterRefusesTheSecretsTools(t *testing.T) {
	s := New("test")
	s.SetKBName("kb-a")
	RegisterKBTools(s, setupTestKB(t), Deps{PluginTools: fakeTools("atlas_overview", `{}`)})
	a := pluginKB{s: s, name: "kb-a"}
	for tool := range secretTools {
		if _, err := a.Call(ptCtx(botPrincipal), tool, map[string]any{}); err == nil || !strings.Contains(err.Error(), "secrets tool") {
			t.Errorf("%s: %v", tool, err)
		}
	}
	// service_get decrypts and may reveal with resolve_secrets; plain it is a read.
	if _, err := a.Call(ptCtx(botPrincipal), "service_get", map[string]any{"service_id": "x", "resolve_secrets": true, "reveal": true}); err == nil || !strings.Contains(err.Error(), "secrets tool") {
		t.Errorf("service_get with resolve_secrets: %v", err)
	}
	// A string where the tool wants a bool does not decode: refused.
	if _, err := a.Call(ptCtx(botPrincipal), "service_get", map[string]any{"service_id": "x", "resolve_secrets": "true"}); err == nil || !strings.Contains(err.Error(), "secrets tool") {
		t.Errorf("service_get with a non-bool resolve_secrets: %v", err)
	}
	// encoding/json matches keys case-insensitively: the check reads what the
	// tool reads, whatever the spelling.
	for _, args := range []string{
		`{"service_id":"x","Resolve_Secrets":true,"Reveal":true}`,
		`{"service_id":"x","RESOLVE_SECRETS":true}`,
		`{"service_id":"x","resolve_secrets":false,"Resolve_Secrets":true}`,
		`{"service_id":"x","Resolve_Secrets":true,"resolve_secrets":false,"resolve_secrets":true}`,
	} {
		var m map[string]any
		if err := json.Unmarshal([]byte(args), &m); err != nil {
			t.Fatal(err)
		}
		_, err := a.Call(ptCtx(botPrincipal), "service_get", m)
		// The unmarshalled map keeps one of the keys; the check and the tool agree on that map.
		raw, _ := json.Marshal(m)
		want, _ := decodeServiceGetArgs(raw)
		if want.ResolveSecrets != (err != nil && strings.Contains(err.Error(), "secrets tool")) {
			t.Errorf("%s: tool reads resolve_secrets=%v, check said %v", args, want.ResolveSecrets, err)
		}
	}
	for _, args := range []string{`{"service_id":"x","Resolve_Secrets":true}`, `{"service_id":"x","RESOLVE_SECRETS":true,"Reveal":true}`} {
		var m map[string]any
		_ = json.Unmarshal([]byte(args), &m)
		if _, err := a.Call(ptCtx(botPrincipal), "service_get", m); err == nil || !strings.Contains(err.Error(), "secrets tool") {
			t.Errorf("%s was not refused: %v", args, err)
		}
	}
	// Raw JSON with a repeated key: the decode keeps the last, whatever the case.
	for args, want := range map[string]bool{
		`{"resolve_secrets":false,"Resolve_Secrets":true}`: true,
		`{"resolve_secrets":true,"Resolve_Secrets":false}`: false,
	} {
		if p, err := decodeServiceGetArgs(json.RawMessage(args)); err != nil || p.ResolveSecrets != want {
			t.Errorf("%s: decode = %+v %v, want resolve_secrets=%v", args, p, err, want)
		}
	}
	if _, err := a.Call(ptCtx(botPrincipal), "service_get", map[string]any{"service_id": "x"}); err != nil && strings.Contains(err.Error(), "secrets tool") {
		t.Errorf("a plain service_get is refused as a secrets tool: %v", err)
	}
}

// A read-only session refuses only a plugin's writing tool: its reading tool is
// listed and runs, its writing tool is neither listed nor callable, the same
// rule the core tools follow (toolWrites reads the registration, not the name).
func TestReadOnlySessionRefusesOnlyThePluginsWritingTool(t *testing.T) {
	multi := NewMultiKBServer("test")
	for _, name := range []string{"kbx", "kby"} {
		k := setupNamedTestKB(t, name)
		name := name
		multi.MountKB(name, func(s *Server) {
			d := Deps{}
			if name == "kbx" {
				d.PluginTools = fakeTools("atlas_overview", `{}`)
			}
			RegisterKBTools(s, k, d)
		})
	}
	if err := multi.EnableRoutedMount("test", nil); err != nil {
		t.Fatal(err)
	}
	h := routedTokenStore("kbx", "kby").Middleware(multi.Handler())

	listed := map[string]bool{}
	for _, tl := range decodeToolList(t, routedPost(t, h, readOnlyPath, toolsListBody)) {
		listed[tl.Name] = true
	}
	if !listed["acme_svc_lookup"] || listed["acme_svc_note"] {
		t.Errorf("a read-only session lists lookup=%v note=%v, want lookup only", listed["acme_svc_lookup"], listed["acme_svc_note"])
	}
	if res := routedCallAt(t, h, readOnlyPath, "acme_svc_lookup", map[string]any{"kb": "kbx"}); res.IsError {
		t.Errorf("the reading tool on a read-only session: %s", resultText(res))
	}
	res := routedCallAt(t, h, readOnlyPath, "acme_svc_note", map[string]any{"kb": "kbx"})
	if !res.IsError || !strings.Contains(resultText(res), denyUnboundFolder) {
		t.Errorf("the writing tool on a read-only session: %q", resultText(res))
	}
	// The read-write session still runs both.
	if res := routedCallAt(t, h, RoutedMountPath, "acme_svc_note", map[string]any{"kb": "kbx"}); res.IsError {
		t.Errorf("the writing tool on a read-write session: %s", resultText(res))
	}
}

// AC-PSS-50: kb_status lists name, version and the served tool names of the
// plugins serving on that KB, and has no plugins field on a KB with none.
func TestKBStatusListsThePluginsServingOnTheKB(t *testing.T) {
	with, without := New("test"), New("test")
	tools := fakeTools("atlas_overview", `{}`)
	for i := range tools {
		tools[i].Version = "1.4.0"
	}
	RegisterKBTools(with, setupTestKB(t), Deps{PluginTools: tools})
	RegisterKBTools(without, setupTestKB(t), Deps{})

	var st struct {
		Plugins []PluginInfo `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(callOK(t, with, "kb_status", `{}`)), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Plugins) != 1 || st.Plugins[0].Name != "acme-svc" || st.Plugins[0].Version != "1.4.0" ||
		strings.Join(st.Plugins[0].Tools, ",") != "acme_svc_lookup,acme_svc_note" {
		t.Errorf("plugins = %+v", st.Plugins)
	}
	if out := callOK(t, without, "kb_status", `{}`); strings.Contains(out, `"plugins"`) {
		t.Errorf("a KB with no plugin reports the field: %s", out)
	}
}
