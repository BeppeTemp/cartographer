package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore/startest"
)

// serverCall loads a server.star whose tool "go" runs body and calls it. seams,
// when set, replace the name resolution and the TLS of http.request for the call.
func serverCall(t *testing.T, req Request, seams *startest.NetSeams, body string) (string, error) {
	t.Helper()
	src := "def go(a):\n    " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    ") + "\ntool(\"go\", go, \"go\")\n"
	return serverCallSrc(t, src, req, seams)
}

func serverCallSrc(t *testing.T, src string, req Request, seams *startest.NetSeams) (string, error) {
	t.Helper()
	prog, err := LoadScript(scriptFiles(src))
	if err != nil || prog == nil {
		t.Fatalf("load: %v %v", prog, err)
	}
	if seams != nil {
		specHook = func(s *starcore.CallSpec) { s.Seams = &startest.Seams{Net: seams} }
		t.Cleanup(func() { specHook = nil })
	}
	req.Tool, req.Plugin, req.Version = "go", "acme", "1.0.0"
	if req.Params == nil {
		req.Params = []byte(`{}`)
	}
	return prog.RunTool(context.Background(), req)
}

func callKind(t *testing.T, err error, want starcore.ErrKind) *starcore.CallError {
	t.Helper()
	var ce *starcore.CallError
	if !errors.As(err, &ce) || ce.Kind != want {
		t.Fatalf("err = %v, want a CallError of kind %v", err, want)
	}
	return ce
}

func fetch(url string) string { return fmt.Sprintf(`return http.request("GET", %q)["body"]`, url) }

// AC-PSS-12: a host the manifest does not list is denied naming permissions.net,
// whatever the pin lists without operator_hosts.
func TestAServerScriptCannotReachAnUnlistedHost(t *testing.T) {
	req := Request{Permissions: &core.Permissions{Net: []string{"api.example.org"}}, AllowHosts: []string{"other.example.org"}}
	_, err := serverCall(t, req, nil, fetch("https://other.example.org/"))
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "permissions.net") {
		t.Errorf("%q", ce.Msg)
	}
}

// AC-PSS-13: an operator host is reachable only with both halves.
func TestOperatorHostsNeedBothHalves(t *testing.T) {
	yes := true
	both := EffectivePermissions(&core.Permissions{Net: []string{"api.example.org"}, OperatorHosts: &yes}, []string{"x.example.org"})
	if got := strings.Join(both.Net, ","); got != "api.example.org,x.example.org" {
		t.Errorf("both halves: net = %s", got)
	}
	manifest := &core.Permissions{Net: []string{"api.example.org"}, OperatorHosts: &yes}
	if got := EffectivePermissions(manifest, nil).Net; len(got) != 1 {
		t.Errorf("operator_hosts alone: net = %v", got)
	}
	if got := manifest.Net; len(got) != 1 {
		t.Errorf("the manifest was changed: %v", got)
	}
	no := &core.Permissions{Net: []string{"api.example.org"}}
	if got := EffectivePermissions(no, []string{"x.example.org"}).Net; len(got) != 1 {
		t.Errorf("allow_hosts alone: net = %v", got)
	}
	// And at run time: operator_hosts without allow_hosts reaches nothing.
	_, err := serverCall(t, Request{Permissions: manifest}, nil, fetch("https://x.example.org/"))
	callKind(t, err, starcore.Denied)
	_, err = serverCall(t, Request{Permissions: no, AllowHosts: []string{"x.example.org"}}, nil, fetch("https://x.example.org/"))
	callKind(t, err, starcore.Denied)
}

func tlsServer(t *testing.T, body string) (*httptest.Server, *url.URL) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return srv, u
}

// loopbackSeams resolves every name to 127.0.0.1 and trusts the test server's
// certificate (issued for example.com).
func loopbackSeams(srv *httptest.Server) *startest.NetSeams {
	cfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	return &startest.NetSeams{TLS: cfg, Lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}}
}

