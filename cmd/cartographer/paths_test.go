package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

// placeholderServer is multiKBServer whose one KB, alpha, cites {{path:x}} in
// a concept: sync_pull lists it (D262) while serving no artifact at all.
func placeholderServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","kbs":[{"name":"alpha"}]}`))
			return
		}
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []map[string]string{{"type": "text", "text": `{"revision":"test","artifacts":[],"placeholders":["path:x"]}`}},
		}})
	}))
}

func TestDoConnect_UnresolvedPlaceholderNonTTYPrintsFix(t *testing.T) {
	srv := placeholderServer(t)
	defer srv.Close()
	dir := t.TempDir()
	opts := connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"alpha"}}
	res, err := doConnect(opts)
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if _, ok := res.Applied["claude"].NewLock.UnresolvedPlaceholders["path:x"]; !ok {
		t.Fatalf("path:x must be recorded unresolved: %+v", res.Applied["claude"].NewLock)
	}
	if got := res.Applied["claude"].NewLock.PlaceholderSources["path:x"]; !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Errorf("sources = %v, want [alpha]", got)
	}
	out := withStdout(t, func() { printConnectResult(dir, opts.Providers, opts, res) })
	if !strings.Contains(out, "cartographer paths set path:x \"<folder>\"") || !strings.Contains(out, "1 placeholder(s) not resolved") {
		t.Errorf("non-TTY connect must print the fix command:\n%s", out)
	}
	if strings.Count(out, "\n    path:x\n") != 1 {
		t.Errorf("the key must be reported once:\n%s", out)
	}
}

func TestDoConnect_PlaceholderStepWritesPaths(t *testing.T) {
	srv := placeholderServer(t)
	defer srv.Close()
	dir := t.TempDir()

	var asked []placeholderRow
	old := runPathsForm
	runPathsForm = func(rows []placeholderRow) (map[string]string, error) {
		asked = rows
		return map[string]string{"path:x": "/srv/x"}, nil
	}
	defer func() { runPathsForm = old }()

	res, err := doConnect(connectOptions{Providers: []string{"claude"}, Dir: dir, ServerURL: srv.URL + "/mcp", Name: "cartographer", KBs: []string{"alpha"}, PromptPaths: true})
	if err != nil {
		t.Fatalf("doConnect: %v", err)
	}
	if len(asked) != 1 || asked[0].Key != "path:x" || !reflect.DeepEqual(asked[0].KBs, []string{"alpha"}) || asked[0].Reason == "" {
		t.Errorf("form rows = %+v", asked)
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paths["x"] != "/srv/x" {
		t.Errorf("paths = %v, want x: /srv/x (stored without the kind prefix)", cfg.Paths)
	}
	lock := res.Applied["claude"].NewLock
	if len(lock.UnresolvedPlaceholders) != 0 || lock.ResolvedPlaceholders["path:x"] != "/srv/x" {
		t.Errorf("re-materialization must resolve path:x: %+v", lock)
	}
}

func TestCmdPaths_SetListUnsetRoundTrip(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "search_roots: [~/work]\nfuture_key: kept\n")

	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {
			Provider:               "claude",
			ResolvedPlaceholders:   map[string]string{"repo:tool": "/srv/tool"},
			UnresolvedPlaceholders: map[string]string{"path:x": "no entry"},
			PlaceholderSources:     map[string][]string{"repo:tool": {"kb-a"}, "path:x": {"kb-a", "work-kb"}},
		},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}

	var listed struct {
		Placeholders []placeholderRow `json:"placeholders"`
	}
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"list", "--json"}); code != 0 {
			t.Errorf("paths list = %d", code)
		}
	})
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("not JSON: %s", out)
	}
	want := []placeholderRow{
		{Key: "path:x", KBs: []string{"kb-a", "work-kb"}, Reason: "no entry"},
		{Key: "repo:tool", KBs: []string{"kb-a"}, Path: "/srv/tool"},
	}
	if !reflect.DeepEqual(listed.Placeholders, want) {
		t.Errorf("list = %+v, want %+v", listed.Placeholders, want)
	}

	out = withStdout(t, func() {
		if code := cmdPaths([]string{"set", "path:x", filepath.Join(home, "not-yet")}); code != 0 {
			t.Errorf("paths set = %d", code)
		}
	})
	if !strings.Contains(out, "cartographer sync") {
		t.Errorf("set must print the command that applies it: %s", out)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paths["x"] != filepath.Join(home, "not-yet") || len(cfg.SearchRoots) != 1 || cfg.SearchRoots[0] != "~/work" {
		t.Errorf("after set: paths=%v search_roots=%v", cfg.Paths, cfg.SearchRoots)
	}
	if data, _ := os.ReadFile(clientconfig.Path(home)); !strings.Contains(string(data), "future_key: kept") {
		t.Errorf("an unknown key must survive the save:\n%s", data)
	}

	withStdout(t, func() {
		if code := cmdPaths([]string{"unset", "x"}); code != 0 {
			t.Errorf("paths unset = %d", code)
		}
	})
	cfg, _ = clientconfig.Load(home)
	if _, ok := cfg.Paths["x"]; ok {
		t.Errorf("unset left the entry: %v", cfg.Paths)
	}
	if code := cmdPaths([]string{"unset", "x"}); code != 1 {
		t.Errorf("unset of a missing key = %d, want 1", code)
	}
	if code := cmdPaths([]string{"bogus"}); code != 2 {
		t.Errorf("unknown subcommand = %d, want 2", code)
	}
}

