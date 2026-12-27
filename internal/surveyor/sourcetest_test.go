package surveyor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/surveyor/feed"
	"github.com/BeppeTemp/cartographer/internal/surveyor/recipe"
	"github.com/BeppeTemp/cartographer/internal/surveyor/system"
)

func execCfg(mode string, env map[string]string) Config {
	args := []string{execHelperFlag}
	if mode != "" {
		args = append(args, mode)
	}
	return Config{ExecRecipes: []recipe.ExecConfig{{
		Name: "my-feed", Command: os.Args[0], Args: args, Env: env, Timeout: 20 * time.Second,
		MaxOutput: 1 << 20, MaxContent: 1 << 10, Instructions: "An entry is a wiki page.",
	}}}
}

func TestSourceTestRecipeModeListsAndPassesTheCursorOn(t *testing.T) {
	cfg := execCfg("", nil)
	rep, err := SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "wiki:space/ops", Cursor: "c0", CursorSet: true})
	if err != nil || rep.Failure != nil {
		t.Fatalf("%v %+v", err, rep)
	}
	if len(rep.Entries) != 1 || rep.Entries[0].Key != "a.md" || rep.NextCursor != "c1" || rep.CursorIn != "c0" || rep.Shape != recipe.ShapeFeed || rep.SourceID != "" {
		t.Errorf("report = %+v", rep)
	}
	if !rep.PollDefaults || rep.MaxEntries != 200 {
		t.Errorf("poll defaults not reported: %+v", rep)
	}
}

func TestSourceTestPrintsTheSpecAndRunsTheFeedCheck(t *testing.T) {
	run := func(mode string, settings map[string]any) (*SourceTestReport, error) {
		cfg := execCfg(mode, nil)
		cfg.ExecRecipes[0].Settings = settings
		return SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x"})
	}
	good := map[string]any{"space": "ENG"}
	rep, err := run("v2", good)
	if err != nil || rep.Failure != nil || rep.Spec == nil || rep.Spec.Title != "Wiki" || rep.CheckLabel != "svc-reader — 12 spaces" || len(rep.Entries) != 1 {
		t.Fatalf("%v %+v", err, rep)
	}
	// The operator's settings are held to the spec here, and only here.
	for name, settings := range map[string]map[string]any{"unknown": {"space": "ENG", "extra": 1}, "wrong type": {"space": 3}, "required": nil} {
		if _, err := run("v2", settings); !IsSourceTestError(err) || !strings.Contains(err.Error(), "my-feed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A check that fails is the poll-class failure (1) with the check's own code, and nothing is listed.
	rep, err = run("v2-badcheck", good)
	if err != nil || rep.Failure == nil || rep.Failure.Code != recipe.CodeCheckFailed || rep.CheckRefused || len(rep.Entries) != 0 {
		t.Errorf("a failed feed check: %v %+v", err, rep)
	}
	// A verb the spec does not declare is not called.
	rep, err = run("v2-nocheck", good)
	if err != nil || rep.Failure != nil || rep.CheckLabel != "" || len(rep.Entries) != 1 {
		t.Errorf("an undeclared check: %v %+v", err, rep)
	}
	// A script with neither verb is listed as before.
	cfg := execCfg("", nil)
	rep, err = SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x"})
	if err != nil || rep.Failure != nil || rep.Spec != nil || rep.CheckLabel != "" {
		t.Errorf("a list-only script: %v %+v", err, rep)
	}
}

func TestSourceTestShowIsCappedAndMarked(t *testing.T) {
	cfg := execCfg("content", nil)
	rep, err := SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x", Show: "a.md"})
	if err != nil || rep.Show == nil || !rep.Show.Found || rep.Show.Content != "Inline page text." || rep.Show.Truncated {
		t.Fatalf("%v %+v", err, rep)
	}
	if rep.ContentBytes != len("Inline page text.") || rep.Tokens != 5 {
		t.Errorf("sizes: %+v", rep)
	}
	rep, _ = SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x", Show: "nope"})
	if rep.Show == nil || rep.Show.Found {
		t.Errorf("a key not in the listing must report not found: %+v", rep.Show)
	}
}

func TestSourceTestListFailureIsClass1WithThePollsCode(t *testing.T) {
	cfg := execCfg("fail", nil)
	rep, err := SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x"})
	if err != nil || rep.Failure == nil || rep.Failure.Code != codeListFailed || !strings.Contains(rep.Failure.Detail, "lister broke") {
		t.Fatalf("%v %+v", err, rep)
	}
}

func TestSourceTestStartErrors(t *testing.T) {
	cfg := execCfg("", map[string]string{"WIKI_TOKEN": "TEST_UNSET_WIKI_VAR"})
	_, err := SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "nope", Locator: "x"})
	if !IsSourceTestError(err) || !strings.Contains(err.Error(), "my-feed") || !strings.Contains(err.Error(), "git-docs") {
		t.Errorf("unknown recipe lists the known names: %v", err)
	}
	_, err = SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x"})
	if !IsSourceTestError(err) || !strings.Contains(err.Error(), "TEST_UNSET_WIKI_VAR") {
		t.Errorf("an unset variable is named: %v", err)
	}
	t.Setenv("TEST_UNSET_WIKI_VAR", "marker-secret-value")
	rep, err := SourceTest(context.Background(), &cfg, SourceTestInput{Recipe: "my-feed", Locator: "x"})
	if err != nil || fmt.Sprintf("%+v", rep) == "" || strings.Contains(fmt.Sprintf("%+v", rep), "marker-secret-value") {
		t.Errorf("the value must not reach the report: %v %+v", err, rep)
	}
}