// AC-PSS-14: a host that resolves to a private address opens only with the
// manifest's net_private and the pin's allow_private_hosts together.
func TestPrivateHostNeedsBothHalves(t *testing.T) {
	srv, u := tlsServer(t, "private ok")
	target := "https://wiki.example.com:" + u.Port() + "/"
	manifest := &core.Permissions{Net: []string{"wiki.example.com"}, NetPrivate: []string{"wiki.example.com"}}
	for name, req := range map[string]Request{
		"manifest only": {Permissions: manifest},
		"pin only":      {Permissions: &core.Permissions{Net: []string{"wiki.example.com"}}, AllowPrivateHosts: []string{"wiki.example.com"}},
	} {
		_, err := serverCall(t, req, loopbackSeams(srv), fetch(target))
		// The refusal names the server's grant, never the Surveyor's.
		if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "wiki.example.com") || strings.Contains(ce.Msg, "Surveyor") {
			t.Errorf("%s: %q", name, ce.Msg)
		}
	}
	// The half the operator holds is named by its server key.
	_, err := serverCall(t, Request{Permissions: manifest}, loopbackSeams(srv), fetch(target))
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "plugins.acme.allow_private_hosts") || !strings.Contains(ce.Msg, "server config") {
		t.Errorf("%q", ce.Msg)
	}
	got, err := serverCall(t, Request{Permissions: manifest, AllowPrivateHosts: []string{"wiki.example.com"}}, loopbackSeams(srv), fetch(target))
	if err != nil || got != "private ok" {
		t.Fatalf("both halves: %q %v", got, err)
	}
}

// AC-PSS-15: plain http needs allow_insecure_http and a host the effective net
// list allows.
func TestPlainHTTPNeedsTheInsecureKey(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "plain ok") }))
	defer plain.Close()
	u, _ := url.Parse(plain.URL)
	target := "http://wiki.example.com:" + u.Port() + "/"
	seams := &startest.NetSeams{Lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}}
	perms := &core.Permissions{Net: []string{"wiki.example.com"}, NetPrivate: []string{"wiki.example.com"}}
	grant := []string{"wiki.example.com"}

	_, err := serverCall(t, Request{Permissions: perms, AllowPrivateHosts: grant}, seams, fetch(target))
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "plain http") {
		t.Errorf("%q", ce.Msg)
	}
	got, err := serverCall(t, Request{Permissions: perms, AllowPrivateHosts: grant, AllowInsecureHTTP: true}, seams, fetch(target))
	if err != nil || got != "plain ok" {
		t.Fatalf("insecure: %q %v", got, err)
	}
	// Still bound to the net list.
	_, err = serverCall(t, Request{Permissions: &core.Permissions{Net: []string{"api.example.org"}}, AllowInsecureHTTP: true}, seams, fetch("http://wiki.example.com/"))
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "permissions.net") {
		t.Errorf("%q", ce.Msg)
	}
}

func TestEnvIsTheManifestsListWithoutCartographerNames(t *testing.T) {
	t.Setenv("ACME_REGION", "eu")
	t.Setenv("CARTOGRAPHER_TOKEN", "secret")
	perms := &core.Permissions{Env: []string{"ACME_REGION", "CARTOGRAPHER_TOKEN"}}
	if got, err := serverCall(t, Request{Permissions: perms}, nil, `return env.get("ACME_REGION")`); err != nil || got != "eu" {
		t.Fatalf("%q %v", got, err)
	}
	// Listed, and still not given: the name is filtered again at the host.
	if got, err := serverCall(t, Request{Permissions: perms}, nil, `return env.get("CARTOGRAPHER_TOKEN")`); err != nil || got != "ok" {
		t.Errorf("CARTOGRAPHER_TOKEN: %q %v (None is ok)", got, err)
	}
	_, err := serverCall(t, Request{Permissions: &core.Permissions{Env: []string{"OTHER"}}}, nil, `return env.get("ACME_REGION")`)
	callKind(t, err, starcore.Denied)
}

type fakeKB struct {
	ro    map[string]bool
	calls []string
}

func (f *fakeKB) Call(_ context.Context, tool string, _ map[string]any) (string, error) {
	f.calls = append(f.calls, tool)
	return `"done"`, nil
}
func (f *fakeKB) ReadOnly(_ context.Context, tool string) (bool, error) { return f.ro[tool], nil }