// TestCmdPaths_HelpPrintsEverySubcommand: `paths --help` used to reach the
// default `list`'s flag set, which printed only its own usage and exited 2 —
// never naming `set`, the fix the placeholder warning points at (#434).
func TestCmdPaths_HelpPrintsEverySubcommand(t *testing.T) {
	setHome(t, t.TempDir())
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"list", "--help"}, {"set", "-h"}, {"unset", "--help"}} {
		out := withStdout(t, func() {
			if code := cmdPaths(args); code != 0 {
				t.Errorf("paths %v = %d, want 0", args, code)
			}
		})
		for _, want := range []string{"Usage: cartographer paths", "set <key>", "unset <key>"} {
			if !strings.Contains(out, want) {
				t.Errorf("paths %v: stdout lacks %q:\n%s", args, want, out)
			}
		}
	}
}

func TestCmdPaths_SetNeedsAConfig(t *testing.T) {
	setHome(t, t.TempDir())
	if code := cmdPaths([]string{"set", "x", "/srv/x"}); code != 2 {
		t.Errorf("set without a config = %d, want 2", code)
	}
}

func TestPathWarnings(t *testing.T) {
	dir := t.TempDir()
	if w := pathWarnings("path", filepath.Join(dir, "missing")); len(w) != 1 {
		t.Errorf("missing path: %v", w)
	}
	if w := pathWarnings("path", dir); len(w) != 0 {
		t.Errorf("existing path: %v", w)
	}
	if w := pathWarnings("repo", dir); len(w) != 1 || !strings.Contains(w[0], "not a git clone") {
		t.Errorf("repo key on a plain directory: %v", w)
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if w := pathWarnings("repo", dir); len(w) != 0 {
		t.Errorf("repo key on a clone: %v", w)
	}
}

func TestStatusJSON_UnresolvedPlaceholdersOnlyWhenPresent(t *testing.T) {
	home := t.TempDir()
	if rows := snapshotUnresolvedPlaceholders(home); rows != nil {
		t.Errorf("no lockfile: %v", rows)
	}
	data, _ := json.Marshal(statusSnapshot{})
	if strings.Contains(string(data), "unresolved_placeholders") {
		t.Errorf("field must be omitted when empty: %s", data)
	}

	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", UnresolvedPlaceholders: map[string]string{"path:x": "no entry"}},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	s := statusSnapshot{UnresolvedPlaceholders: snapshotUnresolvedPlaceholders(home)}
	data, _ = json.Marshal(s)
	if !strings.Contains(string(data), `"unresolved_placeholders":[{"key":"path:x","reason":"no entry"}]`) {
		t.Errorf("field missing or malformed: %s", data)
	}
}

// The keys follow the binding exactly as the artifacts do (D262): a provider
// never resolves — nor learns — a key only an unbound KB cites.
func TestPlaceholdersForProjection(t *testing.T) {
	cs := candidateSet{Placeholders: map[string][]string{
		"kb-a":    {"path:shared", "repo:a-only"},
		"work-kb": {"path:shared", "path:w-only"},
	}}
	cfg := &clientconfig.Config{KnownKBs: []string{"kb-a", "work-kb"}, Clients: map[string]clientconfig.ClientBinding{"codex": {KBs: []string{"kb-a"}}}}

	if got, want := cs.placeholdersForProjection(cfg, syncProjection{Provider: "claude"}), map[string][]string{
		"path:shared": {"kb-a", "work-kb"}, "repo:a-only": {"kb-a"}, "path:w-only": {"work-kb"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("default binding = %v, want %v", got, want)
	}
	if got, want := cs.placeholdersForProjection(cfg, syncProjection{Provider: "codex"}), map[string][]string{
		"path:shared": {"kb-a"}, "repo:a-only": {"kb-a"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("explicit binding = %v, want %v", got, want)
	}
	if got, want := cs.placeholdersForProjection(cfg, syncProjection{Provider: "claude", Workspace: "/w", KBs: []string{"work-kb"}}), map[string][]string{
		"path:shared": {"work-kb"}, "path:w-only": {"work-kb"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("workspace = %v, want %v", got, want)
	}
	if got := cs.placeholdersForProjection(cfg, syncProjection{Provider: "claude", BundleOnly: true}); got != nil {
		t.Errorf("bundle-only = %v, want nil", got)
	}
}

// TestCmdPaths_IgnoreListUnsetAndSyncWarning: a key marked absent on this
// machine (D282) drops out of the sync warning, `status` and the connect
// step, is listed as ignored, and `unset` brings the warning back.
func TestCmdPaths_IgnoreListUnsetAndSyncWarning(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "future_key: kept\n")
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {
			Provider:               "claude",
			UnresolvedPlaceholders: map[string]string{"repo:work": "not found", "path:x": "no entry"},
			PlaceholderSources:     map[string][]string{"repo:work": {"work-kb"}, "path:x": {"kb-a"}},
		},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	results := map[string]provisioning.AppliedResult{"claude": {NewLock: lf.Providers["claude"]}}
	warn := func() string {
		return withStdout(t, func() { printApplySummary(os.Stdout, home, results, false, nil) })
	}

	// Unprefixed and unknown to the lock is refused; prefixed or known is fine.
	if code := cmdPaths([]string{"ignore", "nothing"}); code != 2 {
		t.Errorf("ignore of an unknown unprefixed key = %d, want 2", code)
	}
	if code := cmdPaths([]string{"ignore", "work"}); code != 0 {
		t.Fatalf("ignore work = %d", code)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.IgnoredPaths, []string{"repo:work"}) {
		t.Errorf("IgnoredPaths = %v", cfg.IgnoredPaths)
	}
	if data, _ := os.ReadFile(clientconfig.Path(home)); !strings.Contains(string(data), "future_key: kept") {
		t.Errorf("an unknown key must survive the save:\n%s", data)
	}

	out := warn()
	if !strings.Contains(out, "1 placeholder(s) not resolved") || strings.Contains(out, "repo:work") {
		t.Errorf("an ignored key must leave the sync warning:\n%s", out)
	}
	if rows := snapshotUnresolvedPlaceholders(home); len(rows) != 1 || rows[0].Key != "path:x" {
		t.Errorf("status rows = %+v", rows)
	}

	var listed struct {
		Placeholders []placeholderRow `json:"placeholders"`
	}
	js := withStdout(t, func() { cmdPaths([]string{"list", "--json"}) })
	if err := json.Unmarshal([]byte(js), &listed); err != nil {
		t.Fatalf("not JSON: %s", js)
	}
	if len(listed.Placeholders) != 2 || !listed.Placeholders[1].Ignored || listed.Placeholders[0].Ignored {
		t.Errorf("list --json = %+v", listed.Placeholders)
	}
	if txt := withStdout(t, func() { cmdPaths([]string{"list"}) }); !strings.Contains(txt, "IGNORED") || !strings.Contains(txt, "1 unresolved") {
		t.Errorf("list must show the key as ignored and count one unresolved:\n%s", txt)
	}

	// A mapped key cannot be ignored; mapping an ignored key lifts the ignore.
	if code := cmdPaths([]string{"set", "path:x", "/srv/x"}); code != 0 {
		t.Fatal("set")
	}
	if code := cmdPaths([]string{"ignore", "path:x"}); code != 1 {
		t.Errorf("ignore of a mapped key = %d, want 1", code)
	}
	if code := cmdPaths([]string{"set", "repo:work", "/srv/work"}); code != 0 {
		t.Fatal("set")
	}
	if cfg, _ = clientconfig.Load(home); len(cfg.IgnoredPaths) != 0 {
		t.Errorf("set must supersede the ignore: %v", cfg.IgnoredPaths)
	}

	// unset reverts an ignore.
	cmdPaths([]string{"unset", "work"})
	if code := cmdPaths([]string{"ignore", "repo:work"}); code != 0 {
		t.Fatal("ignore")
	}
	if code := cmdPaths([]string{"unset", "repo:work"}); code != 0 {
		t.Errorf("unset of an ignored key = %d", code)
	}
	if out := warn(); !strings.Contains(out, "2 placeholder(s) not resolved") {
		t.Errorf("unset must restore the warning:\n%s", out)
	}
}

// TestUnresolvedAcross_NewSinceLastSync: only the keys the projection had not
// already recorded are "fresh" (D282).
func TestUnresolvedAcross_NewSinceLastSync(t *testing.T) {
	results := map[string]provisioning.AppliedResult{"claude": {
		NewLock:         provisioning.Lock{UnresolvedPlaceholders: map[string]string{"path:old": "r", "path:new": "r", "path:off": "r"}},
		PriorUnresolved: []string{"path:old"},
	}}
	un, fresh, _ := unresolvedAcross(results, []string{"path:off"})
	if len(un) != 2 || !fresh["path:new"] || fresh["path:old"] || fresh["path:off"] {
		t.Errorf("unresolved=%v fresh=%v", un, fresh)
	}
}

// okf.PathsSetCommand repeats the plain-word rule of mcpexec.SafeKey, which it
// cannot import: the two must agree.
func TestPathsSetCommandAgreesWithSafeKey(t *testing.T) {
	for _, key := range []string{"x", "org/x", "a.b_c-d", "-x", "a b", "a&calc", "a;b", "x\u2019", "$HOME", "a\nb", "a`b", "a|b", "{x}", "<k>"} {
		id := "path:" + key
		cmd, ok := okf.PathsSetCommand(id)
		if want := mcpexec.SafeKey(id) && okf.ValidPlaceholderKey(key); ok != want {
			t.Errorf("PathsSetCommand(%q) = %q, %v; want ok=%v", id, cmd, ok, want)
		}
	}
}

// AC-missing-local-path-6: the first line of a key and the stdout of `resolve`
// are what scripts read; the advice is on lines of its own.
func TestCmdPathsList_QuestionUnderUnresolvedKey(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	target := t.TempDir()
	writeClientConfig(t, home, "paths:\n  ok: "+strconv.Quote(target)+"\n")
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": {
		Provider:               "claude",
		ResolvedPlaceholders:   map[string]string{"path:ok": target},
		UnresolvedPlaceholders: map[string]string{"path:x": "no entry"},
		PlaceholderDecls:       map[string]contract.PathDecl{"path:x": {Description: "Shared contracts"}},
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() { cmdPathsList(nil) })
	for _, want := range []string{
		"path:ok\t-\t" + escapeControl(target) + "\n",
		"path:x\t-\tUNRESOLVED: no entry\n\tShared contracts\n" +
			"\tAsk the person where this folder is on this computer: \"Shared contracts\"; run: cartographer paths set path:x \"<folder>\"\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	var code int
	if out := withStdout(t, func() { code = cmdResolve([]string{"path:ok"}) }); out != target+"\n" || code != 0 {
		t.Errorf("resolved resolve: stdout = %q, exit %d", out, code)
	}
	if out := withStdout(t, func() { code = cmdResolve([]string{"path:x"}) }); out != "" || code != 1 {
		t.Errorf("unresolved resolve: stdout = %q, exit %d", out, code)
	}
}

// homeAndOtherFolder sets a test HOME whose client file and lock hold path:x
// resolved to a folder, and moves to a folder with a client file of its own.
func homeAndOtherFolder(t *testing.T) (home, other string) {
	t.Helper()
	home, other = t.TempDir(), t.TempDir()
	setHome(t, home)
	if err := clientconfig.Save(home, &clientconfig.Config{Paths: map[string]string{"x": home}}); err != nil {
		t.Fatal(err)
	}
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {ResolvedPlaceholders: map[string]string{"path:x": home}},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(other, &clientconfig.Config{}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(other)
	return home, other
}

func TestCmdPathsList_NamesTheClientFileRead(t *testing.T) {
	home, _ := homeAndOtherFolder(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	read := "client file: " + clientconfig.Path(home) + " (read from every folder; the current folder does not matter)"
	ignored := clientconfig.Path(cwd) + " is not read"

	// AC-missing-local-path-7
	var out string
	errOut := withStderr(t, func() { out = withStdout(t, func() { cmdPaths([]string{"list"}) }) })
	if errOut != read+"\n"+ignored+"\n" || !strings.HasPrefix(out, "path:x\t") {
		t.Errorf("list: stdout %q, stderr %q", out, errOut)
	}
	errOut = withStderr(t, func() { withStdout(t, func() { cmdPaths([]string{"set", "path:x", home}) }) })
	if !strings.Contains(errOut, read) || !strings.Contains(errOut, ignored) {
		t.Errorf("set: stderr %q", errOut)
	}

	// AC-missing-local-path-8
	js := withStdout(t, func() { cmdPaths([]string{"list", "--json"}) })
	var listed struct {
		ClientFile   string           `json:"client_file"`
		Placeholders []placeholderRow `json:"placeholders"`
	}
	if err := json.Unmarshal([]byte(js), &listed); err != nil {
		t.Fatalf("list --json: %v\n%s", err, js)
	}
	if listed.ClientFile != clientconfig.Path(home) || !reflect.DeepEqual(listed.Placeholders, []placeholderRow{{Key: "path:x", Path: home}}) {
		t.Errorf("list --json = %+v", listed)
	}

	// From the home folder itself nothing is ignored.
	t.Chdir(home)
	errOut = withStderr(t, func() { withStdout(t, func() { cmdPaths([]string{"list"}) }) })
	if errOut != read+"\n" {
		t.Errorf("list from home: stderr %q", errOut)
	}
}

func TestCmdResolve_NamesTheClientFileOnFailureOnly(t *testing.T) {
	home, _ := homeAndOtherFolder(t)

	// AC-missing-local-path-9
	var code int
	errOut := withStderr(t, func() { withStdout(t, func() { code = cmdResolve([]string{"path:x"}) }) })
	if code != 0 || errOut != "" {
		t.Errorf("resolved: code %d, stderr %q", code, errOut)
	}
	errOut = withStderr(t, func() { code = cmdResolve([]string{"path:nope"}) })
	if code != 1 || !strings.Contains(errOut, "client file: "+clientconfig.Path(home)) || strings.Contains(errOut, "is missing") {
		t.Errorf("unresolved: code %d, stderr %q", code, errOut)
	}
	if err := os.Remove(clientconfig.Path(home)); err != nil {
		t.Fatal(err)
	}
	errOut = withStderr(t, func() { code = cmdResolve([]string{"path:nope"}) })
	if code != 1 || !strings.Contains(errOut, clientconfig.Path(home)+" is missing") {
		t.Errorf("no client file: code %d, stderr %q", code, errOut)
	}
}

func TestCmdPaths_MissingOrBrokenClientFileIsSaid(t *testing.T) {
	for name, tc := range map[string]struct {
		content        string // "" removes the client file
		list, resolves string
	}{
		"missing": {"", " is missing: run `cartographer connect`", "To fix it: run `cartographer connect`"},
		"broken":  {"paths: [\n", " could not be loaded: correct the file: clientconfig: parse ", " could not be loaded: correct the file: clientconfig: parse "},
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := homeAndOtherFolder(t)
			path := clientconfig.Path(home)
			var err error
			if tc.content == "" {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, []byte(tc.content), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			// Nothing the list prints advises a command that fails here, with a
			// key to report and with none.
			noAdvice := func(out string) {
				t.Helper()
				for _, bad := range []string{"paths set", "paths ignore", "sync`", "Ask the person"} {
					if strings.Contains(out, bad) {
						t.Errorf("list advises %q:\n%s", bad, out)
					}
				}
			}
			noAdvice(withStdout(t, func() { withStderr(t, func() { cmdPaths([]string{"list"}) }) }))
			lock := func(l provisioning.Lock) {
				t.Helper()
				if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": l}}); err != nil {
					t.Fatal(err)
				}
			}
			lock(provisioning.Lock{UnresolvedPlaceholders: map[string]string{"path:y": "no entry"}})
			out := withStdout(t, func() { withStderr(t, func() { cmdPaths([]string{"list"}) }) })
			if out != "path:y\t-\tUNRESOLVED: no entry\n" {
				t.Errorf("list with an unresolved key: %q", out)
			}
			noAdvice(out)
			for _, args := range [][]string{{"list"}, {"list", "--json"}} {
				var code int
				var out string
				errOut := withStderr(t, func() { out = withStdout(t, func() { code = cmdPaths(args) }) })
				if code != 0 || !strings.Contains(errOut, path+tc.list) {
					t.Errorf("%v: code %d, stderr %q", args, code, errOut)
				}
				if len(args) == 2 && !json.Valid([]byte(out)) {
					t.Errorf("%v: stdout is not JSON: %q", args, out)
				}
			}
			for _, id := range []string{"path:nope", "repo:nope"} {
				var code int
				errOut := withStderr(t, func() { code = cmdResolve([]string{id}) })
				if code != 1 || !strings.Contains(errOut, tc.resolves) || strings.Contains(errOut, "paths set") || strings.Contains(errOut, "paths suggest") {
					t.Errorf("resolve %s: code %d, stderr %q", id, code, errOut)
				}
			}
		})
	}
}

// The file may record a folder for the key: unread, it must not be passed over
// for the KB's default. A missing file records nothing, so the default stands.
func TestCmdResolve_ClientFileThatDoesNotLoadGivesNoFolder(t *testing.T) {
	for _, declared := range []bool{true, false} {
		home, _ := homeAndOtherFolder(t)
		def := filepath.Join(home, "kb-default")
		if err := os.MkdirAll(def, 0o755); err != nil {
			t.Fatal(err)
		}
		l := provisioning.Lock{}
		if declared {
			l.PlaceholderDecls = map[string]contract.PathDecl{"path:docs": {Default: "~/kb-default"}}
		}
		if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": l}}); err != nil {
			t.Fatal(err)
		}
		path := clientconfig.Path(home)
		if err := os.WriteFile(path, []byte("paths:\n  docs: /recorded\nbroken: [\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var code int
		var out string
		errOut := withStderr(t, func() { out = withStdout(t, func() { code = cmdResolve([]string{"path:docs"}) }) })
		if code != 1 || out != "" || strings.Contains(errOut, "note:") || strings.Contains(errOut, "paths set") {
			t.Errorf("declared %v, broken: code %d, stdout %q, stderr %q", declared, code, out, errOut)
		}
		// The same line as `paths list`.
		listErr := withStderr(t, func() { withStdout(t, func() { cmdPaths([]string{"list"}) }) })
		if !strings.Contains(errOut, path+" could not be loaded: ") || errOut != listErr {
			t.Errorf("declared %v: resolve says %q, list says %q", declared, errOut, listErr)
		}

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		errOut = withStderr(t, func() { out = withStdout(t, func() { code = cmdResolve([]string{"path:docs"}) }) })
		if declared && (code != 0 || strings.TrimSpace(out) != def || !strings.Contains(errOut, "declared default")) {
			t.Errorf("missing file, default: code %d, stdout %q, stderr %q", code, out, errOut)
		}
		if !declared && (code != 1 || out != "" || !strings.Contains(errOut, path+" is missing")) {
			t.Errorf("missing file, no default: code %d, stdout %q, stderr %q", code, out, errOut)
		}
	}
}

func TestCmdPathsSet_FolderWithSpacesAsksForQuotes(t *testing.T) {
	setHome(t, t.TempDir())

	// AC-missing-local-path-10
	var code int
	errOut := withStderr(t, func() { code = cmdPaths([]string{"set", "path:x", "Drive", "-", "Org"}) })
	if code != 2 || !strings.Contains(errOut, "put it in quotes") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}

// A key from a KB that is not a plain word (typographic quotes, `&`, a space)
// gets no command from `paths suggest`, even with a candidate path.
func TestCmdPathsSuggest_NoCommandForAKeyThatIsNotAPlainWord(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "future_key: kept\n")
	keys := []string{"path:x\u2019;calc;\u2018y", "path:a&calc", "path:a b"}
	unres, srcs := map[string]string{}, map[string][]string{}
	for _, k := range keys {
		unres[k] = "no entry"
		srcs[k] = []string{"kb-a"}
	}
	if err := os.MkdirAll(filepath.Join(home, ".config", "a&calc"), 0o755); err != nil {
		t.Fatal(err)
	}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", UnresolvedPlaceholders: unres, PlaceholderSources: srcs},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"suggest"}); code != 0 {
			t.Errorf("paths suggest = %d", code)
		}
	})
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "cartographer paths set") && !strings.Contains(line, "no command is printed") {
			t.Errorf("a command was printed for a key that is not a plain word: %q", line)
		}
	}
}

