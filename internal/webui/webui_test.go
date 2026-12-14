package webui

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sourceDir is the frontend tree this package's bundle was built from.
const sourceDir = "../../web"

// TestBundleMatchesSource is the gate that keeps a committed generated artifact
// from silently going stale. It is pure Go on purpose: a contributor changing
// Go code must not need a Node toolchain to run `make gate`, but they must
// still be told when a colleague's frontend change was committed without its
// rebuilt bundle.
func TestBundleMatchesSource(t *testing.T) {
	// The pre-check of a queued change whose replay kept main's bundle on the change's sources
	// (scripts/ready-check-base.sh: bundle=stale); the lander builds it again before the gate.
	if os.Getenv("READY_CHECK_BUNDLE") == "stale" {
		t.Skip("the pre-check replay kept main's bundle: stale by construction")
	}
	if _, err := os.Stat(sourceDir); os.IsNotExist(err) {
		t.Skip("frontend sources are not present in this tree")
	}
	provenance, err := ReadProvenance()
	if err != nil {
		t.Fatalf("the embedded bundle carries no provenance: %v — run `make web`", err)
	}
	hash, files, err := SourceHash(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	if hash != provenance.SourceHash {
		t.Fatalf("the embedded UI bundle is stale: web/ hashes to %s (%d files) but the bundle "+
			"was built from %s (%d files).\nRun `make web` and commit internal/webui/dist (the hash counts git-tracked files: `git add` new web files before `make web`).",
			hash[:12], files, short(provenance.SourceHash), provenance.Files)
	}
}

func short(hash string) string {
	if len(hash) < 12 {
		return hash
	}
	return hash[:12]
}

func TestSourceHashIgnoresBuildOutputAndDependencies(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/app.ts", "const a = 1;")
	write("package.json", "{}")

	base, files, err := SourceHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if files != 2 {
		t.Fatalf("counted %d files, want 2", files)
	}

	// Neither the install tree nor the build output may move the hash: they
	// are outputs, and hashing them would make the check circular.
	write("node_modules/left-pad/index.js", "module.exports = 1;")
	write("dist/assets/index-abc.js", "console.log(1)")
	after, files, err := SourceHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if after != base || files != 2 {
		t.Fatalf("node_modules/ or dist/ changed the source hash (%d files)", files)
	}

	// A content change must move it.
	write("src/app.ts", "const a = 2;")
	changed, _, err := SourceHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if changed == base {
		t.Fatal("editing a source file did not change the hash")
	}

	// So must a rename, even with identical bytes: the bundle was built from a
	// tree that no longer exists.
	if err := os.Rename(filepath.Join(root, "src/app.ts"), filepath.Join(root, "src/main.ts")); err != nil {
		t.Fatal(err)
	}
	renamed, _, err := SourceHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if renamed == changed {
		t.Fatal("renaming a source file did not change the hash")
	}
}

func TestBundleCarriesAShellAndHashedAssets(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	shell, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatalf("no shell in the embedded bundle: %v", err)
	}
	if !strings.Contains(string(shell), "/ui/assets/") {
		t.Errorf("the shell does not reference /ui/-based assets; check vite's base: %s", shell)
	}
	entries, err := fs.ReadDir(assets, "assets")
	if err != nil || len(entries) == 0 {
		t.Fatalf("the embedded bundle has no assets: %v", err)
	}
	// Source maps would double the released binary for something only a
	// developer with the sources can use.
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".map") {
			t.Errorf("source map %s shipped in the bundle", entry.Name())
		}
	}
}

func newUIServer(t *testing.T) http.Handler {
	t.Helper()
	handler, err := Handler()
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestHandlerServesTheShellForClientRoutes(t *testing.T) {
	handler := newUIServer(t)
	for _, path := range []string{MountPath, MountPath + "anything", MountPath + "deep/client/route"} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, rr.Code)
		}
		if !strings.Contains(rr.Body.String(), "<div id=\"root\">") {
			t.Errorf("%s did not serve the shell", path)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: shell Cache-Control %q, want no-cache", path, got)
		}
	}
}

func TestHandlerCachesHashedAssetsForever(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(assets, "assets")
	if err != nil || len(entries) == 0 {
		t.Fatal("no assets to check")
	}
	handler := newUIServer(t)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, MountPath+"assets/"+entries[0].Name(), nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("asset: status %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("hashed asset Cache-Control %q, want immutable", got)
	}
}

