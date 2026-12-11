package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// consentCfg is a claude workspace-scope configuration whose derivation found
// the given bindings (what the KBs' paths.yaml declare) and which has not
// accepted any.
func consentCfg(lineage map[string][]string, bindings ...clientconfig.DerivedBinding) *clientconfig.Config {
	cfg := workspaceScoped("claude", "kb-a", "kb-b", "core-kb")
	st := clientconfig.DerivedState{Bindings: map[string][]clientconfig.DerivedBinding{"claude": bindings}, Lineage: map[string]clientconfig.DerivedLineage{}}
	for k, c := range lineage {
		st.Lineage[k] = clientconfig.DerivedLineage{Closure: c}
	}
	cfg.SetDerived(st)
	return cfg
}

func derivedAt(path, remote string, kbs ...string) clientconfig.DerivedBinding {
	return clientconfig.DerivedBinding{Path: path, Remote: remote, KBs: kbs}
}

func workspaceProjectionPaths(t *testing.T, cfg *clientconfig.Config) []string {
	t.Helper()
	ps, err := projectionsFor(cfg, "claude", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range ps {
		if p.Workspace != "" {
			out = append(out, p.Workspace)
		}
	}
	return out
}

// A derived repository gets no projection (so, on a first sync and on the
// automatic session-start sync alike, nothing is written there) until it is
// accepted, and is listed as pending with the command that accepts it.
func TestDerivedBindingIsPendingUntilAccepted(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := consentCfg(nil, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))

	if got := workspaceProjectionPaths(t, cfg); len(got) != 0 {
		t.Fatalf("a pending derived repository is projected into: %v", got)
	}
	if n := len(cfg.WorkspaceBindings("claude")); n != 0 {
		t.Fatalf("a pending derived binding is effective: %d", n)
	}
	pend := cfg.PendingDerived()
	if len(pend) != 1 || pend[0].Path != repo || !pend[0].Held() {
		t.Fatalf("pending = %+v", pend)
	}
	if got := strings.Join(pendingDerivedLines(pend[0]), "\n"); !strings.Contains(got, "kb-a") || !strings.Contains(got, "cartographer workspace accept '"+repo+"'") {
		t.Errorf("notice lacks the KB or the accept command:\n%s", got)
	}

	cfg.AcceptAllPending()
	if got := workspaceProjectionPaths(t, cfg); len(got) != 1 || got[0] != repo {
		t.Fatalf("an accepted repository is not projected into: %v", got)
	}
	if len(cfg.PendingDerived()) != 0 {
		t.Errorf("still pending after accept: %+v", cfg.PendingDerived())
	}
}

// The dependencies of a KB ride on its binding only once the binding is
// accepted, and the pending notice names them.
func TestLineageWidensOnlyAnAcceptedBinding(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := consentCfg(map[string][]string{"kb-a": {"core-kb"}}, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))
	pend := cfg.PendingDerived()
	if len(pend) != 1 || strings.Join(pend[0].Lineage, ",") != "core-kb" {
		t.Fatalf("the pending binding must name the lineage KBs: %+v", pend)
	}
	for _, w := range cfg.WorkspaceBindings("claude") {
		t.Errorf("pending binding carries KBs %v", w.KBs)
	}
	cfg.AcceptAllPending()
	ws := cfg.WorkspaceBindings("claude")
	if len(ws) != 1 || strings.Join(ws[0].KBs, ",") != "kb-a,core-kb" {
		t.Fatalf("accepted binding = %+v, want kb-a with core-kb by lineage", ws)
	}
}