// rawPathsText is KB text with a line break and an ESC; shownPathsText is how it
// is printed.
const (
	rawPathsText   = "line one\nline two\x1b[2J"
	shownPathsText = `line one\nline two\x1b[2J`
)

// AC-paths-text-escaped-1
func TestCmdPathsSuggest_PrintsTheDescriptionOnOneLine(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": {
		Provider:               "claude",
		UnresolvedPlaceholders: map[string]string{"path:x": "no entry"},
		PlaceholderSources:     map[string][]string{"path:x": {"kb-a"}},
		PlaceholderDecls:       map[string]contract.PathDecl{"path:x": {Description: rawPathsText}},
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"suggest"}); code != 0 {
			t.Errorf("paths suggest = %d", code)
		}
	})
	if !strings.Contains(out, "\t"+shownPathsText+"\n") || strings.Contains(out, "\x1b") {
		t.Errorf("output: %q", out)
	}
}

// D320: `paths suggest` proposes the paths.yaml default when it exists here,
// and the `path:` home-relative guesses, without writing anything.
func TestCmdPathsSuggest_FindsDefault(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "future_key: kept\n")
	def := filepath.Join(home, "testpath")
	if err := os.MkdirAll(def, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".config", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {
			Provider:               "claude",
			UnresolvedPlaceholders: map[string]string{"path:data": "no entry", "path:notes": "no entry", "path:none": "no entry"},
			PlaceholderSources:     map[string][]string{"path:data": {"kb-a"}, "path:notes": {"kb-a"}, "path:none": {"kb-a"}},
			PlaceholderDecls:       map[string]contract.PathDecl{"path:data": {Description: "the data dir", Default: "~/testpath"}},
		},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(clientconfig.Path(home))
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"suggest"}); code != 0 {
			t.Errorf("paths suggest = %d", code)
		}
	})
	for _, want := range []string{
		"cartographer paths set path:data " + hintQuote(runtime.GOOS, def),
		"the data dir",
		"cartographer paths set path:notes " + hintQuote(runtime.GOOS, filepath.Join(home, ".config", "notes")),
		"(no suggestion — use cartographer paths set path:none <path>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("suggest lacks %q:\n%s", want, out)
		}
	}
	if after, _ := os.ReadFile(clientconfig.Path(home)); string(after) != string(before) {
		t.Errorf("suggest must not write the config")
	}
}