func TestHandlerSetsAStrictContentSecurityPolicy(t *testing.T) {
	handler := newUIServer(t)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, MountPath, nil))

	csp := rr.Header().Get("Content-Security-Policy")
	for _, directive := range []string{
		"default-src 'self'",
		"script-src 'self'",
		"connect-src 'self'",
		"object-src 'none'",
		"frame-ancestors 'none'",
	} {
		if !strings.Contains(csp, directive) {
			t.Errorf("CSP is missing %q: %s", directive, csp)
		}
	}
	// The UI runs no worker: nothing justifies admitting blob: code.
	if strings.Contains(csp, "blob:") {
		t.Errorf("CSP admits blob: code, which no part of the UI needs: %s", csp)
	}
	// The UI ships everything it uses, so nothing justifies either of these.
	if strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows eval: %s", csp)
	}
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("CSP allows inline script: %s", csp)
	}
	if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options %q", got)
	}
}

// shippedCSP is the whole policy, directive by directive. A directive missing
// here is a directive that must not exist: frame-src, child-src, worker-src and
// script-src-elem stay absent unless a reviewed change adds them here too.
// default-src 'self' is also the frame-src of a plugin page's iframe: it is what
// stops a page navigating its own frame to another site with what it was shown
// (D2793), so a frame-src wider than 'self' reopens that.
var shippedCSP = map[string]string{
	"default-src":     "'self'",
	"script-src":      "'self'",
	"style-src":       "'self' 'unsafe-inline'",
	"img-src":         "'self' data:",
	"font-src":        "'self'",
	"connect-src":     "'self'",
	"object-src":      "'none'",
	"base-uri":        "'none'",
	"frame-ancestors": "'none'",
	"form-action":     "'none'",
}

func parseCSP(csp string) map[string]string {
	out := map[string]string{}
	for _, d := range strings.Split(csp, ";") {
		name, sources, _ := strings.Cut(strings.TrimSpace(d), " ")
		out[name] = strings.TrimSpace(sources)
	}
	return out
}

func TestContentSecurityPolicyIsExactlyTheShippedConstant(t *testing.T) {
	handler := newUIServer(t)
	bundle, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(bundle, "assets")
	if err != nil || len(entries) == 0 {
		t.Fatal("no assets to check")
	}
	paths := map[string]string{
		"shell":    MountPath,
		"asset":    MountPath + "assets/" + entries[0].Name(),
		"fallback": MountPath + "some/route",
		"missing":  MountPath + "assets/scene-missing.js",
	}
	for name, p := range paths {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		got := parseCSP(rr.Header().Get("Content-Security-Policy"))
		if len(got) != len(shippedCSP) {
			t.Errorf("%s: directives %v, want exactly %v", name, got, shippedCSP)
		}
		for d, want := range shippedCSP {
			if got[d] != want {
				t.Errorf("%s: %s = %q, want %q", name, d, got[d], want)
			}
		}
		for d, srcs := range got {
			for _, src := range strings.Fields(srcs) {
				switch {
				case src == "'self'" || src == "'none'":
				case src == "'unsafe-inline'" && d == "style-src":
				case src == "data:" && d == "img-src":
				default:
					t.Errorf("%s: %s admits %q, which is a scheme, a host or an unsafe keyword", name, d, src)
				}
			}
		}
	}
}

// TestSecurityHeadersTakeNoInput: the policy cannot be parameterised by
// configuration or by a plugin's declaration. A change that gives the function
// an argument breaks this assignment at compile time and gets reviewed.
func TestSecurityHeadersTakeNoInput(t *testing.T) {
	var f func(http.ResponseWriter) = writeSecurityHeaders
	rr := httptest.NewRecorder()
	f(rr)
	if rr.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("no policy written")
	}
}

func TestHandlerIsReadOnly(t *testing.T) {
	handler := newUIServer(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(method, MountPath, nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", method, rr.Code)
		}
	}
}

// A traversal can never leave the bundle, and the build manifest is not part
// of what a browser may fetch.
func TestHandlerDoesNotEscapeTheBundleOrServeItsManifest(t *testing.T) {
	handler := newUIServer(t)
	for _, path := range []string{
		MountPath + "../../etc/passwd",
		MountPath + "..%2f..%2fetc%2fpasswd",
		MountPath + ProvenanceFile,
		MountPath + "..%2f..%2f" + ProvenanceFile,
	} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK {
			t.Errorf("%s: status %d, want 200", path, rr.Code)
		}
		if !strings.Contains(rr.Body.String(), "<div id=\"root\">") {
			t.Errorf("%s served something that is not the shell: %s", path, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "source_hash") {
			t.Errorf("%s served the build manifest", path)
		}
	}
}