// The dry run and the poll share feedPreconditions and listFeed: for each
// failure the poll would write, the dry run reports the same code and text.
func TestSourceTestReportsWhatThePollWouldWrite(t *testing.T) {
	for name, set := range map[string]map[string]any{
		"recipe unknown": {"recipe": "ghost"},
		"bad field":      {"feed_interval": "10m"},
		"host":           {"locator": "https://evil.example.org/x.git"},
		"clone fails":    {},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPollEnv(t, Config{})
			for k, v := range set {
				e.feed()[k] = v
			}
			if name == "clone fails" {
				e.cloneErr = fmt.Errorf("clone broke")
			}
			rep, err := SourceTest(context.Background(), &Config{GitAllowHosts: []string{"git.example.com"}},
				SourceTestInput{Source: "sources/feed", Tools: e.k, Clone: e.in.clone})
			if err != nil || rep.Failure == nil {
				t.Fatalf("%v %+v", err, rep)
			}
			if name == "recipe unknown" {
				// The poll leaves such a Source alone (#2722): nothing is written,
				// while the dry run still says recipe_unknown.
				if rep.Failure.Code != codeRecipeUnknown {
					t.Errorf("dry run said %+v", rep.Failure)
				}
				before := fmt.Sprint(e.feed())
				if it, res, err := e.poll(); err != nil || it != nil || res.Commits != 0 || fmt.Sprint(e.feed()) != before {
					t.Errorf("the poll touched the Source: %v %+v %v", it, res, err)
				}
				return
			}
			e.mustPoll()
			got, _ := e.feed()["feed_error"].(string)
			if !strings.HasPrefix(got, rep.Failure.Code+": ") || !strings.Contains(got, rep.Failure.Detail) {
				t.Errorf("poll wrote %q, dry run said %+v", got, rep.Failure)
			}
		})
	}
}

// A recipe this Surveyor does not know is not written by the poll (it is another
// perimeter's, #2722): the dry run is where the operator still sees recipe_unknown.
func TestSourceTestStillReportsAnUnknownRecipe(t *testing.T) {
	e := newPollEnv(t, Config{})
	delete(e.feed(), "recipe") // an agent-held feed has none: the dry run says so too
	rep, err := SourceTest(context.Background(), &Config{GitAllowHosts: []string{"git.example.com"}},
		SourceTestInput{Source: "sources/feed", Tools: e.k, Clone: e.in.clone})
	if err != nil || rep.Failure == nil || rep.Failure.Code != codeRecipeUnknown {
		t.Fatalf("%v %+v", err, rep)
	}
}