// AC-PSS-16: a tool registered writes=False cannot kb.call a write tool even
// with permissions.kb write; one registered writes=True can.
func TestAReadingToolCannotWriteThroughKBCall(t *testing.T) {
	kb := &fakeKB{ro: map[string]bool{"search": true}}
	perms := &core.Permissions{KB: "write"}
	read := "def go(a):\n    return kb.call(\"concept_write\")\ntool(\"go\", go, \"go\")\n"
	_, err := serverCallSrc(t, read, Request{Permissions: perms, KB: kb}, nil)
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "writes=False") {
		t.Errorf("%q", ce.Msg)
	}
	write := strings.Replace(read, `"go")`, `"go", writes=True)`, 1)
	if got, err := serverCallSrc(t, write, Request{Permissions: perms, KB: kb}, nil); err != nil || got != "done" {
		t.Fatalf("a writing tool: %q %v", got, err)
	}
	if _, err := serverCallSrc(t, write, Request{Permissions: perms, KB: kb, ReadOnlyKB: true}, nil); err == nil {
		t.Error("a read-only session writes")
	}
	_, err = serverCall(t, Request{Permissions: &core.Permissions{}, KB: kb}, nil, `return kb.call("search")`)
	if ce := callKind(t, err, starcore.Denied); !strings.Contains(ce.Msg, "permissions.kb") {
		t.Errorf("%q", ce.Msg)
	}
}

// AC-PSS-17: two calls of one plugin never run together; one that waits past
// its timeout fails busy, and the slot is free afterwards. Calls of different
// plugins run together, at most maxConcurrentScripts at once.
func TestConcurrentCallsRunOnePerPlugin(t *testing.T) {
	var mu sync.Mutex
	running, most := map[string]int{}, map[string]int{}
	total, mostTotal := 0, 0
	prog, err := LoadScript(scriptFiles("def go(a):\n    return \"x\"\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	specHook = func(s *starcore.CallSpec) {
		p := s.Plugin
		mu.Lock()
		running[p]++
		total++
		most[p] = max(most[p], running[p])
		mostTotal = max(mostTotal, total)
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		s.Result = after(s.Result, func() { mu.Lock(); running[p]--; total--; mu.Unlock() })
	}
	t.Cleanup(func() { specHook = nil })
	var wg sync.WaitGroup
	plugins := []string{"acme", "acme", "acme", "beta", "beta", "gamma", "delta", "eps", "zeta"}
	for _, p := range plugins {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := prog.RunTool(context.Background(), Request{Tool: "go", Plugin: p, Params: []byte(`{}`)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for p, n := range most {
		if n != 1 {
			t.Errorf("%d calls of %s ran together", n, p)
		}
	}
	if mostTotal < 2 || mostTotal > maxConcurrentScripts {
		t.Errorf("%d calls ran together across plugins, want 2..%d", mostTotal, maxConcurrentScripts)
	}
	specHook = nil

	own := pluginSlot("acme")
	own <- struct{}{} // another call of acme holds it
	_, err = prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`), CallTimeout: 50 * time.Millisecond})
	if ce := callKind(t, err, starcore.LimitExceeded); !strings.Contains(ce.Msg, "busy") {
		t.Errorf("%q", ce.Msg)
	}
	// Meanwhile another plugin is not held up by acme.
	if _, err := prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "beta", Params: []byte(`{}`), CallTimeout: time.Second}); err != nil {
		t.Errorf("beta waited on acme's slot: %v", err)
	}
	<-own
	if _, err := prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`)}); err != nil {
		t.Errorf("the slot is not free: %v", err)
	}
	if len(slots.global) != 0 {
		t.Errorf("%d global slots still held", len(slots.global))
	}
}

// With every global slot taken, a call of a free plugin fails busy and gives
// its own slot back.
func TestTheGlobalCapBoundsThePlugins(t *testing.T) {
	prog, err := LoadScript(scriptFiles("def go(a):\n    return \"x\"\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	pluginSlot("any")
	for range cap(slots.global) {
		slots.global <- struct{}{}
	}
	_, err = prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "omega", Params: []byte(`{}`), CallTimeout: 50 * time.Millisecond})
	if ce := callKind(t, err, starcore.LimitExceeded); !strings.Contains(ce.Msg, "plugin calls are running") {
		t.Errorf("%q", ce.Msg)
	}
	for range cap(slots.global) {
		<-slots.global
	}
	if len(pluginSlot("omega")) != 0 {
		t.Error("a call that failed busy kept its plugin's slot")
	}
}

// cancelWhen runs a call and cancels it once started is closed, and returns its
// error. A call that does not return within a second of the cancel fails.
func cancelWhen(t *testing.T, started <-chan struct{}, call func(context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the call ended before the cancel: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the call never started")
	}
	cancel()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("the cancelled call did not return")
		return nil
	}
}

