// Package webui serves the embedded read-only Atlas UI (D227).
//
// The production bundle under dist/ is committed to the repository and
// embedded with go:embed. That is deliberate and it is the reason a generated
// artifact lives in version control: `go install
// github.com/BeppeTemp/cartographer/cmd/cartographer@latest` cannot run an npm
// build, and the promise is that every installation path — Homebrew, the
// Windows zip, the install scripts, the container, `go install` and the
// native service — serves the same UI from the one binary. A committed bundle
// is the price of that promise.
//
// What keeps the committed bundle honest is provenance.json: `make web` writes
// the hash of the web/ source tree into it, and TestBundleMatchesSource
// recomputes that hash and fails when the two disagree. The check is pure Go,
// so `make gate` catches a stale bundle on a machine with no Node installed.
// There is deliberately no reproducible-rebuild check: Vite output is not
// byte-stable across Node patch releases, and a gate that fails for reasons
// unrelated to the change is a gate that gets bypassed.
package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/procattr"
)

//go:embed all:dist
var bundle embed.FS

// MountPath is where the UI is served. The trailing slash is part of it: the
// SPA owns everything below this prefix and nothing at all outside it.
const MountPath = "/ui/"

// ProvenanceFile records which source tree produced the embedded bundle.
const ProvenanceFile = "provenance.json"

// Provenance is the manifest `make web` writes next to the bundle.
type Provenance struct {
	// SourceHash is the hash of the web/ source tree, as SourceHash computes
	// it. It is the whole point of the file.
	SourceHash string `json:"source_hash"`
	// Files is the number of source files that went into the hash, carried for
	// a human reading a diff: a hash that changed because one file moved looks
	// exactly like a hash that changed because the tree was emptied.
	Files int `json:"files"`
}

// Assets returns the embedded bundle rooted at its own directory, so the
// caller sees "index.html" rather than "dist/index.html".
func Assets() (fs.FS, error) {
	return fs.Sub(bundle, "dist")
}

// ReadProvenance returns the manifest embedded beside the bundle.
func ReadProvenance() (Provenance, error) {
	assets, err := Assets()
	if err != nil {
		return Provenance{}, err
	}
	raw, err := fs.ReadFile(assets, ProvenanceFile)
	if err != nil {
		return Provenance{}, fmt.Errorf("webui: reading %s: %w", ProvenanceFile, err)
	}
	var p Provenance
	if err := json.Unmarshal(raw, &p); err != nil {
		return Provenance{}, fmt.Errorf("webui: parsing %s: %w", ProvenanceFile, err)
	}
	return p, nil
}

// CheckProvenance reports whether the manifest in bundleDir names the sources in sourceDir:
// the check TestBundleMatchesSource runs on the embedded bundle, here on the bundle files of
// a tree, for `make ready` (scripts/ready.sh) to refuse a stale bundle before it is queued.
func CheckProvenance(sourceDir, bundleDir string) error {
	raw, err := os.ReadFile(filepath.Join(bundleDir, ProvenanceFile))
	if err != nil {
		return fmt.Errorf("webui: the bundle carries no provenance: %w", err)
	}
	var p Provenance
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("webui: parsing %s: %w", ProvenanceFile, err)
	}
	hash, files, err := SourceHash(sourceDir)
	if err != nil {
		return err
	}
	if hash != p.SourceHash {
		return fmt.Errorf("webui: the bundle is stale: %s hashes to %.12s (%d files) but the bundle was built from %.12s (%d files)",
			sourceDir, hash, files, p.SourceHash, p.Files)
	}
	return nil
}

// skipDir names the directories SourceHash never descends into: npm's install
// tree, the build output (hashing the bundle into its own provenance would be
// circular), editor droppings and agent state an agent session writes into its
// working directory (.omc), which would make a local bundle disagree with CI.
func skipDir(name string) bool {
	switch name {
	case "node_modules", "dist", ".vite", ".git", ".omc", "coverage", "playwright-report", "test-results":
		return true
	}
	return false
}

// SourceHash hashes a frontend source tree: every file path and its content,
// in sorted order. Paths are included, not only contents, so renaming a file
// changes the hash — a rename is a change to what the bundle was built from
// even when no byte of source moved.
//
// Inside a git repository the files are the ones git tracks: a .DS_Store, a
// *.tsbuildinfo or a .env.local a machine happens to hold is not a source, and
// hashing it would make `make web` record a provenance CI cannot reproduce.
// Outside one (a source tarball, a temp copy) the tree is walked.
func SourceHash(root string) (string, int, error) {
	paths, ok, err := trackedFiles(root)
	if err != nil {
		return "", 0, err
	}
	if !ok {
		if paths, err = walkFiles(root); err != nil {
			return "", 0, err
		}
	}
	sort.Strings(paths)

	digest := sha256.New()
	for _, rel := range paths {
		fmt.Fprintf(digest, "%s\x00", rel)
		file, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", 0, err
		}
		if _, err := io.Copy(digest, file); err != nil {
			file.Close()
			return "", 0, err
		}
		file.Close()
		fmt.Fprint(digest, "\x00")
	}
	return hex.EncodeToString(digest.Sum(nil)), len(paths), nil
}

