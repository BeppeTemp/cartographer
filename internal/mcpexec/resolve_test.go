package mcpexec

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// planted is built at run time so the file holds no secret-shaped literal (D1202).
var planted = "tok" + "-" + strings.Repeat("Z9", 6)

type fakeDeps struct {
	desc         string
	b64          bool
	secrets      map[string]string // "concept#NAME" -> value
	approved     string
	legacyAnswer bool              // answers NAME=value lines, as a server before targets did
	binding      string            // the secret binding recorded with the approval
	targets      map[string]string // "concept#NAME" -> target, defaulting to defaultTarget
	env          []string
	down         error
	secretHit    int
	callErr      string
	tokenEnv     string
}

func (f *fakeDeps) Call(_ context.Context, tool string, args map[string]any) (string, error) {
	if f.down != nil {
		return "", f.down
	}
	switch tool {
	case "artifact_read":
		c, enc := f.desc, "text"
		if f.b64 {
			c, enc = base64.StdEncoding.EncodeToString([]byte(f.desc)), "base64"
		}
		b, _ := json.Marshal(map[string]string{"content": c, "encoding": enc})
		return string(b), nil
	case "secret_resolve":
		f.secretHit++
		if f.callErr != "" {
			return "", errors.New(f.callErr)
		}
		name := args["names"].([]string)[0]
		v, ok := f.secrets[args["concept_id"].(string)+"#"+name]
		if !ok {
			return "", errors.New("unknown name " + name)
		}
		key := args["concept_id"].(string) + "#" + name
		target, ok := f.targets[key]
		if !ok {
			target = defaultTarget(key)
		}
		if f.legacyAnswer {
			return name + "=" + v, nil
		}
		ans := map[string]map[string]string{name: {"target": target}}
		if args["reveal"] == true && v != "" {
			ans[name]["value"] = v
		}
		b, _ := json.Marshal(ans)
		return string(b), nil
	}
	return "", errors.New("unexpected tool " + tool)
}

func (f *fakeDeps) Approved(string, string) (string, bool) { return f.approved, f.approved != "" }
func (f *fakeDeps) ApprovedBinding(string, string) string  { return f.binding }
func (f *fakeDeps) Environ() []string                      { return f.env }
func (f *fakeDeps) TokenEnv() string                       { return f.tokenEnv }

func hashOf(slug, desc string) string {
	return contract.HashArtifactFiles([]contract.ArtifactFile{{Path: slug + ".json", Content: []byte(desc)}})
}

func defaultTarget(key string) string {
	return "secrets/" + key[strings.Index(key, "#")+1:] + ".sops.yaml#/v"
}

// bindingOf is the binding an approval of desc records when every reference
// points at its default target.
func bindingOf(desc string) string {
	spec, err := contract.ParseMCPServerSpec("svc", []byte(desc))
	if err != nil {
		return ""
	}
	t := map[string]string{}
	for _, r := range spec.SecretRefList() {
		t[r.Key()] = defaultTarget(r.Key())
	}
	return contract.SecretBinding(t)
}

func newDeps(desc string) *fakeDeps {
	return &fakeDeps{desc: desc, approved: hashOf("svc", desc), binding: bindingOf(desc), env: []string{"HOME=/h", "HOST_VAR=hv"},
		secrets: map[string]string{"services/svc#TOKEN": planted, "services/svc#MULTI": "a\nb\n", "services/svc#EMPTY": ""}}
}

const stdioDesc = `{"type":"stdio","command":"srv","args":["-x"],"env":{"API_TOKEN":"${secret:services/svc#TOKEN}","HOSTV":"${HOST_VAR}"},"env_literal":{"NODE_OPTIONS":"--use-system-ca"}}`

func envOf(l *Launch, k string) (string, bool) { return environValue(l.Env, k) }