// A consent is exact: another remote, another path or another KB is pending
// again; a second KB declaring an accepted clone is pending alone, without its
// lineage, while the accepted KB keeps applying.
func TestConsentNoLongerMatches(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	moved := cloneOf(t, "example.com/owner/worked-on")
	cfg := consentCfg(nil, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))
	cfg.AcceptAllPending()

	for name, b := range map[string]clientconfig.DerivedBinding{
		"remote changed": derivedAt(repo, "example.com/owner/another", "kb-a"),
		"path moved":     derivedAt(moved, "example.com/owner/worked-on", "kb-a"),
		"KB changed":     derivedAt(repo, "example.com/owner/worked-on", "kb-b"),
	} {
		st := cfg.Derived()
		st.Bindings = map[string][]clientconfig.DerivedBinding{"claude": {b}}
		cfg.SetDerived(st)
		if got := workspaceProjectionPaths(t, cfg); len(got) != 0 {
			t.Errorf("%s: projected into %v with no matching consent", name, got)
		}
		if len(cfg.PendingDerived()) != 1 {
			t.Errorf("%s: not pending: %+v", name, cfg.PendingDerived())
		}
	}

	cfg = consentCfg(map[string][]string{"kb-b": {"core-kb"}}, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))
	cfg.AcceptAllPending()
	st := cfg.Derived()
	st.Bindings = map[string][]clientconfig.DerivedBinding{"claude": {derivedAt(repo, "example.com/owner/worked-on", "kb-a", "kb-b")}}
	cfg.SetDerived(st)
	ws := cfg.WorkspaceBindings("claude")
	if len(ws) != 1 || strings.Join(ws[0].KBs, ",") != "kb-a" {
		t.Fatalf("a second declaring KB rode on the accepted one: %+v", ws)
	}
	pend := cfg.PendingDerived()
	if len(pend) != 1 || strings.Join(pend[0].KBs, ",") != "kb-b" || pend[0].Held() || strings.Join(pend[0].Lineage, ",") != "core-kb" {
		t.Errorf("pending = %+v", pend)
	}
}

// An explicit binding on the path needs no consent and wins.
func TestExplicitBindingNeedsNoConsentAndWins(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := consentCfg(nil, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))
	if err := cfg.BindWorkspace("claude", repo, []string{"kb-b"}); err != nil {
		t.Fatal(err)
	}
	if len(cfg.PendingDerived()) != 0 {
		t.Errorf("a path an explicit binding covers is listed pending: %+v", cfg.PendingDerived())
	}
	ws := cfg.WorkspaceBindings("claude")
	if len(ws) != 1 || ws[0].Derived || strings.Join(ws[0].KBs, ",") != "kb-b" {
		t.Errorf("bindings = %+v", ws)
	}
}

// The announcement is made once per pending KB, a dry run shows all of them and
// the pending repository is never reported as bound.
func TestPendingIsAnnouncedOnceAndDryRunShowsAll(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	cfg := consentCfg(nil, derivedAt(repo, "example.com/owner/worked-on", "kb-a"))
	pend := cfg.PendingDerived()
	seen := []clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: "example.com/owner/worked-on"}}

	var out bytes.Buffer
	printWidenedBindings(&out, widening{Pending: pend}, false)
	if !strings.Contains(out.String(), "pending: "+repo) {
		t.Errorf("first sync said nothing:\n%s", out.String())
	}
	out.Reset()
	printWidenedBindings(&out, widening{Pending: pend, Announced: seen}, false)
	if out.Len() != 0 {
		t.Errorf("an announced binding was repeated:\n%s", out.String())
	}
	out.Reset()
	printWidenedBindings(&out, widening{Pending: pend, Announced: seen}, true)
	if !strings.Contains(out.String(), "[dry-run] pending: "+repo) {
		t.Errorf("dry run hid the pending binding:\n%s", out.String())
	}
	if snap := bindingSnapshot(cfg, []string{"claude"}); len(snap) != 0 {
		t.Errorf("a pending binding is counted as bound: %+v", snap)
	}
}