func TestSourceTestSourceModeListsLikeThePollAndWritesNothing(t *testing.T) {
	e := newPollEnv(t, Config{})
	vers := map[string]int{}
	for id, p := range e.k.pages {
		vers[id] = p.ver
	}
	rep, err := SourceTest(context.Background(), &Config{GitAllowHosts: []string{"git.example.com"}},
		SourceTestInput{Source: "sources/feed", Tools: e.k, Clone: e.in.clone})
	if err != nil || rep.Failure != nil {
		t.Fatalf("%v %+v", err, rep)
	}
	if len(rep.Entries) != 2 || rep.Entries[0].Key != "pg/a.md" || rep.SourceID != "sources/feed" {
		t.Errorf("entries = %+v", rep.Entries)
	}
	for tool := range e.k.calls {
		if !dryRunTools[tool] {
			t.Errorf("the dry run called %s", tool)
		}
	}
	for id, p := range e.k.pages {
		if vers[id] != p.ver || len(e.k.pages) != len(vers) {
			t.Errorf("%s changed", id)
		}
	}
	if len(rep.Warnings) != 1 || strings.Contains(strings.Join(rep.Warnings, ""), codeNoPlan) {
		t.Errorf("warnings = %v (the plan exists; only the poll-defaults one is expected)", rep.Warnings)
	}
	delete(e.k.pages, "ingest/plan")
	rep, _ = SourceTest(context.Background(), &Config{GitAllowHosts: []string{"git.example.com"}},
		SourceTestInput{Source: "sources/feed", Tools: e.k, Clone: e.in.clone})
	if !strings.Contains(strings.Join(rep.Warnings, "|"), codeNoPlan) {
		t.Errorf("no plan must warn: %v", rep.Warnings)
	}
}

func TestReadOnlyRefusesWrites(t *testing.T) {
	e := newPollEnv(t, Config{})
	ro := readOnly{e.k}
	for _, tool := range []string{"concept_patch", "source_register", "concept_batch", "asset_write", "log_append"} {
		if _, err := ro.CallTool(tool, map[string]any{}); err == nil {
			t.Errorf("%s reached the server", tool)
		}
	}
	if e.k.calls["concept_patch"] != 0 {
		t.Error("a refused call reached the KB")
	}
}

func TestSourceTestNeedsNoModelKeyAndNoTokenInRecipeMode(t *testing.T) {
	body := cfgGolden
	path := t.TempDir() + "/surveyor.yaml"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SURVEYOR_TOKEN", "")
	t.Setenv("CLOUD_API_KEY", "")
	if _, err := LoadConfig(path, cfgKinds()); err == nil {
		t.Fatal("the full load must still require the variables")
	}
	if _, err := LoadConfigScoped(path, cfgKinds(), EnvScope{}); err != nil {
		t.Errorf("no variable is required: %v", err)
	}
	if _, err := LoadConfigScoped(path, cfgKinds(), EnvScope{Token: true}); err == nil || !strings.Contains(err.Error(), "SURVEYOR_TOKEN") {
		t.Errorf("token scope names the token variable: %v", err)
	}
	bad := strings.Replace(body, "name: docs-night", "bogus_key: 1\nname: docs-night", 1)
	_ = os.WriteFile(path, []byte(bad), 0o600)
	if _, err := LoadConfigScoped(path, cfgKinds(), EnvScope{}); err == nil {
		t.Error("the structure is validated in full whatever the scope")
	}
}

// The lister reference must not rot against the code: its protocol facts, its
// config snippet and its skeleton are checked here.
func readRef(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../skillbundle/bundled/cartographer-kb-source-author/references/lister-protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func codeBlock(t *testing.T, text, lang string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "```"+lang+"\n")
	if !ok {
		t.Fatalf("no %s block", lang)
	}
	body, _, _ := strings.Cut(rest, "```")
	return body
}

func TestListerReferenceNamesTheProtocol(t *testing.T) {
	ref := readRef(t)
	for _, want := range []string{"`protocol`: `2`", `"list"`, `"spec"`, `"check"`, recipe.Added, recipe.Modified, "delete", "next_cursor", "read_only", "64"} {
		if !strings.Contains(ref, want) {
			t.Errorf("lister-protocol.md lacks %q", want)
		}
	}
}