// RedirectRoot sits outside the auth chain, so a browser that typed the bare
// address reaches the UI without already holding a token. It must redirect "/"
// and touch nothing else.
func TestRedirectRootOnlyTouchesTheRoot(t *testing.T) {
	var reached string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = r.URL.Path
		w.WriteHeader(http.StatusTeapot)
	})
	handler := RedirectRoot(inner)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusMovedPermanently {
		t.Errorf("/: status %d, want 301", rr.Code)
	}
	if got := rr.Header().Get("Location"); got != MountPath {
		t.Errorf("/: Location %q, want %q", got, MountPath)
	}
	if reached != "" {
		t.Errorf("/ reached the wrapped handler at %q", reached)
	}

	for _, path := range []string{"/mcp", "/health", "/api/ui/v1/kbs", "/ui/"} {
		reached = ""
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if reached != path {
			t.Errorf("%s did not pass through (reached %q)", path, reached)
		}
	}

	// A POST to "/" is not a browser typing an address: pass it through rather
	// than turning a write into a redirect.
	reached = ""
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", nil))
	if reached != "/" {
		t.Errorf("POST / was redirected instead of passed through")
	}
}

func TestHandlerAnswersNotFoundForAMissingAsset(t *testing.T) {
	handler := newUIServer(t)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, MountPath+"assets/scene-missing.js", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("a missing bundle asset: status %d, want 404 (an HTML shell here breaks a stale tab's lazy import)", rr.Code)
	}
	if rr.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("the 404 for a missing asset carries no Content-Security-Policy")
	}
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, MountPath+"some/route", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "<div id=\"root\">") {
		t.Fatalf("a client route must still get the shell, got %d", rr.Code)
	}
}

func TestHandlerRevalidatesWithAnETag(t *testing.T) {
	handler := newUIServer(t)
	for _, p := range []string{MountPath, MountPath + "theme-init.js", MountPath + "some/route"} {
		first := httptest.NewRecorder()
		handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, p, nil))
		tag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || tag == "" {
			t.Fatalf("%s: status %d, ETag %q: want 200 with a validator", p, first.Code, tag)
		}
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("If-None-Match", tag)
		second := httptest.NewRecorder()
		handler.ServeHTTP(second, req)
		if second.Code != http.StatusNotModified {
			t.Errorf("%s: a second GET with the ETag is %d, want 304", p, second.Code)
		}
	}
}