// accept and reject: the consent is stored client side, exact on the declared
// remote, never auto-granted, and a path that is not pending is refused.
func TestWorkspaceAcceptAndReject(t *testing.T) {
	home, _ := trustHome(t)
	repo := cloneOf(t, "example.com/owner/worked-on")
	other := cloneOf(t, "example.com/owner/other")
	cfg := consentCfg(map[string][]string{"kb-a": {"core-kb"}}, derivedAt(repo, "example.com/owner/worked-on", "kb-a"), derivedAt(other, "example.com/owner/other", "kb-b"))
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	st := cfg.Derived()
	st.Announced = []clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: "example.com/owner/worked-on", Lineage: "core-kb"}, {KB: "kb-b", Path: other, Remote: "example.com/owner/other"}}
	if err := clientconfig.SaveDerived(home, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := clientconfig.Load(home); len(got.Consent()) != 0 {
		t.Fatalf("consent exists before any accept: %+v", got.Consent())
	}
	var code int
	out := withStdout(t, func() { code = cmdWorkspaceAccept([]string{repo}) })
	if code != 0 || !strings.Contains(out, "core-kb") {
		t.Fatalf("accept = %d\n%s", code, out)
	}
	got, _ := clientconfig.Load(home)
	if c := got.Consent(); len(c) != 1 || c[0].KB != "kb-a" || c[0].Path != repo || c[0].Remote != "example.com/owner/worked-on" {
		t.Fatalf("consent = %+v, want only kb-a at the accepted path", c)
	}
	if p := got.PendingDerived(); len(p) != 1 || p[0].Path != other {
		t.Errorf("the other repository must stay pending: %+v", p)
	}
	if code := cmdWorkspaceAccept([]string{t.TempDir()}); code != 2 {
		t.Errorf("accepting a path that is not pending = %d, want 2", code)
	}
	var noArg int
	errOut := withStderr(t, func() { noArg = cmdWorkspaceAccept(nil) })
	if noArg != 2 {
		t.Errorf("accept with nothing = %d, want 2", noArg)
	}
	if !strings.Contains(errOut, "workspace accept <path>") || strings.Contains(errOut, "workspace bind") {
		t.Errorf("accept with nothing prints:\n%s\nwant its own usage, not bind's", errOut)
	}

	withStdout(t, func() { code = cmdWorkspaceAccept([]string{"--all-pending"}) })
	got, _ = clientconfig.Load(home)
	if code != 0 || len(got.Consent()) != 2 || len(got.PendingDerived()) != 0 {
		t.Errorf("--all-pending: code %d consent %+v", code, got.Consent())
	}

	withStdout(t, func() { code = cmdWorkspaceReject([]string{repo}) })
	got, _ = clientconfig.Load(home)
	if code != 0 || len(got.Consent()) != 1 || len(got.PendingDerived()) != 1 {
		t.Errorf("reject: code %d consent %+v", code, got.Consent())
	}
}

// A consent file written for another configuration directory, or edited to
// hold a relative path or no remote, accepts nothing.
func TestConsentFileFailsClosed(t *testing.T) {
	home, _ := trustHome(t)
	repo := cloneOf(t, "example.com/owner/worked-on")
	if err := clientconfig.SaveConsent("/another/dir", []clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: "example.com/owner/worked-on"}}); err != nil {
		t.Fatal(err)
	}
	if got := clientconfig.LoadConsent(home); len(got) != 0 {
		t.Errorf("a foreign consent file was read: %+v", got)
	}
	if err := clientconfig.SaveConsent(home, []clientconfig.DerivedConsent{{KB: "kb-a", Path: "rel", Remote: "r"}, {KB: "kb-a", Path: repo}}); err != nil {
		t.Fatal(err)
	}
	if got := clientconfig.LoadConsent(home); len(got) != 0 {
		t.Errorf("a malformed consent was read: %+v", got)
	}
}

// Sync never deletes what it projected into a path that went pending: the lock
// entry and the files stay, and status does not list a prune.
func TestPendingPathIsNeitherPrunedNorUpdated(t *testing.T) {
	var out, errb bytes.Buffer
	st := syncStreams{Out: &out, Err: &errb}
	ws := t.TempDir()
	lf, key := copilotWorkspaceSync(t, ws)
	agent := filepath.Join(ws, ".github", "agents", "reviewer.agent.md")
	if _, err := os.Stat(agent); err != nil {
		matches, _ := filepath.Glob(filepath.Join(ws, ".github", "*", "*"))
		if len(matches) == 0 {
			t.Fatal("setup: nothing projected")
		}
		agent = matches[0]
	}

	held := map[string]bool{ws: true}
	if pr := pendingPrunes(*lf, key.Provider, otherWorkspace(), t.TempDir(), held); len(pr) != 0 {
		t.Errorf("status lists a prune for a held path: %+v", pr)
	}
	pruned, err := pruneOrphanProjections(st, lf, otherWorkspace(), nil, t.TempDir(), nil, held)
	if err != nil || len(pruned) != 0 {
		t.Fatalf("pruned %v, %v", pruned, err)
	}
	if _, err := os.Stat(agent); err != nil {
		t.Errorf("a held path lost its files: %v", err)
	}
	if len(lf.Projections()) != 1 {
		t.Error("the lock entry of a held path was dropped")
	}
	// Once the declaration is gone (not held), the ordinary prune applies.
	if pruned, err = pruneOrphanProjections(st, lf, otherWorkspace(), nil, t.TempDir(), nil, nil); err != nil || len(pruned) != 1 {
		t.Errorf("an undeclared, not held path must still be pruned: %v, %v", pruned, err)
	}
}