func TestResolveApproved(t *testing.T) {
	for _, b64 := range []bool{false, true} {
		d := newDeps(stdioDesc)
		d.b64 = b64
		l, err := Resolve(context.Background(), d, "kb-a/svc")
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := envOf(l, "API_TOKEN"); v != planted {
			t.Fatalf("token not in env: %q", v)
		}
		if v, _ := envOf(l, "HOSTV"); v != "hv" {
			t.Fatalf("HOSTV = %q", v)
		}
		if v, _ := envOf(l, "NODE_OPTIONS"); v != "--use-system-ca" {
			t.Fatalf("literal = %q", v)
		}
		if v, _ := envOf(l, "HOME"); v != "/h" || l.Command != "srv" {
			t.Fatalf("inherited env or command lost")
		}
		for _, out := range []string{fmt.Sprintf("%+v", l), fmt.Sprintf("%#v", *l), fmt.Sprintf("%+v", l.Redacted()), l.String()} {
			if strings.Contains(out, planted) {
				t.Fatalf("a value leaked: %s", out)
			}
		}
		if got := strings.Join(l.Redacted().Env, " "); !strings.Contains(got, "API_TOKEN=<redacted>") || !strings.Contains(got, "NODE_OPTIONS=--use-system-ca") || strings.Contains(got, "HOME") {
			t.Fatalf("redacted env = %s", got)
		}
	}
}

func TestResolveRefusesChangedOrUnapproved(t *testing.T) {
	d := newDeps(stdioDesc)
	d.approved = hashOf("svc", stdioDesc+" ")
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil || !strings.Contains(err.Error(), "cartographer approve mcp svc --kb kb-a") {
		t.Fatalf("changed: %v", err)
	}
	d.approved = ""
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("unapproved accepted")
	}
	if d.secretHit != 0 {
		t.Fatal("a secret was resolved for an unapproved descriptor")
	}
}

func TestResolveUnsetVar(t *testing.T) {
	d := newDeps(`{"type":"stdio","command":"srv","env":{"A":"${NOPE_VAR}"}}`)
	d.approved = hashOf("svc", d.desc)
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "NOPE_VAR") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveUnreachableIsNeverCached(t *testing.T) {
	d := newDeps(stdioDesc)
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err != nil {
		t.Fatal(err)
	}
	first := d.secretHit
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err != nil || d.secretHit != 2*first {
		t.Fatalf("second call did not ask the server again (%d hits, err %v)", d.secretHit, err)
	}
	d.down = errors.New("connection refused")
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "never cached") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveScopedTokenSaysWhyItNeedsTheWholeKB(t *testing.T) {
	d := newDeps(stdioDesc)
	d.down = errors.New("forbidden: needs_whole_kb: this tool has no partial meaning")
	_, err := Resolve(context.Background(), d, "kb-a/svc")
	if err == nil || !strings.Contains(err.Error(), "needs an unscoped rw rule on the whole KB that allows secrets (on a kind: client token it says secrets: allow)") {
		t.Fatalf("err = %v", err)
	}
}

// A secrets_restricted refusal already says what to change: nothing is added to
// it, while any other refusal of secret_resolve names the rule it needs.
func TestResolveRefusalEnding(t *testing.T) {
	const ending = "(secret_resolve needs an rw rule, which on a kind: client token also says secrets: allow)"
	for msg, want := range map[string]bool{
		"forbidden: secrets_restricted: add secrets: allow to the role rule": false,
		"forbidden: write access required":                                   true,
	} {
		d := newDeps(stdioDesc)
		d.approved = hashOf("svc", d.desc)
		d.callErr = msg
		_, err := Resolve(context.Background(), d, "kb-a/svc")
		if err == nil || !strings.Contains(err.Error(), msg) || strings.Contains(err.Error(), "secret_resolve needs") != want || strings.Contains(err.Error(), ending) != want {
			t.Errorf("%q: err = %v, want the ending: %v", msg, err, want)
		}
	}
}

func TestResolveMultilineAndOrder(t *testing.T) {
	d := newDeps(`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${secret:services/svc#TOKEN}","X-M":"${secret:services/svc#MULTI}|${secret:services/svc#TOKEN}"}}`)
	d.approved = hashOf("svc", d.desc)
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if l.Headers["Authorization"] != "Bearer "+planted || l.Headers["X-M"] != "a\nb\n|"+planted {
		t.Fatalf("headers = %q", l.Headers)
	}
	if r := l.Redacted().Headers; r["Authorization"] != "<redacted>" || r["X-M"] != "<redacted>" {
		t.Fatalf("redacted headers = %v", r)
	}
}