func TestListerReferenceSnippetLoadsWithTheStructuralLoader(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "recipes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recipes", "wiki-changes.md"), []byte("An entry is a page."), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := "connectors:\n  docs-wiki:\n    transport: http\n    url: https://wiki.example.com/mcp\n    tools: [get_page]\n"
	path := filepath.Join(dir, "surveyor.yaml")
	if err := os.WriteFile(path, []byte(cfgGolden+conn+codeBlock(t, readRef(t), "yaml")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfigScoped(path, cfgKinds(), EnvScope{})
	if err != nil {
		t.Fatalf("the reference's snippet does not load: %v", err)
	}
	if len(cfg.ExecRecipes) != 1 || cfg.ExecRecipes[0].Name != "wiki-changes" {
		t.Errorf("recipes = %+v", cfg.ExecRecipes)
	}
}

func TestListerReferenceSkeletonProducesWhatTheRunnerAccepts(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not on PATH")
	}
	// On Windows, LookPath can find the Microsoft Store alias, which exits 9009
	// without a Python: only an interpreter that runs counts.
	if err := exec.Command(py, "-c", "").Run(); err != nil {
		t.Skipf("python3 on PATH does not run: %v", err)
	}
	src := codeBlock(t, readRef(t), "python")
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "lister.py")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg := func(script string, shape string) recipe.ExecConfig {
		return recipe.ExecConfig{Name: "x", Shape: shape, Command: py, Args: []string{script}, Timeout: 20 * time.Second, MaxOutput: 1 << 20, MaxContent: 1 << 10}
	}
	// list verb (feed)
	fr := recipe.NewExec(cfg(write(src), ""))
	l, err := fr.List(context.Background(), recipe.Request{ID: "s", MaxEntries: 5})
	if err != nil || len(l.Entries) != 0 || l.NextCursor != "" {
		t.Errorf("listing = %+v, %v", l, err)
	}
	// spec and check (feed): the skeleton describes itself and passes its check.
	sp, err := fr.(recipe.Specer).Spec(context.Background())
	if err != nil || !sp.Declares(recipe.VerbList) || !sp.Declares(recipe.VerbCheck) {
		t.Errorf("the skeleton's spec: %+v, %v", sp, err)
	}
	if _, err := fr.(recipe.Checker).Check(context.Background(), recipe.Request{ID: "s"}); err != nil {
		t.Errorf("the skeleton's feed check: %v", err)
	}
	// check (system): the skeleton answers it, refusing until the author replaces the check.
	sr := recipe.NewExec(cfg(write(src), recipe.ShapeSystem)).(recipe.SystemRecipe)
	_, err = sr.Check(context.Background(), recipe.Request{ID: "s"})
	var re *recipe.Error
	if !errors.As(err, &re) || re.Code != recipe.CodeIdentityNotReadOnly || !strings.Contains(re.Detail, "replace with a real check") {
		t.Errorf("the skeleton must answer a system check with a clean refusal, got %v", err)
	}
	ok := strings.Replace(src, `"read_only": False`, `"read_only": True`, 1)
	if ok == src {
		t.Fatal("the skeleton's check answer changed shape")
	}
	sr = recipe.NewExec(cfg(write(ok), recipe.ShapeSystem)).(recipe.SystemRecipe)
	if _, err := sr.Check(context.Background(), recipe.Request{ID: "s"}); err != nil {
		t.Errorf("a skeleton whose check says read_only: %v", err)
	}
}

func TestSourceTestWarnsOnASkippedSystemSource(t *testing.T) {
	s := newSysEnv(t)
	s.list("namespace/team-a", "v1")
	s.feed()["ingest_status"] = "skipped"
	rep := sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k})
	if rep.Failure != nil || !strings.Contains(strings.Join(rep.Warnings, "|"), "ingest_status is skipped") {
		t.Errorf("%+v", rep)
	}
}