// The whole sync: a derived repository (and the lineage KB that would ride on
// it) receives nothing until accepted, the notice is printed once, a dry run
// lists it and writes nothing, and once accepted the files an earlier sync wrote
// stay, unpruned and no longer updated, when the consent is withdrawn.
func TestSyncAppliesADerivedRepositoryOnlyAfterAccept(t *testing.T) {
	e, repo := workspaceLineageEnv(t)
	if err := clientconfig.SaveConsent(e.dir, nil); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := e.syncOut(t, syncOptions{DryRun: true})
	if err != nil || !strings.Contains(stdout, "[dry-run] pending: "+repo) {
		t.Fatalf("dry run: %v\n%s", err, stdout)
	}
	if got := clientconfig.LoadDerived(e.dir); len(got.Bindings) != 0 {
		t.Errorf("a dry run wrote the derived state: %+v", got.Bindings)
	}

	stdout, _, err = e.syncOut(t, syncOptions{})
	if err != nil || !strings.Contains(stdout, "pending: "+repo) || !strings.Contains(stdout, "workspace accept") {
		t.Fatalf("first sync: %v\n%s", err, stdout)
	}
	if repoSkill(repo, "client-kb") || repoSkill(repo, "core-kb") {
		t.Fatal("a pending repository received the KB or its dependency")
	}
	stdout, _, err = e.syncOut(t, syncOptions{})
	if err != nil || strings.Contains(stdout, "pending:") {
		t.Errorf("the pending notice was repeated: %v\n%s", err, stdout)
	}

	e.accept(t, "client-kb", repo)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if !repoSkill(repo, "client-kb") || !repoSkill(repo, "core-kb") {
		t.Fatal("an accepted repository did not receive the KB and its dependency")
	}

	if err := clientconfig.SaveConsent(e.dir, nil); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = e.syncOut(t, syncOptions{})
	if err != nil || !strings.Contains(stdout, "pending: "+repo) {
		t.Fatalf("sync after the consent went: %v\n%s", err, stdout)
	}
	if !repoSkill(repo, "client-kb") || !repoSkill(repo, "core-kb") {
		t.Error("a repository that became pending lost the files an earlier sync wrote")
	}
}

// accept records what a sync listed to the operator: a KB declared after that
// listing stays pending and is reported, and so is a dependency added later.
func TestAcceptRecordsOnlyWhatWasShown(t *testing.T) {
	home, _ := trustHome(t)
	repo := cloneOf(t, "example.com/owner/worked-on")
	rem := "example.com/owner/worked-on"
	cfg := consentCfg(map[string][]string{"kb-a": {"core-kb"}}, derivedAt(repo, rem, "kb-a", "kb-b"))
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	st := cfg.Derived()
	st.Announced = []clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: rem, Lineage: "core-kb"}} // kb-b came after the listing
	if err := clientconfig.SaveDerived(home, st); err != nil {
		t.Fatal(err)
	}

	var code int
	out := withStdout(t, func() { code = cmdWorkspaceAccept([]string{repo}) })
	got, _ := clientconfig.Load(home)
	if code != 0 || len(got.Consent()) != 1 || got.Consent()[0].KB != "kb-a" || got.Consent()[0].Lineage != "core-kb" {
		t.Fatalf("code %d consent %+v\n%s", code, got.Consent(), out)
	}
	if !strings.Contains(out, "not accepted: kb-b") {
		t.Errorf("the KB that was not shown is not reported:\n%s", out)
	}
	if p := got.PendingDerived(); len(p) != 1 || strings.Join(p[0].KBs, ",") != "kb-b" {
		t.Errorf("kb-b must stay pending: %+v", p)
	}
	withStdout(t, func() { code = cmdWorkspaceAccept([]string{"--all-pending"}) })
	if got, _ = clientconfig.Load(home); len(got.Consent()) != 1 {
		t.Errorf("--all-pending accepted a KB nobody listed: %+v", got.Consent())
	}

	// A dependency kb-a gains later is pending again and not applied.
	st = got.Derived()
	st.Lineage = map[string]clientconfig.DerivedLineage{"kb-a": {Closure: []string{"core-kb", "extra-kb"}}}
	got.SetDerived(st)
	ws := got.WorkspaceBindings("claude")
	if len(ws) != 1 || strings.Join(ws[0].KBs, ",") != "kb-a,core-kb" {
		t.Errorf("an unshown dependency rode along: %+v", ws)
	}
	pend := got.PendingDerived()
	if len(pend) != 1 || strings.Join(pend[0].Lineage, ",") != "extra-kb" || pend[0].Held() {
		t.Errorf("pending = %+v", pend)
	}
}