func TestResolveFailuresCarryNoValue(t *testing.T) {
	d := newDeps(stdioDesc)
	d.callErr = "boom " + planted // a server that echoed a value must still be scrubbed after the first success
	// the first reference resolves nothing, so nothing to scrub yet: the error is relayed and escaped
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("expected an error")
	}
	for _, desc := range []string{
		`{"type":"stdio","command":"srv","env":{"A":"${secret:services/svc#EMPTY}"}}`,
		`{"type":"stdio","command":"srv","env":{"A":"${secret:services/svc#GONE}"}}`,
	} {
		d := newDeps(desc)
		d.approved = hashOf("svc", desc)
		_, err := Resolve(context.Background(), d, "kb-a/svc")
		if err == nil || strings.Contains(err.Error(), planted) {
			t.Fatalf("err = %v", err)
		}
	}
	// A value resolved earlier in the same launch is scrubbed from a later error.
	desc := `{"type":"stdio","command":"srv","env":{"A":"${secret:services/svc#TOKEN}","B":"${secret:services/svc#GONE}"}}`
	d2 := newDeps(desc)
	d2.approved = hashOf("svc", desc)
	d2.secrets["services/svc#GONE"] = ""
	d2.callErr = ""
	r := &resolver{d: d2, kb: "kb-a", secrets: []string{planted}}
	d2.down = errors.New("x " + planted)
	if _, err := r.call(context.Background(), "secret_resolve", map[string]any{}); err == nil || strings.Contains(err.Error(), planted) {
		t.Fatalf("not scrubbed: %v", err)
	}
}

