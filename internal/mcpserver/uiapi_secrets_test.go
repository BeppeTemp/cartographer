package mcpserver

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

const uiSecretFixture = `demo:
    username: ENC[AES256_GCM,data:AAAA,iv:BBBB,tag:CCCC,type:str]
    ports:
        - ENC[AES256_GCM,data:DDDD,iv:EEEE,tag:FFFF,type:int]
        - ENC[AES256_GCM,data:GGGG,iv:HHHH,tag:IIII,type:int]
a/b:
    c~d: ENC[AES256_GCM,data:JJJJ,iv:KKKK,tag:LLLL,type:str]
api_token: ENC[AES256_GCM,data:MMMM,iv:NNNN,tag:OOOO,type:str]
sops:
    age:
        - enc: |
            -----BEGIN AGE ENCRYPTED FILE-----
            ZmFrZQ==
            -----END AGE ENCRYPTED FILE-----
          recipient: age1fakefakefakefakefakefakefakefakefakefakefakefakefakefakefake
    lastmodified: "2026-01-01T00:00:00Z"
    mac: ENC[AES256_GCM,data:PPPP,iv:QQQQ,tag:RRRR,type:str]
    version: 3.9.0
`

func secretsUIHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	k := uiFixtureKB(t, "docs")
	if err := os.MkdirAll(filepath.Join(k.Root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, "secrets", "demo.sops.yaml"), []byte(uiSecretFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.sops.yaml")
	if err := os.WriteFile(outside, []byte(uiSecretFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(k.Root, "secrets", "link.sops.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	svc := "---\ntype: Service\ntitle: Svc\nsecret_refs:\n  - USER=secrets/demo.sops.yaml#/demo/username\n  - PORT=secrets/demo.sops.yaml#/demo/ports/1\n---\nBody\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "visible", "svc.md"), []byte(svc), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: "whole", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
		{Token: "narrow", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"visible"}}}}},
		{Token: "client", Kind: auth.KindClient, Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}},
		{Token: "client-allow", Kind: auth.KindClient, Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", SecretsAllowed: true}}}},
	})
	multi := NewMultiKBServer("test")
	multi.MountKB("docs", func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	multi.EnableWeb(nil)
	return ts.Middleware(multi.Handler()), outside
}

func TestUIAPI_SecretsStructure(t *testing.T) {
	t.Parallel()
	h, _ := secretsUIHandler(t)
	rr := getUI(t, h, UIAPIPrefix+"/kbs/docs/secrets", "whole")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Files []uiSecretFile
		Kind  uiKindInfo
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// The kind's descriptor rides along (D864): the empty state tells the
	// reader where a secrets file goes.
	if out.Kind.Kind != "secret" || out.Kind.KBPath != "secrets/<name>.sops.yaml" || !out.Kind.KBOnly || !strings.Contains(out.Kind.Doc, "#") {
		t.Errorf("kind = %+v", out.Kind)
	}
	if len(out.Files) != 1 || out.Files[0].Path != "secrets/demo.sops.yaml" {
		t.Fatalf("symlinked file must not be listed: %+v", out.Files)
	}
	f := out.Files[0]
	if len(f.Recipients) != 1 || len(f.AgeStanzas) != 1 || f.LastModified != "2026-01-01T00:00:00Z" {
		t.Fatalf("metadata: %+v", f)
	}
	want := map[string]struct {
		aad string
		by  int
	}{
		"/demo/username": {"demo:username:", 1},
		"/demo/ports/0":  {"demo:ports:", 0},
		"/demo/ports/1":  {"demo:ports:", 1},
		"/a~1b/c~0d":     {"a/b:c~d:", 0},
		"/api_token":     {"api_token:", 0},
	}
	if len(f.Entries) != len(want) {
		t.Fatalf("entries: %+v", f.Entries)
	}
	for _, e := range f.Entries {
		w, ok := want[e.Pointer]
		if !ok || e.AADPath != w.aad || len(e.ReferencedBy) != w.by || !strings.HasPrefix(e.Enc, "ENC[AES256_GCM,") {
			t.Errorf("entry %+v, want %+v", e, w)
		}
	}
}