// lsFilesTimeout bounds the `git ls-files` call: a git that hangs (it did, for
// 27 minutes, under the lander) must fail the build, not hold it.
var lsFilesTimeout = 30 * time.Second

// trackedFiles lists the files git tracks under root, relative to it, minus
// the directories skipDir names. ok is false when root is not inside a git
// work tree, git is missing, or it tracks nothing there. err is non-nil when
// git ran past lsFilesTimeout: never the walkFiles fallback, which hashes a
// different set of files than the tracked one.
func trackedFiles(root string) (paths []string, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), lsFilesTimeout)
	defer cancel()
	// -c core.fsmonitor=false and GIT_OPTIONAL_LOCKS=0: a listing needs neither a
	// filesystem monitor daemon nor the index lock a refresh would take.
	cmd := procattr.Hide(exec.CommandContext(ctx, "git", "-C", root, "-c", "core.fsmonitor=false", "ls-files", "-z", "--", "."))
	// gitx.Env drops GIT_DIR and the other repository pins: root alone names the
	// repository, as in every other git call of the client.
	cmd.Env = append(gitx.Env(), "GIT_OPTIONAL_LOCKS=0")
	// A killed git whose child keeps the pipe open must not hold Output past the deadline.
	cmd.WaitDelay = 2 * time.Second
	out, runErr := cmd.Output()
	if ctx.Err() != nil {
		return nil, false, fmt.Errorf("git ls-files in %s: no answer in %s: %w", root, lsFilesTimeout, ctx.Err())
	}
	if runErr != nil || len(out) == 0 {
		return nil, false, nil
	}
	for _, name := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		rel := name // relative to root: git runs there
		skip := false
		for _, seg := range strings.Split(path.Dir(rel), "/") {
			if skipDir(seg) {
				skip = true
			}
		}
		if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); statErr != nil {
			skip = true // tracked but deleted in the work tree
		}
		if !skip {
			paths = append(paths, rel)
		}
	}
	return paths, len(paths) > 0, nil
}

func walkFiles(root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("webui: walking %s: %w", root, err)
	}
	return paths, nil
}

// gzipExt is the suffix of a file's precompressed sibling in the bundle.
const gzipExt = ".gz"

// compressible names the bundle files worth a precompressed sibling: the scripts,
// styles and vector brand files (the 1 KB shell is served from memory).
func compressible(name string) bool {
	switch path.Ext(name) {
	case ".js", ".css", ".svg":
		return true
	}
	return false
}