// A rename carries the consent to the new name only while the declared clone
// is the same; an unmount drops it. Without it a recreated KB of that name
// would inherit a consent given to another.
func TestConsentFollowsRenameAndUnmount(t *testing.T) {
	repo := cloneOf(t, "example.com/owner/worked-on")
	rem := "example.com/owner/worked-on"
	// An absolute path of the host (a POSIX literal is not absolute on Windows),
	// in the resolved form cloneOf's path has: t.TempDir can be an 8.3 short name
	// on Windows, which would also change how SaveConsent orders the two entries.
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(remote string) *clientconfig.Config {
		cfg := consentCfg(map[string][]string{"kb-b": {"kb-a"}}, derivedAt(repo, remote, "kb-a"))
		cfg.SetConsent([]clientconfig.DerivedConsent{{KB: "kb-a", Path: repo, Remote: rem}, {KB: "kb-b", Path: other, Remote: rem, Lineage: "kb-a"}})
		return cfg
	}
	cfg := mk(rem)
	cfg.RenameConsentKB("kb-a", "kb-z")
	cfg.RenameDerivedKB("kb-a", "kb-z")
	if c := cfg.Consent(); len(c) != 2 || c[0].KB != "kb-z" || c[1].Lineage != "kb-z" {
		t.Errorf("rename did not move the consent: %+v", c)
	}
	if len(cfg.PendingDerived()) != 0 {
		t.Errorf("the renamed KB lost its binding: %+v", cfg.PendingDerived())
	}

	cfg = mk("example.com/owner/other") // the clone no longer has the consented remote
	cfg.RenameConsentKB("kb-a", "kb-z")
	for _, c := range cfg.Consent() {
		if c.KB == "kb-z" {
			t.Errorf("a consent for another remote was carried over: %+v", c)
		}
	}

	cfg = mk(rem)
	cfg.RenameConsentKB("kb-a", "")
	for _, c := range cfg.Consent() {
		if c.KB == "kb-a" || c.Lineage == "kb-a" {
			t.Errorf("unmount left consent behind: %+v", c)
		}
	}

	// And through the commands, with the files.
	home, _ := trustHome(t)
	cfg = mk(rem)
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.SaveDerived(home, cfg.Derived()); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.SaveConsent(home, cfg.Consent()); err != nil {
		t.Fatal(err)
	}
	if err := rewriteBindings("kb-a", "kb-z"); err != nil {
		t.Fatal(err)
	}
	// SaveConsent orders by path, so the entries are looked up by KB, not by index.
	var renamed bool
	c := clientconfig.LoadConsent(home)
	for _, e := range c {
		renamed = renamed || e.KB == "kb-z"
	}
	if len(c) != 2 || !renamed {
		t.Errorf("rename command: consent %+v", c)
	}
	if err := removeBindings("kb-z"); err != nil {
		t.Fatal(err)
	}
	for _, c := range clientconfig.LoadConsent(home) {
		if c.KB == "kb-z" || c.Lineage == "kb-z" {
			t.Errorf("unmount command: consent %+v", c)
		}
	}
}

