package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// tradeEnv is the workspace-scope lineage environment plus kb-t, a KB bound to
// no folder that the person declared their trade. Every KB serves a skill x,
// and kb-t two more.
func tradeEnv(t *testing.T) (*lineageEnv, string) {
	t.Helper()
	e, repo := workspaceLineageEnv(t)
	e.srv.set(func(s *lineageServer) {
		s.mounted = append(s.mounted, "kb-t")
		s.skillName = "x"
		s.twoSkills, s.instructions = true, true
		s.relations["kb-t"] = closureOf()
		s.inheritance["client-kb"] = chainField(chainEntry("core-kb", "full"))
		s.inheritance["core-kb"], s.inheritance["kb-t"] = chainField(), chainField()
	})
	e.cfg.KnownKBs = e.srv.mounted
	if err := e.cfg.SetKBTrade("kb-t", true); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	return e, repo
}

func repoSkillText(repo, name string) string {
	b, _ := os.ReadFile(filepath.Join(repo, ".claude", "skills", name, "SKILL.md"))
	return string(b)
}

// AC-kb-inheritance-20: a trade KB's artifacts reach a folder at the lowest
// rank: its own skills arrive, and a name the folder's KB shares is the folder's.
func TestTradeBelowPlace(t *testing.T) {
	e, repo := tradeEnv(t)
	if stderr, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatalf("a trade KB's skill sharing a name with the place's must not refuse: %v\n%s", err, stderr)
	}
	if repoSkillText(repo, "marked-kb-t") == "" || repoSkillText(repo, "plain-kb-t") == "" {
		t.Fatal("a trade KB's skills reach the folder, marked or not")
	}
	if got := repoSkillText(repo, "x"); !strings.Contains(got, "client-kb") || strings.Contains(got, "kb-t") {
		t.Fatalf("the place's x wins over the trade KB's:\n%s", got)
	}
}

// AC-kb-inheritance-30: a trade KB the server cannot mount keeps its region and
// lock entries, and the run goes on.
func TestTradeHeldKB(t *testing.T) {
	e, repo := tradeEnv(t)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	region := e.instructions(t)
	heldBefore := lockSources(t, e.dir)["kb:kb-t"]
	if heldBefore == 0 || repoSkillText(repo, "plain-kb-t") == "" {
		t.Fatalf("setup: the trade KB reaches the folder and the lock (%d entries)", heldBefore)
	}
	if !strings.Contains(region, "section of kb-t") {
		t.Fatalf("setup: the trade KB's instructions reach the user-level block:\n%s", region)
	}
	// The held run also carries an update of the place's own skill: what is not
	// held keeps reconciling.
	e.srv.set(func(s *lineageServer) {
		s.mounted = []string{"client-kb", "core-kb"}
		s.skipped = []string{"kb-t"}
		s.skillText = map[string]string{"client-kb": "updated while kb-t is held\n"}
	})
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatalf("a held trade KB must not fail the sync: %v", err)
	}
	if got := repoSkillText(repo, "x"); !strings.Contains(got, "updated while kb-t is held") {
		t.Errorf("an update of another KB was stopped by the held one:\n%s", got)
	}
	// The folder keeps the trade KB's skills and lock entries while it is held
	// (#2583), and what it is bound to nowhere else is not pruned.
	if repoSkillText(repo, "marked-kb-t") == "" || repoSkillText(repo, "plain-kb-t") == "" {
		t.Error("a held trade KB's skills were pruned from the folder")
	}
	if lockSources(t, e.dir)["kb:kb-t"] < heldBefore {
		t.Errorf("a held trade KB lost lock entries: %d, was %d", lockSources(t, e.dir)["kb:kb-t"], heldBefore)
	}
	if got := e.instructions(t); got != region {
		t.Errorf("the held region changed:\n%s", got)
	}
	// Served again, the KB reconciles as before and the folder still has it.
	e.srv.set(func(s *lineageServer) { s.mounted, s.skipped = []string{"client-kb", "core-kb", "kb-t"}, nil })
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatalf("the sync after the KB came back: %v", err)
	}
	if repoSkillText(repo, "plain-kb-t") == "" || lockSources(t, e.dir)["kb:kb-t"] < heldBefore {
		t.Error("the trade KB's skills did not survive its return")
	}
}

// AC-kb-inheritance-27: `client kb --trade` sets the key, refuses it with
// transversal, and a second run changes nothing.
func TestClientKBTradeFlag(t *testing.T) {
	dir := writeClientCfg(t, []string{"claude"}, []string{"kb-a"}, nil)
	withStdout(t, func() {
		if code := cmdClient([]string{"kb", "kb-a", "--trade=true"}); code != 0 {
			t.Errorf("set = %d, want 0", code)
		}
	})
	if !loadClientCfg(t, dir).KBTrade("kb-a") {
		t.Fatal("the trade key was not saved")
	}
	before, _ := os.ReadFile(filepath.Join(dir, clientconfig.FileName))
	withStdout(t, func() { cmdClient([]string{"kb", "kb-a", "--trade=true"}) })
	if after, _ := os.ReadFile(filepath.Join(dir, clientconfig.FileName)); string(after) != string(before) {
		t.Errorf("a second run changed the file:\n%s", after)
	}
	errOut := withStderr(t, func() {
		if code := cmdClient([]string{"kb", "kb-a", "--transversal=true"}); code == 0 {
			t.Error("trade with transversal must be refused")
		}
	})
	_ = errOut
}