// AC-secrets-default-deny-2: a client token's read rule shows the secret files
// only when it says secrets: allow.
func TestUIAPI_SecretsOfAClientToken(t *testing.T) {
	t.Parallel()
	h, _ := secretsUIHandler(t)
	for token, want := range map[string]bool{"client": false, "client-allow": true} {
		code := http.StatusNotFound
		if want {
			code = http.StatusOK
		}
		if rr := getUI(t, h, UIAPIPrefix+"/kbs/docs/secrets", token); rr.Code != code {
			t.Errorf("%s: secrets endpoint %d, want %d", token, rr.Code, code)
		}
		rr := getUI(t, h, UIAPIPrefix+"/kbs", token)
		if got := strings.Contains(rr.Body.String(), `"secrets":true`); got != want {
			t.Errorf("%s: secrets flag %v, want %v: %s", token, got, want, rr.Body.String())
		}
	}
}

func TestUIAPI_SecretsHiddenFromNarrowToken(t *testing.T) {
	t.Parallel()
	h, _ := secretsUIHandler(t)
	if rr := getUI(t, h, UIAPIPrefix+"/kbs/docs/secrets", "narrow"); rr.Code != http.StatusNotFound {
		t.Fatalf("narrow token: %d", rr.Code)
	}
	rr := getUI(t, h, UIAPIPrefix+"/kbs", "narrow")
	if strings.Contains(rr.Body.String(), `"secrets":true`) {
		t.Fatalf("flag leaked: %s", rr.Body.String())
	}
}

func TestParseSecretFile_KeyGroups(t *testing.T) {
	t.Parallel()
	doc := `token: ENC[AES256_GCM,data:AAAA,iv:BBBB,tag:CCCC,type:str]
sops:
    key_groups:
        - age:
            - recipient: age1first
              enc: first-stanza
        - age:
            - recipient: age1second
              enc: second-stanza
    shamir_threshold: 2
`
	var f uiSecretFile
	if err := parseSecretFile([]byte(doc), &f, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.Recipients, ",") != "age1first,age1second" || len(f.AgeStanzas) != 2 {
		t.Fatalf("key_groups recipients not read: %+v", f)
	}
}

func TestUISecretRefs_SourceAsList(t *testing.T) {
	t.Parallel()
	k := uiFixtureKB(t, "docs")
	svc := "---\ntype: Service\ntitle: Svc\nsecrets_source:\n  - secrets/db.sops.yaml\n---\nBody\n"
	if err := os.WriteFile(filepath.Join(k.DataRoot(), "visible", "db.md"), []byte(svc), 0o644); err != nil {
		t.Fatal(err)
	}
	_, sources, err := uiSecretRefs(k)
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["secrets/db.sops.yaml"]; len(got) != 1 {
		t.Fatalf("a list secrets_source must count: %v", sources)
	}
}

// nestedSecretDoc is a flow-style document nested depth levels deep (8000 levels
// fit in 40 KB, well under the file cap).
func nestedSecretDoc(depth int) []byte {
	return []byte("a: " + strings.Repeat("{k: ", depth) + `"ENC[AES256_GCM,data:x,iv:y,tag:z,type:str]"` +
		strings.Repeat("}", depth) + "\nsops:\n  lastmodified: \"2026-01-01T00:00:00Z\"\n")
}

func TestParseSecretFile_DepthIsBounded(t *testing.T) {
	var f uiSecretFile
	err := parseSecretFile(nestedSecretDoc(8000), &f, nil)
	if err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("want a depth error, got %v", err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	data := nestedSecretDoc(8000)
	var g uiSecretFile
	_ = parseSecretFile(data, &g, nil)
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 16<<20 {
		t.Fatalf("parsing a 8000-deep file allocated %d bytes", got)
	}
}

func TestParseSecretFile_NestingWithinLimitKeepsEntries(t *testing.T) {
	var f uiSecretFile
	if err := parseSecretFile(nestedSecretDoc(10), &f, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != 1 || f.Entries[0].AADPath != "a:"+strings.Repeat("k:", 10) ||
		f.Entries[0].Pointer != "/a"+strings.Repeat("/k", 10) {
		t.Fatalf("entries = %+v", f.Entries)
	}
}