func TestCmdPathsSuggest_SkipsIgnored(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "ignored_paths:\n  - path:gone\n")
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {
			Provider:               "claude",
			UnresolvedPlaceholders: map[string]string{"path:gone": "no entry"},
			PlaceholderSources:     map[string][]string{"path:gone": {"kb-a"}},
		},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() { cmdPaths([]string{"suggest"}) })
	if strings.Contains(out, "path:gone") || !strings.Contains(out, "nothing to suggest") {
		t.Errorf("an ignored key must not be suggested:\n%s", out)
	}
}

func TestRepoCandidates(t *testing.T) {
	idx := &repoindex.Index{Repos: map[repoindex.RemoteKey][]string{
		"example.com/user/tool":   {"/src/tool"},
		"example.com/user/other":  {"/src/tool-fork"},
		"example.com/user/tools2": {"/src/x"},
	}}
	got := repoCandidates(idx, "tool")
	want := []string{"/src/tool", "/src/x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("repoCandidates = %v, want %v", got, want)
	}
}

// `paths set repo:x .` stores the directory it was typed in: the sync that
// resolves it runs from a hook or the timer, in another cwd (#1501).
func TestCmdPathsSet_StoresAnAbsolutePath(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	work := t.TempDir()
	t.Chdir(work)

	out := withStdout(t, func() {
		if code := cmdPaths([]string{"set", "repo:x", "."}); code != 0 {
			t.Fatalf("paths set = %d", code)
		}
	})
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(".")
	if cfg.Paths["x"] != want || !filepath.IsAbs(cfg.Paths["x"]) {
		t.Errorf("stored %q, want the absolute %q", cfg.Paths["x"], want)
	}
	if !strings.Contains(out, want) {
		t.Errorf("the registered path is not printed: %q", out)
	}
	if code := cmdPaths([]string{"set", "repo:t", "~/tool"}); code != 0 {
		t.Fatalf("paths set tilde = %d", code)
	}
	cfg, _ = clientconfig.Load(home)
	if cfg.Paths["t"] != "~/tool" {
		t.Errorf("a tilde path must stay as typed, got %q", cfg.Paths["t"])
	}
}