// CompressBundle writes `<file>.gz` beside every text file of the bundle in
// dir (gzip level 9, no timestamp, so the same bytes give the same file), and
// removes a sibling whose file is gone or no longer smaller. The Handler
// serves the sibling to a client that accepts gzip: the binary then sends the
// shipped bundle in a quarter of its bytes without compressing at request time
// (#2620). `make web` runs it (internal/webui/gen) right after the build.
func CompressBundle(dir string) error {
	var sources []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, gzipExt) {
			return os.Remove(p) // rebuilt below: never a stale one
		}
		if compressible(p) {
			sources = append(sources, p)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("webui: walking %s: %w", dir, err)
	}
	for _, p := range sources {
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if _, err := zw.Write(raw); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		if buf.Len() >= len(raw) {
			continue
		}
		if err := os.WriteFile(p+gzipExt, buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// AcceptsGzip reports whether an Accept-Encoding header allows gzip: the token
// is listed and its q-value is not zero ("*" is not taken as consent: a client
// that wants gzip names it). The UI API's JSON uses the same rule.
func AcceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		params = strings.ReplaceAll(params, " ", "")
		if q, ok := strings.CutPrefix(strings.ToLower(params), "q="); ok {
			if v, err := strconv.ParseFloat(q, 64); err == nil && v <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// Handler serves the embedded UI under MountPath.
//
// Hashed asset filenames are immutable, so they are cached forever; the shell
// is not, so it must be revalidated or a browser keeps loading last release's
// entry point against this release's API. Any unknown path below MountPath
// serves the shell, because client-side routing owns those URLs — and nothing
// outside MountPath is routed here at all, which is what keeps the SPA
// fallback from swallowing /mcp, /health or /api.
func Handler() (http.Handler, error) {
	assets, err := Assets()
	if err != nil {
		return nil, err
	}
	shell, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		return nil, fmt.Errorf("webui: the embedded bundle has no index.html: %w", err)
	}
	files := http.FileServer(http.FS(assets))
	// The bundle is embedded with a zero modification time, so the file server
	// sends no Last-Modified: without an ETag a browser would download the
	// shell and the unhashed files in full on every load. Computed once.
	etags := map[string]string{}
	_ = fs.WalkDir(assets, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if raw, readErr := fs.ReadFile(assets, p); readErr == nil {
			sum := sha256.Sum256(raw)
			etags[p] = `"` + hex.EncodeToString(sum[:16]) + `"`
		}
		return nil
	})
	shellTag := etags["index.html"]
	// hasGzip: the files with a precompressed sibling in the bundle.
	hasGzip := map[string]bool{}
	for p := range etags {
		if base, ok := strings.CutSuffix(p, gzipExt); ok {
			hasGzip[base] = true
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		rel := strings.TrimPrefix(r.URL.Path, MountPath)
		// Clean resolves any ".." the request encoded, so a traversal can at
		// worst land on another file of the bundle -- never outside it.
		rel = strings.TrimPrefix(path.Clean("/"+rel), "/")

		// The provenance manifest is build metadata, not part of the UI: it is
		// embedded so a test can read it, not so a browser can.
		// A precompressed sibling is reached through its file and the negotiation,
		// never by its own name.
		if rel != "" && rel != "." && rel != ProvenanceFile && !strings.HasSuffix(rel, gzipExt) {
			if file, err := assets.Open(rel); err == nil {
				info, statErr := file.Stat()
				file.Close()
				if statErr == nil && !info.IsDir() {
					writeSecurityHeaders(w)
					if strings.HasPrefix(rel, "assets/") {
						w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					} else {
						w.Header().Set("Cache-Control", "no-cache")
					}
					if hasGzip[rel] {
						w.Header().Add("Vary", "Accept-Encoding")
						if AcceptsGzip(r.Header.Get("Accept-Encoding")) {
							if zipped, err := assets.Open(rel + gzipExt); err == nil {
								defer zipped.Close()
								if seeker, ok := zipped.(io.ReadSeeker); ok {
									w.Header().Set("Content-Encoding", "gzip")
									w.Header().Set("ETag", etags[rel+gzipExt])
									// The name picks the Content-Type; the zero time leaves out Last-Modified.
									http.ServeContent(w, r, rel, time.Time{}, seeker)
									return
								}
							}
						}
					}
					if tag := etags[rel]; tag != "" {
						w.Header().Set("ETag", tag)
					}
					r2 := r.Clone(r.Context())
					r2.URL.Path = "/" + rel
					files.ServeHTTP(w, r2)
					return
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		}

		// The SPA fallback is for client routes only: a missing bundle file is a
		// 404. A tab opened before an upgrade asks for a hashed chunk that no
		// longer exists, and the shell answering 200 made the import fail with
		// an HTML body, indistinguishable from a broken browser.
		if strings.HasPrefix(rel, "assets/") {
			writeSecurityHeaders(w)
			http.NotFound(w, r)
			return
		}

		writeSecurityHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		if shellTag != "" {
			w.Header().Set("ETag", shellTag)
			if r.Header.Get("If-None-Match") == shellTag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		w.Write(shell)
	}), nil
}

// writeSecurityHeaders applies the policy the UI is built to satisfy: no
// inline script, no eval, no remote origin of any kind. The UI ships every
// asset it uses, so `default-src 'self'` costs it nothing — which is exactly
// why it can be this strict. style-src allows 'unsafe-inline' because React
// sets element style attributes for the few values that are computed per
// element; a style attribute cannot execute script.
//
// The policy is a constant: nothing a plugin declares (a view, an app link)
// may add a directive, and the function takes no input so that stays true.
// The Atlas extension tiers (D1938) rely on it: the
// Atlas keeps its bearer token in browser storage, so no script but its own
// may ever run in the page. TestContentSecurityPolicyIsExactlyTheShippedConstant
// pins the exact set.
func writeSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		// No worker-src: the UI runs no worker since the live force layout
		// was removed, so default-src 'self' governs workers and a blob:
		// worker is refused.
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data:",
		"font-src 'self'",
		"connect-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"frame-ancestors 'none'",
		"form-action 'none'",
	}, "; "))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// RedirectRoot sends a browser that asked for "/" to the UI, and passes
// everything else through untouched.
//
// It wraps the *outside* of the authentication chain on purpose. A person
// typing the server's bare address has no bearer token yet, so inside the
// chain "/" would answer 401 and the UI would be reachable only by someone who
// already knew to type /ui/. Exempting "/" from authentication instead would
// weaken the middleware's default for every future endpoint; a redirect that
// reveals nothing is the narrower fix.
func RedirectRoot(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			http.Redirect(w, r, MountPath, http.StatusMovedPermanently)
			return
		}
		next.ServeHTTP(w, r)
	})
}
