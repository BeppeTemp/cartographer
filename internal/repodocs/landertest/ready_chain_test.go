package landertest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGoStaleBundle puts a `go` ahead of the real one that answers the bundle check of
// scripts/ready.sh (`go run ./internal/webui/gen --check ...`) with FAKE_WEB_STALE, and runs the
// real go for anything else.
func (e *landEnv) fakeGoStaleBundle() {
	e.t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		e.t.Skip("go not found")
	}
	e.write(filepath.Join(e.bin, "go"), `#!/bin/sh
case "$*" in "run ./internal/webui/gen --check"*)
  [ -z "${FAKE_WEB_PWD:-}" ] || pwd -P >"$FAKE_WEB_PWD"
  [ -z "${FAKE_WEB_STALE:-}" ] || { echo "webui: the bundle is stale" >&2; exit 1; }
  exit 0 ;; esac
exec "`+real+`" "$@"
`)
}

func (e *landEnv) readyIn(dir string, extra ...string) (string, bool) {
	e.t.Helper()
	cmd := exec.Command("bash", filepath.Join(e.work, "scripts", "ready.sh"))
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, e.env...), append([]string{"READY_NO_LANDER=1", "REVIEW=full, 1 rounds"}, extra...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// A change whose web/ sources do not hash to the committed provenance is refused, naming make web.
func TestReadyRefusesAStaleBundle(t *testing.T) {
	e := newLandEnv(t)
	e.fakeGoStaleBundle()
	e.git("checkout", "-q", "-b", "feat/webby")
	e.commitFiles("wip", map[string]string{
		"web/a.txt": "a\n", "internal/webui/gen/main.go": "package main\n",
	})
	msg := filepath.Join(e.tmp, "msg")
	e.write(msg, "feat(client): webby\n\nWhy.\n")
	out, ok := e.readyIn(e.work, "MSG="+msg, "FAKE_WEB_STALE=1")
	if ok || !strings.Contains(out, "make web") || e.refs("ready/") != "" {
		t.Fatalf("a stale bundle is refused with the make web hint, nothing queued (ok=%v)\n%s", ok, out)
	}
	if out, ok := e.readyIn(e.work, "MSG="+msg); !ok || e.refs("ready/") != "webby" {
		t.Fatalf("a current bundle queues (ok=%v)\n%s", ok, out)
	}
}

// Run from another checkout, ready checks the bundle with that checkout's tool: nothing of the queued branch is built.
func TestReadyBuildsNothingOfTheBranch(t *testing.T) {
	e := newLandEnv(t)
	e.fakeGoStaleBundle()
	e.commitFiles("tool", map[string]string{"web/a.txt": "a\n", "internal/webui/gen/main.go": "package main\n"})
	e.git("push", "-q", "origin", "HEAD:refs/heads/main")
	wt := filepath.Join(e.tmp, "wt")
	e.git("worktree", "add", "-q", "-b", "feat/own", wt, "main")
	e.write(filepath.Join(wt, "x.txt"), "x\n")
	for _, args := range [][]string{{"add", "x.txt"}, {"commit", "-q", "-m", "wip"}} {
		e.git(append([]string{"-C", wt}, args...)...)
	}
	msg, ran := filepath.Join(e.tmp, "msg"), filepath.Join(e.tmp, "ran")
	e.write(msg, "feat(client): own\n\nWhy.\n")
	if out, ok := e.readyIn(wt, "MSG="+msg, "FAKE_WEB_PWD="+ran); !ok || e.refs("ready/") != "own" {
		t.Fatalf("queued from another checkout (ok=%v)\n%s", ok, out)
	}
	got, err := os.ReadFile(ran)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(e.work)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("the bundle was checked with the tool of %s, want %s", got, want)
	}
}

