package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// bindTradeEnvFolder binds the environment's repository explicitly to
// client-kb with the given exclude.
func bindTradeEnvFolder(t *testing.T, e *lineageEnv, repo string, exclude ...string) {
	t.Helper()
	cfg, err := clientconfig.Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.BindWorkspaceWith("claude", repo, []string{"client-kb"}, clientconfig.BindOptions{Exclude: exclude}); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(e.dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// AC-kb-reach-3: a folder whose binding excludes a trade KB gets none of its
// artifacts, and the sync after the exclude removes those installed before.
func TestExcludeWithholdsTradeKBArtifacts(t *testing.T) {
	e, repo := tradeEnv(t)
	bindTradeEnvFolder(t, e, repo)
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if repoSkillText(repo, "plain-kb-t") == "" {
		t.Fatal("setup: the trade KB's skill reaches the folder before the exclude")
	}
	bindTradeEnvFolder(t, e, repo, "kb-t")
	if _, _, err := e.syncOut(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if repoSkillText(repo, "plain-kb-t") != "" || repoSkillText(repo, "marked-kb-t") != "" {
		t.Error("an excluded trade KB's skills stayed in the folder")
	}
	if repoSkillText(repo, "x") == "" {
		t.Error("the folder's own skill was removed with the excluded KB's")
	}
}

// AC-kb-reach-6: an exclude that matches nothing changes no projection, and
// sync warns naming the entry and the folder without failing.
func TestExcludeMatchingNothingWarns(t *testing.T) {
	e, repo := tradeEnv(t)
	bindTradeEnvFolder(t, e, repo, "unmatched-kb")
	_, stderr, err := e.syncOut(t, syncOptions{})
	if err != nil {
		t.Fatalf("an unmatched exclude must not fail the sync: %v", err)
	}
	if !strings.Contains(stderr, `exclude "unmatched-kb"`) || !strings.Contains(stderr, "matches no lineage, trade, transversal or subtree KB") {
		t.Errorf("no warning for the unmatched exclude:\n%s", stderr)
	}
	if repoSkillText(repo, "plain-kb-t") == "" {
		t.Error("an unmatched exclude changed the projection")
	}
	// A lineage name and a trade name are matches: no warning.
	bindTradeEnvFolder(t, e, repo, "core-kb", "kb-t")
	if _, stderr, err = e.syncOut(t, syncOptions{}); err != nil || strings.Contains(stderr, "matches no lineage") {
		t.Errorf("a matching exclude warned: err=%v\n%s", err, stderr)
	}
}
