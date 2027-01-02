package main

import (
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// treeForge is a forge of bare repositories, served as
// https://git.example.com/<path> through url.<base>.insteadOf.
type treeForge struct {
	t         *testing.T
	dir, data string
}

func newTreeForge(t *testing.T) *treeForge {
	t.Helper()
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	f := &treeForge{t: t, dir: t.TempDir(), data: filepath.Join(t.TempDir(), "data")}
	base := "file://" + filepath.ToSlash(f.dir) + "/"
	if !strings.HasPrefix(filepath.ToSlash(f.dir), "/") {
		base = "file:///" + filepath.ToSlash(f.dir) + "/"
	}
	global := filepath.Join(home, ".gitconfig")
	cfg := "[url \"" + base + "\"]\n\tinsteadOf = https://git.example.com/\n[user]\n\tname = user\n\temail = user@example.com\n"
	if err := os.WriteFile(global, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	return f
}

// kbRepo makes the bare repository at repo holding a KB whose `contains` lists
// children, given as name, remote pairs.
func (f *treeForge) kbRepo(repo string, children ...string) {
	f.t.Helper()
	files := map[string]string{"data/index.md": "# Index\n"}
	if len(children) > 0 {
		s := "contains:\n"
		for i := 0; i+1 < len(children); i += 2 {
			s += "  - name: " + children[i] + "\n    remote: \"" + children[i+1] + "\"\n"
		}
		files["settings.yaml"] = s
	}
	f.repo(repo, files)
}

func (f *treeForge) repo(repo string, files map[string]string) {
	f.t.Helper()
	bare := filepath.Join(f.dir, filepath.FromSlash(repo))
	work := f.t.TempDir()
	git := func(dir string, args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			f.t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.MkdirAll(bare, 0o755); err != nil {
		f.t.Fatal(err)
	}
	git(bare, "init", "-q", "--bare", "-b", "main")
	if files == nil {
		return
	}
	git(work, "init", "-q", "-b", "main")
	for name, content := range files {
		p := filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	git(work, "add", "-A")
	git(work, "commit", "-q", "-m", "seed")
	git(work, "push", "-q", bare, "main")
}

const teamURL = "https://git.example.com/team/"

// run is `kb clone <root> --tree --dry-run` with the data directory of the forge.
func (f *treeForge) run(root string, extra ...string) (int, string) {
	f.t.Helper()
	args := append([]string{root, "--tree", "--dry-run", "--data", f.data, "--config", filepath.Join(f.data, "..", "server.yaml")}, extra...)
	var code int
	out := captureTree(f.t, func() { code = cmdKBClone(args) })
	return code, out
}

// captureTree returns what fn writes to stdout and stderr.
func captureTree(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = file, file
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
	fn()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantOutput(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func lineOf(out, name string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "  "+name+"  ") {
			return l
		}
	}
	return ""
}

func threeLevels(f *treeForge) {
	f.kbRepo("team/root-kb", "kb-a", teamURL+"kb-a", "kb-b", "git.example.com/team/kb-b")
	f.kbRepo("team/kb-a", "kb-c", teamURL+"sub/kb-c", "root-kb", teamURL+"root-kb")
	f.kbRepo("team/kb-b", "kb-c", "git@git.example.com:team/sub/kb-c.git")
	f.kbRepo("team/sub/kb-c")
}

func TestKBTreeList(t *testing.T) {
	f := newTreeForge(t)
	threeLevels(f)

	// AC-kb-tree-clone-1
	code, first := f.run(teamURL + "root-kb")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, first)
	}
	_, second := f.run(teamURL + "root-kb")
	if first != second {
		t.Errorf("the list changes between runs:\n%s\n%s", first, second)
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(first), "\n") {
		names = append(names, strings.Fields(l)[0])
	}
	if !slices.Equal(names, []string{"root-kb", "kb-a", "kb-b", "kb-c"}) {
		t.Errorf("listed %v:\n%s", names, first)
	}
	// AC-kb-tree-clone-8
	if _, err := os.Stat(f.data); !os.IsNotExist(err) {
		t.Errorf("--dry-run made the data directory: %v", err)
	}
}

func TestKBTreeWhatIsLeftOut(t *testing.T) {
	f := newTreeForge(t)
	f.kbRepo("team/root-kb", "kb-a", teamURL+"kb-a", "code", teamURL+"code", "empty", teamURL+"empty",
		"gone", teamURL+"gone", "far", "https://other.example.com/team/far")
	f.kbRepo("team/kb-a", "kb-a", teamURL+"second", "default", teamURL+"dflt", "kb-b", teamURL+"kb-b")
	f.repo("team/code", map[string]string{"main.go": "package main\n"})
	f.repo("team/empty", nil)
	for _, r := range []string{"team/second", "team/dflt", "team/kb-b"} {
		f.kbRepo(r)
	}
	// A folder of the data directory holds a name of the tree.
	if err := os.MkdirAll(filepath.Join(f.data, "kb-b"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out := f.run(teamURL + "root-kb")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	for name, want := range map[string]string{
		"code": "not a KB", "empty": "empty", "gone": "not readable", "default": "name taken",
		"kb-b": "name taken", "far": "outside the group: cartographer kb clone",
	} {
		if !strings.Contains(lineOf(out, name), want) {
			t.Errorf("%s: want %q:\n%s", name, want, out)
		}
	}
	wantOutput(t, out, "kb-a  "+teamURL+"second  (in kb-a)  name taken", "`cartographer kb rename`")
}

func TestKBTreeLimitsAndForgedText(t *testing.T) {
	f := newTreeForge(t)
	// AC-kb-tree-clone-7
	chain := func(i int) string { return "c" + strings.Repeat("x", i) }
	for i := range 11 {
		f.kbRepo("team/"+chain(i), chain(i+1), teamURL+chain(i+1))
	}
	code, out := f.run(teamURL + chain(0))
	if code != 0 || lineOf(out, chain(8)) == "" || lineOf(out, chain(9)) != "" {
		t.Fatalf("code %d:\n%s", code, out)
	}
	wantOutput(t, out, "stopped at the limit of 64 KBs and 8 levels")

	var many []string
	for i := range 70 {
		name := fmt.Sprintf("m%02d", i)
		many = append(many, name, "https://other.example.com/team/"+name)
	}
	many = append([]string{"bad", `https://git.example.com/team/a\n  forged`}, many...)
	f.kbRepo("team/wide", many...)
	_, out = f.run(teamURL + "wide")
	wantOutput(t, out, "stopped at the limit", "7 entries left out")
	if regexp.MustCompile(`(?m)^  forged`).MatchString(out) {
		t.Errorf("a remote forged a line:\n%s", out)
	}
}

// TestKBTreeRemoteAnswers serves repositories over http: refusals and a redirect
// to a second listener that must receive nothing.
func TestKBTreeRemoteAnswers(t *testing.T) {
	f := newTreeForge(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	var mu sync.Mutex
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer other.Close()
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + f.dir, "GIT_HTTP_EXPORT_ALL=1"}}
	reads := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// AC-kb-tree-clone-1: one ref advertisement is one read.
		if repo, ok := strings.CutSuffix(r.URL.Path, "/info/refs"); ok {
			mu.Lock()
			reads[repo]++
			mu.Unlock()
		}
		for name, status := range map[string]int{"e401": 401, "e403": 403, "e404": 404} {
			if strings.HasPrefix(r.URL.Path, "/team/"+name) {
				w.WriteHeader(status)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/team/moved") {
			http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	// AC-kb-tree-clone-4: the person's own configuration follows redirects.
	global, err := os.OpenFile(os.Getenv("GIT_CONFIG_GLOBAL"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = global.WriteString("[http \"" + srv.URL + "\"]\n\tfollowRedirects = true\n\textraHeader = X-Test: secret\n")
	_ = global.Close()

	base := srv.URL + "/team/"
	// AC-kb-tree-clone-6: an http child of an https address, with a user, and one
	// with a password.
	f.kbRepo("team/clear", "kb-h", "http://hunter2@git.example.com/team/kb-h",
		"kb-p", "https://user:hunter3@git.example.com/team/kb-p")
	f.kbRepo("team/kb-h")
	if code, out := f.run(teamURL + "clear"); code != 0 || strings.Contains(out, "hunter") ||
		!strings.Contains(lineOf(out, "kb-h"), teamURL+"kb-h  (in clear)  to mount") ||
		!strings.Contains(lineOf(out, "kb-p"), "address not accepted") {
		t.Errorf("code %d:\n%s", code, out)
	}
	f.kbRepo("team/root-kb", "moved", base+"moved", "e401", base+"e401", "e403", base+"e403", "e404", base+"e404",
		"empty", base+"empty", "closed", closedURL+"/team/closed", "kid", base+"sub/kid")
	// AC-kb-tree-clone-3: outside the root's group, judged from a child.
	f.kbRepo("team/sub/kid", "stranger", other.URL+"/team/sub/stranger", "root-kb", base+"root-kb")
	f.repo("team/empty", nil)
	code, out := f.run(base+"root-kb", "--timeout", (30 * time.Second).String())
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	// AC-kb-tree-clone-5
	for name, want := range map[string]string{
		"moved": "moved", "e401": "not readable: no access, or no such repository", "e403": "not readable",
		"e404": "not readable", "empty": "empty", "closed": "outside the group",
	} {
		if !strings.Contains(lineOf(out, name), want) {
			t.Errorf("%s: want %q:\n%s", name, want, out)
		}
	}
	if !strings.Contains(lineOf(out, "stranger"), "outside the group") {
		t.Errorf("stranger:\n%s", out)
	}
	for _, repo := range []string{"/team/root-kb", "/team/sub/kid"} {
		if reads[repo] != 1 {
			t.Errorf("%s read %d times", repo, reads[repo])
		}
	}
	if len(elsewhere) != 0 {
		t.Errorf("the other host received %v", elsewhere)
	}
	if _, out = f.run(closedURL + "/team/root-kb"); !strings.Contains(out, "not reachable") {
		t.Errorf("a closed port:\n%s", out)
	}
}

func TestKBTreeUsage(t *testing.T) {
	f := newTreeForge(t)
	threeLevels(f)
	for _, args := range [][]string{
		{teamURL + "root-kb", "--tree"},
		{teamURL + "root-kb", "--tree", "--dry-run", "--branch", "b"},
		{teamURL + "root-kb", "--dry-run"},
		{teamURL + "root-kb", "--yes"},
		{"https://tok@git.example.com/team/root-kb", "--tree", "--dry-run"},
		{"../root-kb", "--tree", "--dry-run"},
	} {
		var code int
		captureTree(t, func() { code = cmdKBClone(args) })
		if code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}

	// AC-kb-tree-clone-8
	files := map[string]string{
		filepath.Join(f.data, "..", "server.yaml"):             "# mine\n",
		filepath.Join(os.Getenv("HOME"), ".cartographer.yaml"): "agents: [claude]\n",
	}
	for file, content := range files {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.run(teamURL + "root-kb")
	for file, want := range files {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Errorf("--dry-run changed %s: %q, %v", file, got, err)
		}
	}

	withClientServerURL(t, "https://cartographer.example.com")
	var code int
	out := captureTree(t, func() { code = cmdKBClone([]string{teamURL + "root-kb", "--tree", "--dry-run"}) })
	if code != 2 || strings.Contains(out, "root-kb  ") {
		t.Errorf("code %d:\n%s", code, out)
	}
	wantOutput(t, out, "acts on the LOCAL server's data dir")
}