// A file git does not track (a .DS_Store Finder writes, a *.tsbuildinfo) is not
// a source: it must not move the hash a bundle is recorded with.
func TestSourceHashIgnoresUntrackedFilesInARepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	root := filepath.Join(repo, "web")
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{"src/app.ts": "const a = 1;", "package.json": "{}"} {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "web"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	base, files, err := SourceHash(root)
	if err != nil || files != 2 {
		t.Fatalf("hash: %v (%d files, want 2)", err, files)
	}
	for _, rel := range []string{".DS_Store", "tsconfig.tsbuildinfo", ".env.local"} {
		if err := os.WriteFile(filepath.Join(root, rel), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	after, files, err := SourceHash(root)
	if err != nil {
		t.Fatal(err)
	}
	if after != base || files != 2 {
		t.Fatalf("untracked files moved the source hash (%d files)", files)
	}
}

func TestCheckProvenance(t *testing.T) {
	if err := CheckProvenance(sourceDir, "dist"); err != nil {
		if _, serr := os.Stat(sourceDir); serr != nil {
			t.Skip("frontend sources are not present in this tree")
		}
		t.Fatalf("the committed bundle is stale for CheckProvenance: %v", err)
	}
	// A manifest of other sources is stale; a missing one is an error too.
	bundle := t.TempDir()
	if err := CheckProvenance(sourceDir, bundle); err == nil {
		t.Error("a bundle without provenance.json must fail")
	}
	if err := os.WriteFile(filepath.Join(bundle, ProvenanceFile), []byte(`{"source_hash":"0000000000000000","files":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckProvenance(sourceDir, bundle); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Errorf("a manifest of other sources must be reported stale, got %v", err)
	}
}

func TestAcceptsGzip(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "deflate, gzip": true, "gzip;q=0": false, "gzip; q=0.0": false,
		"gzip;q=0.5": true, "identity": false, "*": false, "br": false, "xgzip": false,
	} {
		if got := AcceptsGzip(header); got != want {
			t.Errorf("AcceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}

func get(t *testing.T, h http.Handler, p, acceptEncoding string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, p, nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// A client that accepts gzip gets the precompressed sibling with its own ETag;
// one that does not gets the identity bytes; both are told the answer varies.
func TestHandlerNegotiatesGzipForStaticAssets(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := fs.ReadDir(assets, "assets")
	var name string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".js") {
			name = e.Name()
			break
		}
	}
	if name == "" {
		t.Fatal("no js asset in the bundle")
	}
	if _, err := fs.Stat(assets, "assets/"+name+".gz"); err != nil {
		t.Fatalf("the bundle carries no precompressed sibling of %s: run `make web`", name)
	}
	plain, _ := fs.ReadFile(assets, "assets/"+name)
	handler := newUIServer(t)
	p := MountPath + "assets/" + name

	zipped := get(t, handler, p, "gzip, deflate")
	if zipped.Code != http.StatusOK || zipped.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip client: status %d, Content-Encoding %q", zipped.Code, zipped.Header().Get("Content-Encoding"))
	}
	if got := zipped.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("Vary %q, want Accept-Encoding", got)
	}
	if got := zipped.Header().Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("Content-Type %q, want javascript", got)
	}
	if !strings.Contains(zipped.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("Cache-Control %q lost immutable", zipped.Header().Get("Cache-Control"))
	}
	zr, err := gzip.NewReader(zipped.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !bytes.Equal(body, plain) {
		t.Error("the gzip body does not inflate to the asset")
	}

	identity := get(t, handler, p, "")
	if identity.Header().Get("Content-Encoding") != "" || !bytes.Equal(identity.Body.Bytes(), plain) {
		t.Error("a client that does not accept gzip must get the identity bytes")
	}
	if identity.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("identity Vary %q, want Accept-Encoding", identity.Header().Get("Vary"))
	}
	if refused := get(t, handler, p, "gzip;q=0"); refused.Header().Get("Content-Encoding") != "" {
		t.Error("gzip;q=0 must get identity")
	}
	if zipped.Header().Get("ETag") == identity.Header().Get("ETag") || zipped.Header().Get("ETag") == "" {
		t.Errorf("the variants need distinct ETags: %q vs %q", zipped.Header().Get("ETag"), identity.Header().Get("ETag"))
	}

	again := get(t, handler, p, "gzip", "If-None-Match", zipped.Header().Get("ETag"))
	if again.Code != http.StatusNotModified {
		t.Errorf("gzip revalidation: %d, want 304", again.Code)
	}
}

// The precompressed siblings are an implementation detail: not served by name,
// and a file with none (an icon) is untouched by the negotiation.
func TestHandlerDoesNotServeTheGzipSiblingsByName(t *testing.T) {
	assets, _ := Assets()
	entries, _ := fs.ReadDir(assets, "assets")
	handler := newUIServer(t)
	seen := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".gz") {
			continue
		}
		seen++
		rr := get(t, handler, MountPath+"assets/"+e.Name(), "gzip")
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", e.Name(), rr.Code)
		}
	}
	if seen == 0 {
		t.Error("the bundle has no .gz sibling")
	}
	rr := get(t, handler, MountPath+"brand/favicon-light.ico", "gzip")
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Encoding") != "" {
		t.Errorf("ico: status %d, Content-Encoding %q: want an untouched file", rr.Code, rr.Header().Get("Content-Encoding"))
	}
}

func TestCompressBundleWritesDeterministicSiblingsOnlyWhenSmaller(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("assets/a.js", strings.Repeat("console.log(1);\n", 500))
	write("assets/tiny.css", "a{}")
	write("brand/logo.png", strings.Repeat("x", 5000))
	write("assets/stale.js.gz", "old")
	if err := CompressBundle(dir); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(dir, "assets", "a.js.gz"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"assets/tiny.css.gz", "brand/logo.png.gz", "assets/stale.js.gz"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err == nil {
			t.Errorf("%s must not exist", rel)
		}
	}
	if err := CompressBundle(dir); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(filepath.Join(dir, "assets", "a.js.gz"))
	if !bytes.Equal(first, second) {
		t.Error("compressing twice gave different bytes")
	}
}