// `paths unset repo:x` keeps the ignore of path:x, and the reverse (D282).
func TestCmdPathsUnset_KindOnlyRemovesThatIgnore(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "ignored_paths: [repo:x, path:x]\n")
	if code := cmdPaths([]string{"unset", "repo:x"}); code != 0 {
		t.Fatalf("paths unset = %d", code)
	}
	cfg, err := clientconfig.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.IgnoredPaths) != 1 || cfg.IgnoredPaths[0] != "path:x" {
		t.Errorf("ignores = %v, want [path:x]", cfg.IgnoredPaths)
	}
}

// A server-declared default is expanded under the same rule as at apply time:
// a backslash or a colon after the home prefix makes it no default at all.
func TestCmdPathsSuggest_IgnoresDefaultWithBackslashOrColon(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "future_key: kept\n")
	decls := map[string]contract.PathDecl{}
	unresolved := map[string]string{}
	sources := map[string][]string{}
	for key, def := range map[string]string{"path:bs": `~/a\..\b`, "path:colon": "~/C:/x"} {
		decls[key], unresolved[key], sources[key] = contract.PathDecl{Description: "d", Default: def}, "no entry", []string{"kb-a"}
	}
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{"claude": {
		Provider: "claude", UnresolvedPlaceholders: unresolved, PlaceholderSources: sources, PlaceholderDecls: decls,
	}}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"suggest"}); code != 0 {
			t.Errorf("paths suggest = %d", code)
		}
	})
	if strings.Contains(out, `a\`) || strings.Contains(out, "C:") {
		t.Errorf("a refused default was suggested:\n%s", out)
	}
	if strings.Count(out, "(no suggestion") != 2 {
		t.Errorf("want no suggestion for both keys:\n%s", out)
	}
}

// `paths set` refuses a key no placeholder can match or that could not be shown
// safely, and stores nothing (a behaviour change for a brace key).
func TestCmdPathsSet_RefusesUnusableKeys(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	for _, key := range []string{"a{b}", "a}b", "a|b", "a`b", "a\nb"} {
		var code int
		stderr := withStderr(t, func() { code = cmdPaths([]string{"set", "path:" + key, "/tmp/x"}) })
		if code != 2 || !strings.Contains(stderr, "key must be non-empty") {
			t.Errorf("paths set %q = %d, stderr %q", key, code, stderr)
		}
	}
	if code := cmdPaths([]string{"set", "path:shared_drive", "/tmp/x"}); code != 0 {
		t.Errorf("paths set shared_drive = %d", code)
	}
	cfg, _ := clientconfig.Load(home)
	if len(cfg.Paths) != 1 || cfg.Paths["shared_drive"] == "" {
		t.Errorf("paths = %v", cfg.Paths)
	}
}

