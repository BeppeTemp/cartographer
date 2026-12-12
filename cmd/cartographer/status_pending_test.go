package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

func pendingFixtureResults(names ...string) map[string]provisioning.AppliedResult {
	hook := contract.Artifact{Kind: "hook", Name: "guard", Source: "kb:kb-a"}
	out := map[string]provisioning.AppliedResult{}
	for _, k := range names {
		out[k] = provisioning.AppliedResult{NeedsApproval: []contract.Artifact{hook}}
	}
	return out
}

// AC-approval-scope-26: one hook pending for three providers and two workspace
// projections is one needs_approval line in sync and one pending line in status.
func TestOnePendingLinePerArtifact(t *testing.T) {
	ws := "\x00" + t.TempDir()
	results := pendingFixtureResults("claude", "codex", "kiro", "claude"+ws, "codex"+ws)
	results["claude"] = provisioning.AppliedResult{NeedsApproval: []contract.Artifact{
		{Kind: "hook", Name: "guard", Source: "kb:kb-a"},
		{Kind: "hook", Name: "other", Source: "kb:kb-a"},
	}}
	var w bytes.Buffer
	printApplySummary(&w, t.TempDir(), results, false, nil)
	out := w.String()
	if n := strings.Count(out, "needs_approval: hook/guard [kb:kb-a] (claude, codex, kiro)\n"); n != 1 {
		t.Errorf("guard printed %d times, want once with its providers:\n%s", n, out)
	}
	if n := strings.Count(out, "needs_approval:"); n != 2 {
		t.Errorf("%d needs_approval lines, want 2 (two artifacts):\n%s", n, out)
	}
	if n := strings.Count(out, "Pending artifacts"); n != 1 {
		t.Errorf("closing hint printed %d times", n)
	}

	art := func() []statusArtifact { return []statusArtifact{{Kind: "hook", Name: "guard", Source: "kb:kb-a"}} }
	s := statusSnapshot{Schema: statusSchema, State: "drift", Providers: []providerStatus{
		{Name: "claude", Connected: true, State: "drift", Revision: "a", LockRevision: "b", Added: art(), Updated: art()},
		{Name: "codex", Connected: true, State: "drift", Revision: "a", LockRevision: "b", Added: art()},
		{Name: "kiro", Connected: true, State: "drift", Revision: "a", LockRevision: "b", Added: art()},
	}}
	table := withStdout(t, func() { renderStatus("table", s, 1) })
	if n := strings.Count(table, "pending approval hook/guard [kb:kb-a] (providers: claude, codex, kiro)"); n != 1 {
		t.Errorf("status names the hook %d times:\n%s", n, table)
	}
	if strings.Contains(table, "trust=needs_approval") {
		t.Errorf("a held artifact still has its per-provider line:\n%s", table)
	}
}

func TestPendingTwoArtifactsTwoLinesAndShellNameNoCommand(t *testing.T) {
	p := providerStatus{Name: "claude", Added: []statusArtifact{
		{Kind: "hook", Name: "a", Source: "kb:kb-a"},
		{Kind: "hook", Name: "x;id", Source: "kb:kb-a"},
	}}
	got := pendingApprovals([]providerStatus{p})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "x;id" {
		t.Fatalf("pending = %+v", got)
	}
	if got[1].Command != "" || got[1].approveText() != noApproveCommand {
		t.Errorf("an unsafe name gets a command: %+v", got[1])
	}
}

// AC-approval-scope-27: the JSON keeps every key and adds pending_approvals.
func TestStatusJSONKeepsKeysAndAddsPendingApprovals(t *testing.T) {
	s := statusSnapshot{Schema: statusSchema, State: "drift", Providers: []providerStatus{{
		Name: "claude", Connected: true, State: "drift", ApprovalPending: true,
		Added: []statusArtifact{{Kind: "hook", Name: "guard", Source: "kb:kb-a"}},
	}}}
	s.PendingApprovals = pendingApprovals(s.Providers)
	js := withStdout(t, func() { renderStatus("json", s, 0) })
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["pending_approvals"]; !ok {
		t.Fatalf("no pending_approvals: %s", js)
	}
	for _, want := range []string{`"approval_pending":true`, `"added":[{"kind":"hook","name":"guard","source":"kb:kb-a"}]`, `"kb":"kb-a"`, `"command":"cartographer approve hook guard --kb kb-a"`, `"providers":["claude"]`, `"state":"needs_approval"`} {
		if !strings.Contains(js, want) {
			t.Errorf("json lacks %s: %s", want, js)
		}
	}
}

func TestPendingApprovalProvidersIsNeverNull(t *testing.T) {
	s := newPendingSet()
	s.add("", "kb:kb-a", "hook", "guard", "needs_approval", "", nil)
	b, err := json.Marshal(s.list())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"providers":[]`) {
		t.Errorf("json = %s", b)
	}
}