func slotsAreFree(t *testing.T) {
	t.Helper()
	if len(pluginSlot("acme")) != 0 || len(slots.global) != 0 {
		t.Errorf("slots still held: %d of acme, %d global", len(pluginSlot("acme")), len(slots.global))
	}
}

// AC-plugin-page-cancel-6
func TestACancelledCallStopsTheScriptAndClosesItsRequest(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(ended)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	prog, err := LoadScript(scriptFiles("def go(a):\n    " + fetch("https://wiki.example.com:"+u.Port()+"/") + "\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	specHook = func(s *starcore.CallSpec) { s.Seams = &startest.Seams{Net: loopbackSeams(srv)} }
	t.Cleanup(func() { specHook = nil })
	err = cancelWhen(t, started, func(ctx context.Context) error {
		_, err := prog.RunTool(ctx, Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`),
			Permissions:       &core.Permissions{Net: []string{"wiki.example.com"}, NetPrivate: []string{"wiki.example.com"}},
			AllowPrivateHosts: []string{"wiki.example.com"}})
		return err
	})
	callKind(t, err, starcore.Cancelled)
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Error("the outgoing request is still open")
	}
	slotsAreFree(t)
}

// AC-plugin-page-cancel-7: the deadline case (busy) is held by
// TestConcurrentCallsRunOnePerPlugin and TestTheGlobalCapBoundsThePlugins.
func TestACallCancelledWhileItWaitsForTheSlotNeverRuns(t *testing.T) {
	prog, err := LoadScript(scriptFiles("def go(a):\n    return \"x\"\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	specHook = func(*starcore.CallSpec) { ran++ }
	t.Cleanup(func() { specHook = nil })
	cancelledCall := func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(30*time.Millisecond, cancel)
		_, err := prog.RunTool(ctx, Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`), CallTimeout: time.Minute})
		if ce := callKind(t, err, starcore.Cancelled); ce.Msg != "cancelled" {
			t.Errorf("%q", ce.Msg)
		}
	}

	own := pluginSlot("acme")
	own <- struct{}{}
	cancelledCall()
	if len(own) != 1 || len(slots.global) != 0 {
		t.Errorf("waiting for the plugin's slot: %d of acme, %d global", len(own), len(slots.global))
	}
	<-own

	for range cap(slots.global) {
		slots.global <- struct{}{}
	}
	cancelledCall()
	if len(own) != 0 || len(slots.global) != cap(slots.global) {
		t.Errorf("waiting for a global slot: %d of acme, %d global", len(own), len(slots.global))
	}
	for range cap(slots.global) {
		<-slots.global
	}
	if ran != 0 {
		t.Errorf("the script ran %d times", ran)
	}
}

// blockedKB is a kb.call that ends only with the call's context.
type blockedKB struct {
	fakeKB
	started chan struct{}
}

func (k *blockedKB) Call(ctx context.Context, _ string, _ map[string]any) (string, error) {
	close(k.started)
	<-ctx.Done()
	return "", ctx.Err()
}

// AC-plugin-page-cancel-8
func TestACancelledKBCallReturnsAndFreesTheSlot(t *testing.T) {
	kb := &blockedKB{fakeKB: fakeKB{ro: map[string]bool{"search": true}}, started: make(chan struct{})}
	prog, err := LoadScript(scriptFiles("def go(a):\n    return kb.call(\"search\")\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	err = cancelWhen(t, kb.started, func(ctx context.Context) error {
		_, err := prog.RunTool(ctx, Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`), Permissions: &core.Permissions{KB: "read"}, KB: kb})
		return err
	})
	callKind(t, err, starcore.Cancelled)
	slotsAreFree(t)
}

// after and panicking wrap a CallSpec function without naming its Starlark
// types, which only starcore may import.
func after[V any](f func(context.Context, V) (any, error), done func()) func(context.Context, V) (any, error) {
	return func(ctx context.Context, v V) (any, error) { defer done(); return f(ctx, v) }
}

func panicking[T any](func(*starcore.Registration) (T, error)) func(*starcore.Registration) (T, error) {
	return func(*starcore.Registration) (T, error) { panic("boom") }
}

// A call that panics inside the host releases the slot, and a call that already
// holds it does not wait on it again.
func TestTheSlotIsReleasedOnEveryPath(t *testing.T) {
	prog, err := LoadScript(scriptFiles("def go(a):\n    return \"x\"\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	specHook = func(s *starcore.CallSpec) {
		s.Arg = panicking(s.Arg)
	}
	defer func() { specHook = nil }()
	_, err = prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`)})
	callKind(t, err, starcore.Internal)
	specHook = nil
	if len(pluginSlot("acme")) != 0 || len(slots.global) != 0 {
		t.Fatal("a slot is still held after a panic")
	}
	own := pluginSlot("acme")
	own <- struct{}{}
	defer func() { <-own }()
	held := context.WithValue(context.Background(), slotHeld{}, true)
	if _, err := prog.RunTool(held, Request{Tool: "go", Plugin: "acme", Params: []byte(`{}`), CallTimeout: 50 * time.Millisecond}); err != nil {
		t.Errorf("a nested call waited on the slot it holds: %v", err)
	}
}

type pageText struct{ got []string }

// Emit caps the total as the relay's sink does.
func (s *pageText) Emit(text string) error {
	if len(strings.Join(s.got, ""))+len(text) > starcore.MaxResultBytes {
		return core.ErrPartialsOverCap
	}
	s.got = append(s.got, text)
	return nil
}

// dependency runs the exports of one program for plugins.call, on the context it
// is given, as the server's resolver does.
type dependency struct{ prog *ScriptProgram }

func (d dependency) Call(ctx context.Context, c starcore.PluginCall) (json.RawMessage, error) {
	out, err := d.prog.RunExport(ctx, Request{Plugin: c.Dep, Version: "1.0.0", Tool: c.Export, Params: c.Args, Chain: c.Chain, PluginCalls: c.Calls})
	return json.RawMessage(out), err
}

// AC-plugin-page-stream-5, AC-plugin-page-stream-7
func TestAnExportEmitsToTheSinkOfTheOuterCall(t *testing.T) {
	lib, err := LoadScript(scriptFiles(`
def say(a):
    for i in range(a["times"]):
        emit(a["text"] * a["size"])
    return "said"
export("say", say, "say", params={"type": "object", "properties": {"text": {"type": "string"}, "size": {"type": "integer"}, "times": {"type": "integer"}}})
`))
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Plugin: "acme", Depends: map[string]string{"lib": "*"}, Plugins: dependency{lib}}
	call := func(ctx context.Context, body string) (string, error) {
		src := "def go(a):\n    " + strings.ReplaceAll(body, "\n", "\n    ") + "\ntool(\"go\", go, \"go\")\n"
		prog, err := LoadScript(scriptFiles(src))
		if err != nil {
			t.Fatal(err)
		}
		r := req
		r.Tool, r.Version, r.Params = "go", "1.0.0", []byte(`{}`)
		return prog.RunTool(ctx, r)
	}

	const body = `emit("a")
r = plugins.call("lib", "say", text="b", size=1, times=1)
emit("c")
return r`
	sink := &pageText{}
	if got, err := call(core.WithPageSink(context.Background(), sink), body); err != nil || got != "said" {
		t.Fatalf("%q, %v", got, err)
	}
	if got := strings.Join(sink.got, ","); got != "a,b,c" {
		t.Errorf("sink got %q", got)
	}
	if got, err := call(context.Background(), body); err != nil || got != "said" {
		t.Errorf("no sink: %q, %v", got, err)
	}

	// 600 KiB from each side: either alone fits, together they do not.
	const own = `for i in range(10):
    emit("x" * 61440)`
	const exported = `plugins.call("lib", "say", text="y", size=61440, times=10)`
	for name, body := range map[string]string{"tool alone": own, "export alone": exported} {
		if _, err := call(core.WithPageSink(context.Background(), &pageText{}), body); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, body := range map[string]string{"export last": own + "\n" + exported, "tool last": exported + "\n" + own} {
		_, err := call(core.WithPageSink(context.Background(), &pageText{}), body)
		// The text only: a limit hit inside an export reaches the outer call
		// with the kind Failed, as every limit of an export does.
		var ce *starcore.CallError
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "more than 1048576 bytes sent to the page") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// AC-PSS-18: a server.star that names kb loads; kb.call while it loads is refused.
func TestServerStarMayNameKB(t *testing.T) {
	if _, err := LoadScript(scriptFiles("def go(a):\n    return kb.call(\"search\")\ntool(\"go\", go, \"go\")\n")); err != nil {
		t.Fatalf("a script that names kb: %v", err)
	}
	if _, err := LoadScript(scriptFiles("kb.call(\"search\")\n")); err == nil {
		t.Error("kb.call ran while server.star loaded")
	}
}

// AC-PSS-19: the load limits hold for server.star: a top-level run that never
// ends or allocates past the cap, and a script over the size cap, are refused.
func TestServerStarLoadLimits(t *testing.T) {
	_, err := LoadScript(scriptFiles("def f():\n    for i in range(10000000):\n        for j in range(100):\n            pass\nf()\n"))
	if err == nil || !strings.Contains(err.Error(), "step") {
		t.Errorf("a loop: %v", err)
	}
	old := starcore.MaxHeapGrowth
	starcore.MaxHeapGrowth = 8 << 20
	defer func() { starcore.MaxHeapGrowth = old }()
	_, err = LoadScript(scriptFiles("def f():\n    x = []\n    for i in range(10000000):\n        x.append(\"0123456789\" * 100)\nf()\n"))
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "memory") {
		t.Errorf("memory: %v", err)
	}
	_, err = LoadScript(scriptFiles("# " + strings.Repeat("x", core.MaxScriptBytes) + "\n"))
	if err == nil {
		t.Error("a script over the size cap loaded")
	}
}

// kb.caller() names who made the call, needs permissions.kb and is read-only;
// without a known caller it is None.
func TestKBCallerNamesThePrincipal(t *testing.T) {
	who := map[string]string{"id": "agent-a", "kind": "client", "client": "claude-code"}
	kbRead := &core.Permissions{KB: "read"}
	out, err := serverCall(t, Request{Permissions: kbRead, Caller: who}, nil, `c = kb.caller()
return c["id"] + "|" + c["kind"] + "|" + c["client"]`)
	if err != nil || out != "agent-a|client|claude-code" {
		t.Fatalf("kb.caller(): %q %v", out, err)
	}
	if _, err := serverCall(t, Request{Permissions: kbRead, Caller: who}, nil, `kb.caller()["id"] = "x"
return "changed"`); err == nil {
		t.Error("the caller dict is writable")
	}
	out, err = serverCall(t, Request{Permissions: kbRead}, nil, `return str(kb.caller())`)
	if err != nil || out != "None" {
		t.Errorf("no caller: %q %v", out, err)
	}
	// A script with network access but no KB permission could send its
	// callers' identities out: it is refused.
	if _, err := serverCall(t, Request{Permissions: &core.Permissions{Net: []string{"example.com"}}, Caller: who}, nil, `return kb.caller()["id"]`); err == nil || !strings.Contains(err.Error(), "permissions.kb") {
		t.Errorf("kb.caller without permissions.kb: %v", err)
	}
	if _, err := serverCall(t, Request{Permissions: kbRead, Caller: who}, nil, `return kb.caller("x")`); err == nil {
		t.Error("kb.caller accepted an argument")
	}
	if _, err := LoadScript(scriptFiles("kb.caller()\n")); err == nil {
		t.Error("kb.caller ran while server.star loaded")
	}
}