func sysTest(t *testing.T, s *sysEnv, in SourceTestInput) *SourceTestReport {
	t.Helper()
	cfg := s.cfg()
	rep, err := SourceTest(context.Background(), &cfg, in)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestSourceTestSystemRecipeChecksListsAndHasNoState(t *testing.T) {
	s := newSysEnv(t)
	s.list("namespace/team-a", "deployment api image:v1\n"+snapCanary, "namespace/team-b", "deployment web image:v1")
	rep := sysTest(t, s, SourceTestInput{Recipe: "k8s", Locator: "kubernetes://dev-cluster"})
	if rep.Failure != nil || rep.Shape != recipe.ShapeSystem || rep.Identity != "dev-viewer" || rep.StateStatus != "no stored state" {
		t.Fatalf("%+v", rep)
	}
	if len(rep.Entries) != 2 || rep.Counts["added"] != 2 || rep.Counts["unchanged"] != 0 || rep.NextCursor == "" {
		t.Errorf("%+v", rep)
	}
	// Revisions are the surveyor's, not the lister's.
	if rep.Entries[0].Key != "namespace/team-a" || rep.Entries[0].Revision != system.Revision("deployment api image:v1\n"+snapCanary) {
		t.Errorf("entry = %+v", rep.Entries[0])
	}
	if s.verbs() != "spec,check,list" {
		t.Errorf("verbs = %s: the spec is asked once and the check must precede the listing", s.verbs())
	}
	if strings.Contains(fmt.Sprintf("%+v", rep), snapCanary) {
		t.Error("the snapshot reached the report without --show")
	}
	rep = sysTest(t, s, SourceTestInput{Recipe: "k8s", Locator: "x", Show: "namespace/team-b", Cursor: "ignored", CursorSet: true})
	if rep.Show == nil || !rep.Show.Found || !strings.Contains(rep.Show.Content, "## Observed") || !strings.Contains(rep.Show.Content, "First observation.") {
		t.Errorf("show = %+v", rep.Show)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "|"), "--cursor is ignored") {
		t.Errorf("warnings = %v", rep.Warnings)
	}
}

// The state is read with Load only and the dry run writes nothing: after a real
// poll stored the state, a dry run diffs against it and leaves every page, asset
// and tool-call counter of the write tools as it was.
func TestSourceTestSystemSourceModeDiffsAgainstTheStoredStateAndWritesNothing(t *testing.T) {
	s := newSysEnv(t)
	s.list("namespace/team-a", "v1 a", "namespace/team-b", "v1 b", "namespace/team-c", "v1 c")
	s.mustPoll()
	state, vers, calls := s.stateFile(), map[string]int{}, map[string]int{}
	for id, p := range s.k.pages {
		vers[id] = p.ver
	}
	for k, v := range s.k.calls {
		calls[k] = v
	}
	s.list("namespace/team-a", "v1 a", "namespace/team-b", "v2 b", "namespace/team-d", "v1 d") // c removed, b modified, d added
	rep := sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k})
	if rep.Failure != nil || rep.StateStatus != "trusted, 3 groups" {
		t.Fatalf("%+v", rep)
	}
	if rep.Counts["added"] != 1 || rep.Counts["modified"] != 1 || rep.Counts["removed"] != 1 || rep.Counts["unchanged"] != 1 {
		t.Errorf("counts = %v", rep.Counts)
	}
	var kinds []string
	for _, e := range rep.Entries {
		kinds = append(kinds, e.Change+":"+e.Key)
	}
	if got := strings.Join(kinds, ","); got != "modified:namespace/team-b,removed:namespace/team-c,added:namespace/team-d" {
		t.Errorf("entries (key order) = %s", got)
	}
	rep = sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k, Show: "namespace/team-b"})
	if !strings.Contains(rep.Show.Content, "v2 b") {
		t.Errorf("show = %q", rep.Show.Content)
	}
	if s.stateFile() != state || len(s.k.pages) != len(vers) {
		t.Error("the state asset or the page set changed")
	}
	for id, p := range s.k.pages {
		if vers[id] != p.ver {
			t.Errorf("%s was written", id)
		}
	}
	for tool, n := range s.k.calls {
		if n != calls[tool] && !dryRunTools[tool] {
			t.Errorf("the dry run called %s", tool)
		}
	}
}

func TestSourceTestSystemUntrustedStateAndEmptyListing(t *testing.T) {
	s := newSysEnv(t)
	s.list("namespace/team-a", "v1 a")
	s.mustPoll()
	s.feed()["feed_cursor"] = "not-the-digest"
	rep := sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k})
	if rep.Failure != nil || !strings.HasPrefix(rep.StateStatus, "untrusted (the state file does not match feed_cursor)") || rep.Counts["added"] != 1 {
		t.Errorf("%+v", rep)
	}
	s.feed()["feed_cursor"] = sha(s.stateFile())
	s.list()
	rep = sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k})
	if rep.Failure == nil || rep.Failure.Code != codeEmptyListing || rep.CheckRefused {
		t.Errorf("%+v", rep)
	}
}

