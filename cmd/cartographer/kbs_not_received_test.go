package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// AC-second-kb-and-join-1 and AC-second-kb-and-join-2: a KB mounted after the
// agents were bound by name is named by the first sync and by every status.
func TestSyncNamesAKBNoAgentReceives(t *testing.T) {
	srv := newFollowServer(t, "one")
	dir := followHome(t, srv, "one", "one")
	if _, _, err := followSync(t, dir, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	srv.set(func(f *followServer) { f.kbs = []string{"one", "two"} })

	const line = "mounted, and no agent on this machine receives it: two — bind with `cartographer client bind claude two`, then `cartographer sync`"
	for _, step := range []struct {
		dryRun bool
		want   string
		count  int
	}{
		{true, "[dry-run] " + line, 1},
		{false, line, 1},
		{false, line, 0},
	} {
		out, _, err := followSync(t, dir, syncOptions{DryRun: step.dryRun})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(out, step.want); got != step.count {
			t.Errorf("dry run %v: line printed %d times, want %d:\n%s", step.dryRun, got, step.count, out)
		}
	}

	var code int
	text := withStdout(t, func() { code = cmdStatus(nil) })
	if code != 0 || strings.Count(text, line) != 1 {
		t.Errorf("status = %d, want 0 and the line once:\n%s", code, text)
	}
	var got struct {
		State string   `json:"state"`
		KBs   []string `json:"kbs_not_received"`
	}
	raw := withStdout(t, func() { code = cmdStatus([]string{"--output", "json"}) })
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if code != 0 || got.State != "in_sync" || !slices.Equal(got.KBs, []string{"two"}) {
		t.Errorf("status --output json = %d, state %q, kbs_not_received %v", code, got.State, got.KBs)
	}
}

// AC-second-kb-and-join-1: the session-start hook runs `sync --client` with its
// output discarded; the first full sync after it still names the KB, once.
func TestSyncNamesAKBNoAgentReceivesAfterAClientRun(t *testing.T) {
	srv := newFollowServer(t, "one")
	dir := followHome(t, srv, "one", "one")
	srv.set(func(f *followServer) { f.kbs = []string{"one", "two"} })
	for i, step := range []struct {
		opts  syncOptions
		count int
	}{
		{syncOptions{Clients: []string{"claude"}}, 0},
		{syncOptions{Clients: []string{"claude"}}, 0},
		{syncOptions{}, 1},
		{syncOptions{}, 0},
	} {
		out, _, err := followSync(t, dir, step.opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(out, "no agent on this machine receives it: two"); got != step.count {
			t.Errorf("run %d: line printed %d times, want %d:\n%s", i, got, step.count, out)
		}
	}
}

// AC-second-kb-and-join-1: the sync timer runs a full sync nobody reads: its
// log names the KB once, and the first sync somebody reads still does.
func TestSyncNamesAKBNoAgentReceivesAfterAnUnattendedRun(t *testing.T) {
	srv := newFollowServer(t, "one")
	dir := followHome(t, srv, "one", "one")
	srv.set(func(f *followServer) { f.kbs = []string{"one", "two"} })
	for i, step := range []struct {
		unattended bool
		count      int
	}{{true, 1}, {true, 0}, {false, 1}, {false, 0}, {true, 0}} {
		out, _, err := followSync(t, dir, syncOptions{Unattended: step.unattended})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(out, "no agent on this machine receives it: two"); got != step.count {
			t.Errorf("run %d: line printed %d times, want %d:\n%s", i, got, step.count, out)
		}
	}
}

// AC-second-kb-and-join-1: a recorded KB that the server cannot mount for a
// while is still named by the first full sync that finds it mounted again.
func TestSyncNamesARecordedKBAfterItWasUnmounted(t *testing.T) {
	srv := newFollowServer(t, "one")
	dir := followHome(t, srv, "one", "one")
	srv.set(func(f *followServer) { f.kbs = []string{"one", "two"} })
	if _, _, err := followSync(t, dir, syncOptions{Clients: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	srv.set(func(f *followServer) { f.kbs, f.skipped = []string{"one"}, []string{"two"} })
	for i, step := range []struct {
		opts  syncOptions
		count int
	}{
		{syncOptions{}, 0},
		{syncOptions{Unattended: true}, 0},
		{syncOptions{Clients: []string{"claude"}}, 0},
		{syncOptions{}, 0},
		{syncOptions{}, 1},
		{syncOptions{}, 0},
	} {
		if i == 4 {
			srv.set(func(f *followServer) { f.kbs, f.skipped = []string{"one", "two"}, nil })
		}
		out, _, err := followSync(t, dir, step.opts)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(out, "no agent on this machine receives it: two"); got != step.count {
			t.Errorf("run %d: line printed %d times, want %d:\n%s", i, got, step.count, out)
		}
	}
}

func TestUnattendedSync(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "sync.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	for name, tc := range map[string]struct{ got, want bool }{
		"pipe":        {unattendedSync("", 0, w), false},
		"file":        {unattendedSync("", 0, file), true},
		"null device": {unattendedSync("", 0, null), true},
		"--log-file":  {unattendedSync("sync.log", 0, w), true},
		"hook's gate": {unattendedSync("", time.Minute, w), true},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: unattendedSync = %v, want %v", name, tc.got, tc.want)
		}
	}
}

func TestSyncClientRunDoesNotNameOtherKBs(t *testing.T) {
	srv := newFollowServer(t, "one", "two")
	dir := followHome(t, srv, "one", "one")
	out, _, err := followSync(t, dir, syncOptions{Clients: []string{"claude"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "no agent on this machine receives") {
		t.Errorf("--client run names a KB:\n%s", out)
	}
}

// AC-second-kb-and-join-3: every way in counts, and a follower gets everything.
func TestKBsNotReceived_EveryWayIn(t *testing.T) {
	cfg := func(yaml func(c *clientconfig.Config) error) *clientconfig.Config {
		c := &clientconfig.Config{Agents: []string{"claude"}, KnownKBs: []string{"kb-a", "kb-b"}}
		if err := yaml(c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	folder := t.TempDir()
	bindA := func(c *clientconfig.Config) error { return c.Bind("claude", "kb-a") }
	workspace := func(kbs []string, o clientconfig.BindOptions) func(*clientconfig.Config) error {
		return func(c *clientconfig.Config) error {
			if err := bindA(c); err != nil {
				return err
			}
			return c.BindWorkspaceWith("claude", folder, kbs, o)
		}
	}
	flagged := func(o clientconfig.KBOption) func(*clientconfig.Config) error {
		return func(c *clientconfig.Config) error {
			c.KBOptions = map[string]clientconfig.KBOption{"kb-b": o}
			// The flags reach a provider in workspace scope only.
			if err := c.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
				return err
			}
			return workspace([]string{"kb-a"}, clientconfig.BindOptions{})(c)
		}
	}
	lineage := cfg(bindA)
	lineage.SetDerived(clientconfig.DerivedState{Lineage: map[string]clientconfig.DerivedLineage{"kb-a": {Closure: []string{"kb-b"}}}})
	subtree := cfg(workspace([]string{"kb-a"}, clientconfig.BindOptions{Subtree: true}))
	subtree.SetDerived(clientconfig.DerivedState{Subtree: map[string][]string{"kb-a": {"kb-b"}}})

	for name, c := range map[string]*clientconfig.Config{
		"lineage":     lineage,
		"workspace":   cfg(workspace([]string{"kb-b"}, clientconfig.BindOptions{})),
		"subtree":     subtree,
		"transversal": cfg(flagged(clientconfig.KBOption{Transversal: true})),
		"trade":       cfg(flagged(clientconfig.KBOption{Trade: true})),
		"kbs all":     cfg(func(c *clientconfig.Config) error { return c.BindAll("claude") }),
		"no binding":  cfg(func(*clientconfig.Config) error { return nil }),
		"no provider": {KnownKBs: []string{"kb-a", "kb-b"}},
	} {
		if got := kbsNotReceived(c, []string{"kb-b"}); len(got) != 0 {
			t.Errorf("%s: kbsNotReceived = %v, want none", name, got)
		}
	}
	if got := kbsNotReceived(cfg(bindA), []string{"kb-c", "kb-b", "kb-a"}); !slices.Equal(got, []string{"kb-b", "kb-c"}) {
		t.Errorf("bound by name: kbsNotReceived = %v, want [kb-b kb-c]", got)
	}
}

func TestNotReceivedLine(t *testing.T) {
	cfg := &clientconfig.Config{Agents: []string{"codex", "claude"}}
	want := "mounted, and no agent on this machine receives it: kb-b — bind with `cartographer client bind claude kb-b` (the same for codex), then `cartographer sync`"
	if got := notReceivedLine(cfg, []string{"kb-b"}); got != want {
		t.Errorf("two providers:\n%s\nwant\n%s", got, want)
	}
	seven := notReceivedLine(cfg, []string{"a", "b", "c", "d", "e", "f", "g"})
	if !strings.Contains(seven, ": a, b, c, d, e and 2 more — ") || !strings.Contains(seven, "client bind claude a,b,c,d,e`") {
		t.Errorf("seven KBs: %s", seven)
	}
	for _, bad := range []string{"kb;rm", "kb\x1b[2J"} {
		got := notReceivedLine(cfg, []string{bad})
		if strings.Contains(got, "bind with") || strings.Contains(got, "\x1b") {
			t.Errorf("unsafe name %q: %q", bad, got)
		}
	}
	scoped := &clientconfig.Config{Agents: []string{"claude"}}
	if err := scoped.SetWorkspaceScope("claude", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := scoped.BindWorkspace("claude", t.TempDir(), []string{"kb-a"}); err != nil {
		t.Fatal(err)
	}
	if got := notReceivedLine(scoped, []string{"kb-b"}); !strings.Contains(got, "cartographer workspace bind claude <folder> --kb kb-b`") {
		t.Errorf("workspace scope: %s", got)
	}
	if got := notReceivedLine(scoped, []string{"kb-b"}); !strings.Contains(got, "replaces the folder's binding") {
		t.Errorf("workspace scope: no warning about the replaced binding: %s", got)
	}

	// Mixed scopes: the other agent is not told to run the first one's command.
	mixed := &clientconfig.Config{Agents: []string{"claude", "codex", "kiro"}}
	if err := mixed.SetWorkspaceScope("kiro", clientconfig.ScopeWorkspace); err != nil {
		t.Fatal(err)
	}
	if got := notReceivedLine(mixed, []string{"kb-b"}); !strings.Contains(got, "(the same for codex) (for kiro use `cartographer workspace bind kiro <folder> --kb kb-b`; it replaces") {
		t.Errorf("mixed scopes: %s", got)
	}

	// An agent with other lineage options gets its own command, never "the same".
	for _, tc := range []struct{ noLineage, want string }{
		{"claude", "client bind claude kb-b --no-lineage` (for codex use `cartographer client bind codex kb-b`), then"},
		{"codex", "client bind claude kb-b` (for codex use `cartographer client bind codex kb-b --no-lineage`), then"},
	} {
		c := &clientconfig.Config{Agents: []string{"claude", "codex"}}
		for _, p := range c.Agents {
			if err := c.Bind(p, "kb-a"); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.SetProviderLineage(tc.noLineage, true, nil); err != nil {
			t.Fatal(err)
		}
		if got := notReceivedLine(c, []string{"kb-b"}); !strings.Contains(got, tc.want) {
			t.Errorf("%s without lineage: %s, want %s", tc.noLineage, got, tc.want)
		}
	}

	// `client bind` replaces the lineage opt-outs, so the command repeats them.
	for _, tc := range []struct {
		noLineage bool
		exclude   []string
		want      string
	}{
		{true, nil, "client bind claude kb-b --no-lineage`"},
		{false, []string{"core", "kb-b", "gone"}, "client bind claude kb-b --exclude core`"},
	} {
		c := &clientconfig.Config{Agents: []string{"claude"}, KnownKBs: []string{"kb-a", "kb-b", "core"}}
		if err := c.Bind("claude", "kb-a"); err != nil {
			t.Fatal(err)
		}
		if err := c.SetProviderLineage("claude", tc.noLineage, tc.exclude); err != nil {
			t.Fatal(err)
		}
		if got := notReceivedLine(c, []string{"kb-b"}); !strings.Contains(got, tc.want) {
			t.Errorf("lineage flags: %s, want %s", got, tc.want)
		}
	}
}