// #2497: a key without a recognized prefix is stored whole (a colon included)
// and serves both kinds; set says so on stdout, with the exit code unchanged. A
// prefixed key gets no note, and a key is a name: x/../y is stored as typed.
func TestCmdPathsSet_BareKeyIsExplainedAndKeysAreLiteral(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	dir := t.TempDir()
	for _, c := range []struct {
		arg, stored string
		note        bool
	}{
		{"foo:bar", "foo:bar", true},
		{"plain", "plain", true},
		{"path:x/../y", "x/../y", false},
	} {
		var code int
		out := withStdout(t, func() { code = cmdPaths([]string{"set", c.arg, dir}) })
		if code != 0 {
			t.Fatalf("paths set %s = %d, want 0", c.arg, code)
		}
		note := "note: " + c.stored + " has no repo: or path: prefix: it is stored as the name " + c.stored +
			" and resolves {{repo:" + c.stored + "}} and {{path:" + c.stored + "}}"
		if got := strings.Contains(out, note); got != c.note {
			t.Errorf("paths set %s: note printed = %v, want %v:\n%s", c.arg, got, c.note, out)
		}
		if cfg, _ := clientconfig.Load(home); cfg.Paths[c.stored] != dir {
			t.Errorf("paths set %s: paths = %v, want %q stored as typed", c.arg, cfg.Paths, c.stored)
		}
	}
	// A key whose kind the lock file records is not a bare one: no note (#2497).
	if err := provisioning.WriteLockFile(lockFilePath(home), provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", ResolvedPlaceholders: map[string]string{"path:known": dir}},
	}}); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() { cmdPaths([]string{"set", "known", dir}) })
	if strings.Contains(out, "note:") || !strings.Contains(out, "paths: path:known -> ") {
		t.Errorf("paths set known (recorded kind): want no note and the kind applied:\n%s", out)
	}
	help := withStdout(t, func() { cmdPaths([]string{"set", "-h"}) })
	for _, want := range []string{"with or without its prefix", "resolves {{repo:<name>}} and", "is the name foo:bar, not a kind", "A key is a literal name, not a path: x/../y", "never normalized"} {
		if !strings.Contains(help, want) {
			t.Errorf("paths set -h lacks %q:\n%s", want, help)
		}
	}
}