// A dependency an announced pending KB gains after the announcement is shown
// again by the next sync, and accept leaves it pending instead of recording it.
func TestAcceptRecordsOnlyTheAnnouncedDependencies(t *testing.T) {
	home, _ := trustHome(t)
	repo := cloneOf(t, "example.com/owner/worked-on")
	rem := "example.com/owner/worked-on"
	cfg := consentCfg(map[string][]string{"kb-a": {"core-kb"}}, derivedAt(repo, rem, "kb-a"))
	cfg.Agents = []string{"claude"}
	if err := clientconfig.Save(home, cfg); err != nil {
		t.Fatal(err)
	}
	st := cfg.Derived()
	st.Announced = cfg.AnnouncedSet()
	if len(st.Announced) != 1 || st.Announced[0].Lineage != "core-kb" {
		t.Fatalf("announced = %+v", st.Announced)
	}
	// The sync that announced it is silent about it the next time...
	var out bytes.Buffer
	printPendingDerived(&out, cfg.PendingDerived(), st.Announced, false)
	if out.Len() != 0 {
		t.Fatalf("an announced binding was repeated:\n%s", out.String())
	}
	// ...but not once kb-a gains a dependency.
	st.Lineage = map[string]clientconfig.DerivedLineage{"kb-a": {Closure: []string{"core-kb", "extra-kb"}}}
	cfg.SetDerived(st)
	printPendingDerived(&out, cfg.PendingDerived(), st.Announced, false)
	if !strings.Contains(out.String(), "extra-kb") {
		t.Errorf("a dependency gained after the announcement was not shown again:\n%s", out.String())
	}
	if err := clientconfig.SaveDerived(home, st); err != nil {
		t.Fatal(err)
	}

	var code int
	text := withStdout(t, func() { code = cmdWorkspaceAccept([]string{repo}) })
	got, _ := clientconfig.Load(home)
	if code != 0 || len(got.Consent()) != 1 || got.Consent()[0].Lineage != "core-kb" {
		t.Fatalf("code %d consent %+v\n%s", code, got.Consent(), text)
	}
	if !strings.Contains(text, "extra-kb") || !strings.Contains(text, "not accepted") {
		t.Errorf("the unlisted dependency is not reported:\n%s", text)
	}
	if ws := got.WorkspaceBindings("claude"); len(ws) != 1 || strings.Join(ws[0].KBs, ",") != "kb-a,core-kb" {
		t.Errorf("bindings = %+v", ws)
	}
	if p := got.PendingDerived(); len(p) != 1 || strings.Join(p[0].Lineage, ",") != "extra-kb" {
		t.Errorf("extra-kb must stay pending: %+v", p)
	}
}

// The flags of accept may come before or after the path, as the usage shows.
func TestAcceptFlagsInEitherOrder(t *testing.T) {
	for name, order := range map[string]func(path string) []string{
		"flag first": func(p string) []string { return []string{"--kb", "kb-a", p} },
		"flag last":  func(p string) []string { return []string{p, "--kb", "kb-a"} },
		"equals":     func(p string) []string { return []string{p, "--kb=kb-a"} },
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := trustHome(t)
			repo := cloneOf(t, "example.com/owner/worked-on")
			rem := "example.com/owner/worked-on"
			cfg := consentCfg(nil, derivedAt(repo, rem, "kb-a", "kb-b"))
			cfg.Agents = []string{"claude"}
			if err := clientconfig.Save(home, cfg); err != nil {
				t.Fatal(err)
			}
			st := cfg.Derived()
			st.Announced = cfg.AnnouncedSet()
			if err := clientconfig.SaveDerived(home, st); err != nil {
				t.Fatal(err)
			}
			var code int
			out := withStdout(t, func() { code = cmdWorkspaceAccept(order(repo)) })
			got, _ := clientconfig.Load(home)
			if c := got.Consent(); code != 0 || len(c) != 1 || c[0].KB != "kb-a" {
				t.Fatalf("code %d consent %+v\n%s", code, c, out)
			}
		})
	}
	home, _ := trustHome(t)
	_ = home
	if code := cmdWorkspaceReject([]string{"/nowhere", "--bogus"}); code != 2 {
		t.Errorf("reject with an unknown flag = %d, want 2", code)
	}
}