func TestSourceTestSystemRefusedCheckListsNothing(t *testing.T) {
	for name, tc := range map[string]struct{ answer, code string }{
		"not read only": {`{"check":{"ok":true,"read_only":false,"identity":"cluster-admin","detail":"can delete"}}`, recipe.CodeIdentityNotReadOnly},
		"no read_only":  {`{"check":{"ok":true}}`, recipe.CodeIdentityNotReadOnly},
		"not ok":        {`{"check":{"ok":false,"detail":"no route"}}`, recipe.CodeCheckFailed},
		"malformed":     {`not json`, recipe.CodeCheckFailed},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSysEnv(t)
			s.list("namespace/team-a", "v1")
			s.check(tc.answer)
			rep := sysTest(t, s, SourceTestInput{Recipe: "k8s", Locator: "x"})
			if !rep.CheckRefused || rep.Failure == nil || rep.Failure.Code != tc.code || len(rep.Entries) != 0 {
				t.Errorf("%+v", rep)
			}
			if s.verbs() != "spec,check" {
				t.Errorf("verbs = %s: nothing may be listed after a refusal", s.verbs())
			}
		})
	}
	s := newSysEnv(t)
	if err := os.Remove(filepath.Join(s.dir, "check.json")); err != nil {
		t.Fatal(err)
	}
	rep := sysTest(t, s, SourceTestInput{Recipe: "k8s", Locator: "x"})
	if !rep.CheckRefused || s.verbs() != "spec,check" {
		t.Errorf("a check that crashes is a refusal: %+v (%s)", rep, s.verbs())
	}
}

// A recipe whose shape differs from the Source's is refused in both directions,
// with the poll's own text (the poll decides by the recipe's shape).
func TestSourceTestShapeMismatchReportsWhatThePollWrites(t *testing.T) {
	for name, tc := range map[string]struct{ shape, recipe string }{
		"system source, feed recipe": {"system", "my-feed"},
		"feed source, system recipe": {"feed", "k8s"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSysEnv(t)
			s.list("namespace/team-a", "v1")
			s.feed()["source_shape"], s.feed()["recipe"] = tc.shape, tc.recipe
			rep := sysTest(t, s, SourceTestInput{Source: "sources/feed", Tools: s.k})
			if rep.Failure == nil || rep.Failure.Code != codeRecipeShape || rep.CheckRefused {
				t.Fatalf("%+v", rep)
			}
			s.mustPoll()
			got, _ := s.feed()["feed_error"].(string)
			if got != codeRecipeShape+": "+rep.Failure.Detail {
				t.Errorf("poll wrote %q, dry run said %+v", got, rep.Failure)
			}
			if s.verbs() != "" {
				t.Errorf("the script ran (%s) despite the mismatch", s.verbs())
			}
		})
	}
}

// deadlineRecipe records how long the dry run gives its spec and its check.
type deadlineRecipe struct {
	recipe.Recipe
	left map[string]time.Duration
}

func (deadlineRecipe) Timeout() time.Duration { return 30 * time.Minute }

func (r deadlineRecipe) Spec(ctx context.Context) (recipe.Spec, error) {
	d, _ := ctx.Deadline()
	r.left["spec"] = time.Until(d)
	return recipe.Spec{}, recipe.ErrUnsupported
}

func (r deadlineRecipe) Check(ctx context.Context, _ recipe.Request) (recipe.Verified, error) {
	d, _ := ctx.Deadline()
	r.left["check"] = time.Until(d)
	return recipe.Verified{}, recipe.ErrUnsupported
}

func TestSourceTestSpecAndCheckWaitAsLongAsTheRecipe(t *testing.T) {
	rec := deadlineRecipe{left: map[string]time.Duration{}}
	if err := (&SourceTestReport{}).describe(context.Background(), rec, feed.Feed{}, &Config{}, false); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"spec", "check"} {
		if rec.left[verb] <= 30*time.Minute {
			t.Errorf("%s: %s", verb, rec.left[verb])
		}
	}
}