// A slug the open train carries is refused, another slug is not.
func TestReadyRefusesASlugInTheOpenTrain(t *testing.T) {
	e := newLandEnv(t)
	e.git("checkout", "-q", "-B", "train/t1", "main")
	e.commitFiles("train", map[string]string{"t.txt": "t\n"})
	e.git("commit", "-q", "--amend", "-m", "feat(kb): in train\n\nLander-Slug: intrain\nLander-Tip: abc")
	e.git("push", "-q", "origin", "HEAD:refs/heads/train/t1")
	e.git("checkout", "-q", "main")
	trains := `[{"number":9,"headRefName":"train/t1","headRefOid":"x","isCrossRepository":false,"baseRefName":"main"}]`
	msg := filepath.Join(e.tmp, "msg")
	e.write(msg, "feat(client): again\n\nWhy.\n")
	e.git("checkout", "-q", "-b", "feat/intrain")
	e.commitFiles("wip", map[string]string{"x.txt": "x\n"})
	// Only the train this machine's lander gates (its status.json) refuses; another's is a warning.
	e.write(filepath.Join(e.tmp, "lander", "status.json"), `{"branch":"train/elsewhere"}`)
	out, ok := e.readyIn(e.work, "MSG="+msg, "FAKE_GH_TRAINS="+trains)
	if !ok || !strings.Contains(out, "warning: intrain is in the open train train/t1") || e.refs("ready/") != "intrain" {
		t.Fatalf("a slug in a train this lander does not gate is a warning (ok=%v)\n%s", ok, out)
	}
	e.upGit("update-ref", "-d", "refs/heads/ready/intrain")
	e.write(filepath.Join(e.tmp, "lander", "status.json"), `{"branch":"train/t1"}`)
	out, ok = e.readyIn(e.work, "MSG="+msg, "FAKE_GH_TRAINS="+trains)
	if ok || !strings.Contains(out, "open train train/t1") || e.refs("ready/") != "" {
		t.Fatalf("a slug in the open train the lander gates is refused (ok=%v)\n%s", ok, out)
	}
	e.git("checkout", "-q", "-b", "feat/other", "main")
	e.commitFiles("wip", map[string]string{"y.txt": "y\n"})
	if out, ok := e.readyIn(e.work, "MSG="+msg, "FAKE_GH_TRAINS="+trains); !ok || e.refs("ready/") != "other" {
		t.Fatalf("another slug queues (ok=%v)\n%s", ok, out)
	}
}