func TestParseRef(t *testing.T) {
	for _, bad := range []string{"", "svc", "a/b/c/d", "a//c", "/svc", "a/", "../svc", "a/.."} {
		if _, _, err := ParseRef(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if kb, slug, err := ParseRef("work/kb-a/svc"); err != nil || kb != "work/kb-a" || slug != "svc" {
		t.Errorf("qualified = %q, %q, %v", kb, slug, err)
	}
	if kb, slug, err := ParseRef("kb-a/svc"); err != nil || kb != "kb-a" || slug != "svc" {
		t.Fatal(kb, slug, err)
	}
}

func TestResolveKeepsTheCartographerTokenFromTheChild(t *testing.T) {
	d := newDeps(stdioDesc)
	d.tokenEnv = "CARTOGRAPHER_TOKEN"
	d.env = append(d.env, "CARTOGRAPHER_TOKEN="+planted)
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envOf(l, "CARTOGRAPHER_TOKEN"); ok {
		t.Fatal("the child inherits the Cartographer token")
	}
	if v, _ := envOf(l, "HOME"); v != "/h" {
		t.Fatal("the rest of the environment was lost")
	}
	for _, desc := range []string{
		`{"type":"stdio","command":"srv","env":{"X":"${CARTOGRAPHER_TOKEN}"}}`,
		`{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${CARTOGRAPHER_TOKEN}"}}`,
	} {
		d := newDeps(desc)
		d.tokenEnv = "CARTOGRAPHER_TOKEN"
		d.env = append(d.env, "CARTOGRAPHER_TOKEN="+planted)
		_, err := Resolve(context.Background(), d, "kb-a/svc")
		if err == nil || !strings.Contains(err.Error(), "CARTOGRAPHER_TOKEN") || strings.Contains(err.Error(), planted) {
			t.Fatalf("want a refusal naming the variable only, got %v", err)
		}
	}
}

func TestResolveDropsInheritedKeysTheDescriptorSets(t *testing.T) {
	d := newDeps(stdioDesc)
	d.env = append(d.env, "API_TOKEN=stale", "NODE_OPTIONS=--inspect", "HOSTV=old")
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, e := range l.Env {
		k, _, _ := strings.Cut(e, "=")
		count[k]++
	}
	for _, k := range []string{"API_TOKEN", "NODE_OPTIONS", "HOSTV"} {
		if count[k] != 1 {
			t.Fatalf("%s appears %d times in the child env", k, count[k])
		}
	}
	if v, _ := envOf(l, "API_TOKEN"); v != planted {
		t.Fatalf("API_TOKEN = %q", v)
	}
	seen := map[string]int{}
	for _, e := range l.Redacted().Env {
		k, _, _ := strings.Cut(e, "=")
		seen[k]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("Redacted lists %s %d times", k, n)
		}
	}
}

// Pieces lists each substituted value alone, so a caller can scrub the bare
// token of "Bearer <token>" and not only the composed header.
func TestLaunchPiecesAreTheBareSubstitutions(t *testing.T) {
	desc := `{"type":"http","url":"https://svc.example.com/mcp","headers":{"Authorization":"Bearer ${secret:services/svc#TOKEN}","X":"${HOST_VAR}"}}`
	d := newDeps(desc)
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(l.Pieces(), ",")
	if !strings.Contains(got, planted) || !strings.Contains(got, "hv") || strings.Contains(got, "Bearer") {
		t.Errorf("Pieces = %q, want the bare secret and the bare variable value", got)
	}
}

// environValue matches names the way the OS does, as sameEnvKey does: `${Path}`
// finds PATH on Windows, and stays exact elsewhere.
func TestEnvironValueFollowsTheOSCaseRule(t *testing.T) {
	env := []string{"PATH=/bin"}
	_, ok := environValue(env, "Path")
	if want := runtime.GOOS == "windows"; ok != want {
		t.Fatalf("environValue(Path) found = %v, want %v on %s", ok, want, runtime.GOOS)
	}
	if v, ok := environValue(env, "PATH"); !ok || v != "/bin" {
		t.Fatalf("environValue(PATH) = %q, %v", v, ok)
	}
}

type hashDeps struct {
	*fakeDeps
	stored string
}

func (h hashDeps) ApprovedDescriptorHash(string, string) string { return h.stored }

func approvalHashOf(slug, desc string) string {
	return contract.ApprovalHashFiles("mcp", []contract.ArtifactFile{{Path: slug + ".json", Content: []byte(desc)}})
}

// AC-approval-scope-12
func TestResolveApprovalHashStandsForRequiresOnlyEdit(t *testing.T) {
	approvedDesc := `{"type":"http","url":"https://example.com/mcp","requires":"old-label"}`
	d := newDeps(approvedDesc)
	stored := approvalHashOf("svc", approvedDesc)
	for name, tc := range map[string]struct {
		desc string
		ok   bool
	}{
		"requires only": {`{"type":"http","url":"https://example.com/mcp","requires":"new-label"}`, true},
		"url":           {`{"type":"http","url":"https://example.com/other","requires":"old-label"}`, false},
		"type":          {`{"type":"sse","url":"https://example.com/mcp","requires":"old-label"}`, false},
	} {
		d.desc = tc.desc
		_, err := Resolve(context.Background(), hashDeps{d, stored}, "kb-a/svc")
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", name, err, tc.ok)
		}
		// A Deps that does not keep the approval hash judges on the content hash.
		if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil && !tc.ok {
			t.Errorf("%s: launched without the approval hash", name)
		}
	}
	d.desc = `{"type":"http","url":"https://example.com/mcp","requires":"new-label"}`
	for _, bad := range []string{"", "v1:abcd", "v9:" + strings.Repeat("a", 64), strings.ToUpper(stored)} {
		if _, err := Resolve(context.Background(), hashDeps{d, bad}, "kb-a/svc"); err == nil {
			t.Errorf("stored %q launched", bad)
		}
	}
}

// AC-secrets-run-13: editing the service or the account of a keychain reference
// changes the hash, so the launch is refused before anything is read.
func TestResolveRefusesAChangedKeychainReference(t *testing.T) {
	const approvedDesc = `{"type":"stdio","command":"srv","env":{"K":"${keychain:svc/acct}"}}`
	const editedDesc = `{"type":"stdio","command":"srv","env":{"K":"${keychain:svc/other}"}}`
	d := newDeps(editedDesc)
	d.approved = hashOf("svc", approvedDesc)
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil || !strings.Contains(err.Error(), "cartographer approve mcp svc --kb kb-a") {
		t.Fatalf("edited keychain reference accepted: %v", err)
	}
	if d.secretHit != 0 {
		t.Fatal("a secret was resolved for a changed descriptor")
	}
}