func TestCmdPathsList_InvalidKeyHasAReason(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", PlaceholderSources: map[string][]string{"path:a|b": {"kb-a"}}},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() {
		if code := cmdPaths([]string{"list"}); code != 0 {
			t.Errorf("paths list = %d", code)
		}
	})
	if !strings.Contains(out, "UNRESOLVED: not a valid key") {
		t.Errorf("an invalid key must say so:\n%s", out)
	}
}

func TestCmdPathsList_InvalidKeyIsEscapedAndCountedApart(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	writeClientConfig(t, home, "")
	bad := "path:a\x1b[31m\nb|c"
	lf := provisioning.LockFile{Providers: map[string]provisioning.Lock{
		"claude": {Provider: "claude", PlaceholderSources: map[string][]string{bad: {"kb-a"}}},
	}}
	if err := provisioning.WriteLockFile(lockFilePath(home), lf); err != nil {
		t.Fatal(err)
	}
	out := withStdout(t, func() { cmdPaths([]string{"list"}) })
	if strings.ContainsRune(out, 0x1b) || strings.Count(out, "UNRESOLVED") != 1 || strings.Contains(out, "1 unresolved") || !strings.Contains(out, "rename each in the KB") {
		t.Errorf("output:\n%q", out)
	}
	var listed struct {
		Placeholders []placeholderRow `json:"placeholders"`
	}
	out = withStdout(t, func() { cmdPaths([]string{"list", "--json"}) })
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed.Placeholders) != 1 || !strings.HasPrefix(listed.Placeholders[0].Reason, "not a valid key") {
		t.Errorf("json: %v %s", err, out)
	}
}