// make ready-chain rebases the stacked worktrees on a main that moved and queues them in order.
func TestReadyChainRebasesAndQueuesInOrder(t *testing.T) {
	e := newLandEnv(t)
	for _, c := range []struct{ slug, from, file string }{{"c1", "main", "c1.txt"}, {"c2", "feat/c1", "c2.txt"}} {
		e.git("checkout", "-q", "-b", "feat/"+c.slug, c.from)
		e.commitFiles("wip "+c.slug, map[string]string{c.file: c.slug + "\n"})
		e.write(filepath.Join(e.tmp, c.slug+".msg"), "feat(client): "+c.slug+"\n\nWhy.\n")
	}
	e.git("checkout", "-q", "main")
	for _, s := range []string{"c1", "c2"} {
		e.git("worktree", "add", "-q", filepath.Join(e.tmp, "wt "+s), "feat/"+s) // a path with a space
	}
	oldBase := e.git("rev-parse", "feat/c1^")
	e.moveMain("moved.txt")
	chain := func(extra ...string) (string, bool) {
		cmd := exec.Command("bash", filepath.Join(e.work, "scripts", "ready-chain.sh"))
		cmd.Dir = e.work
		cmd.Env = append(append([]string{}, e.env...), append([]string{"READY_NO_LANDER=1", "REVIEW=full, 1 rounds"}, extra...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	// The message files are checked before anything is rebased.
	e.write(filepath.Join(e.tmp, "c2.msg"), "")
	if out, ok := chain("FIRST=c1", "LAST=c2"); ok || !strings.Contains(out, "c2.msg") || e.refs("ready/") != "" {
		t.Fatalf("a missing message is refused up front (ok=%v)\n%s", ok, out)
	}
	if e.git("rev-parse", "feat/c1^") != oldBase {
		t.Fatal("the chain was rebased before its messages were checked")
	}
	e.write(filepath.Join(e.tmp, "c2.msg"), "feat(client): c2\n\nWhy.\n")
	if out, ok := chain("FIRST=c1", "LAST=c2"); !ok {
		t.Fatalf("ready-chain failed\n%s", out)
	}
	if got := e.refs("ready/"); got != "c1\nc2" {
		t.Fatalf("both changes are queued, got %q", got)
	}
	main := e.upGit("rev-parse", "main")
	if p := e.upGit("rev-parse", "ready/c1^"); p != main {
		t.Errorf("c1 is queued on the current main: parent %s, want %s", p, main)
	}
	if p := e.upGit("rev-parse", "ready/c2^"); p != e.upGit("rev-parse", "ready/c1") {
		t.Errorf("c2 is queued on c1: parent %s", p)
	}
	if m := e.upGit("log", "-1", "--format=%B", "ready/c2"); !strings.Contains(m, "Lander-After: c1") {
		t.Errorf("c2 follows c1:\n%s", m)
	}
}

// A run that stopped in the middle of the rebases is not run again over the half-rebased chain.
func TestReadyChainRefusesAPartiallyRebasedChain(t *testing.T) {
	e := newLandEnv(t)
	e.write(filepath.Join(e.work, "shared.txt"), "base\n")
	e.git("add", ".")
	e.git("commit", "-q", "-m", "chore: shared")
	e.git("push", "-q", "origin", "main")
	for _, c := range []struct{ slug, from, file, body string }{{"p1", "main", "p1.txt", "p1\n"}, {"p2", "feat/p1", "shared.txt", "p2\n"}} {
		e.git("checkout", "-q", "-b", "feat/"+c.slug, c.from)
		e.commitFiles("wip "+c.slug, map[string]string{c.file: c.body})
		e.write(filepath.Join(e.tmp, c.slug+".msg"), "feat(client): "+c.slug+"\n\nWhy.\n")
		e.git("checkout", "-q", "main") // a branch checked out here cannot be a second worktree's
		e.git("worktree", "add", "-q", filepath.Join(e.tmp, "wt-"+c.slug), "feat/"+c.slug)
	}
	e.moveMain("shared.txt") // main changes the file p2 changes too: p2 conflicts, p1 rebases
	chain := func() (string, bool) {
		cmd := exec.Command("bash", filepath.Join(e.work, "scripts", "ready-chain.sh"))
		cmd.Dir = e.work
		cmd.Env = append(append([]string{}, e.env...), "FIRST=p1", "LAST=p2", "READY_NO_LANDER=1", "REVIEW=full, 1 rounds")
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	out, ok := chain()
	if ok || !strings.Contains(out, "p2 does not rebase onto p1") || e.refs("ready/") != "" {
		t.Fatalf("a conflict on the second branch stops the run, nothing queued (ok=%v)\n%s", ok, out)
	}
	out, ok = chain()
	if ok || !strings.Contains(out, "stopped in the middle of the rebases") || e.refs("ready/") != "" {
		t.Fatalf("a second run over the half-rebased chain is refused (ok=%v)\n%s", ok, out)
	}
}

// The marker is in the common git dir: a second worktree of the repository sees it and is refused too.
func TestReadyChainMarkerIsSeenFromEveryWorktree(t *testing.T) {
	e := newLandEnv(t)
	common := e.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	e.write(filepath.Join(common, "ready-chain-m1-m2"), "m1 abc\nm2 def\n")
	other := filepath.Join(e.tmp, "other-wt")
	e.git("worktree", "add", "-q", "--detach", other)
	cmd := exec.Command("bash", filepath.Join(e.work, "scripts", "ready-chain.sh"))
	cmd.Dir = other
	cmd.Env = append(append([]string{}, e.env...), "FIRST=m1", "LAST=m2", "READY_NO_LANDER=1", "REVIEW=full, 1 rounds")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "stopped in the middle of the rebases") {
		t.Fatalf("a worktree other than the one that crashed is refused too (err=%v)\n%s", err, out)
	}
}
