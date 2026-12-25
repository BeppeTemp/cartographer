package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// cliCommandRE is what a generic connection must never be told to run (D1101):
// `cartographer ` followed by one of the CLI's top-level commands (the case
// labels of run in cmd/cartographer/main.go, kept as a literal list: a new
// command is added here), or one of the bare forms the messages used to carry.
// Capital-C "Cartographer" in prose and the hyphenated skill names do not match.
var cliCommandRE = regexp.MustCompile("cartographer (serve|setup|kb|version|update|hook|help|agents|connect|disconnect|reconnect|status|sync|approve|service|upgrade-repair|import|resolve|paths|audit|doctor|reindex|config|client|workspace|mcp|run)\\b" +
	"|kb reauthor|kb repair|workspace bind|workspace resolve|client bind|service restart")

func assertNoCLICommand(t *testing.T, what, text string) {
	t.Helper()
	// #2848: `cartographer run` stated as conditional on the client being
	// installed is the one command a generic text may name (secrets steer).
	text = strings.NewReplacer("`cartographer run` (with the Cartographer client installed)", "", "cartographer run (with the Cartographer client installed)", "", "`cartographer run`, with the Cartographer client installed", "").Replace(text)
	if m := cliCommandRE.FindString(text); m != "" {
		t.Errorf("%s tells a generic connection to run %q: %.600s", what, m, text)
	}
}

type operatorTextRig struct {
	handler http.Handler
	kbA     *kb.KB
}

// newOperatorTextRig mounts kb-a, kb-b and kb-c; kb-old is an alias of kb-a, so
// ?kbs=kb-old,kb-b,gone yields unknown (gone), renamed (kb-old) and unbound (kb-c).
func newOperatorTextRig(t *testing.T) operatorTextRig {
	t.Helper()
	return newOperatorTextRigFor(t, "kb-a", "kb-b", "kb-c")
}

// newOperatorTextRigFor is the rig with a token that reads only tokenKBs; the
// three KBs stay mounted.
func newOperatorTextRigFor(t *testing.T, tokenKBs ...string) operatorTextRig {
	t.Helper()
	multi := NewMultiKBServer("test")
	var rig operatorTextRig
	for _, name := range []string{"kb-a", "kb-b", "kb-c"} {
		k := setupNamedTestKB(t, name)
		if name == "kb-a" {
			rig.kbA = k
		}
		multi.MountKB(name, func(s *Server) { RegisterKBTools(s, k, Deps{}) })
	}
	multi.SetKBAliases([]config.KBAlias{{From: "kb-old", To: "kb-a"}})
	if err := multi.EnableRoutedMount("test", nil); err != nil {
		t.Fatalf("EnableRoutedMount: %v", err)
	}
	rig.handler = routedTokenStore(tokenKBs...).Middleware(multi.Handler())
	return rig
}

// everyText gathers the texts a connection on path can be shown by the
// messages D1101 reworded; the kind of connection is the path's marker.
func (r operatorTextRig) everyText(t *testing.T, path string) map[string]string {
	t.Helper()
	r.kbA.SetSettingsInfo(kb.SettingsInfo{Present: true, Findings: []string{"doctor_mode: removed setting - " + kb.DoctorKeysRemoved}})
	r.kbA.SetGitStatus("failed", &kb.ErrIdentityRejected{Branch: "main", Git: "remote: rejected", Identities: []string{"tok <t@example.test>"}})
	out := map[string]string{}
	out["tools/list"] = routedPost(t, r.handler, path, toolsListBody).Body.String()
	status := aliasCall(t, r.handler, path, "kb_status", map[string]any{"kb": "kb-a"})
	out["kb_status"] = status.Content[0].Text
	for name, kbName := range map[string]string{"mounted-not-bound": "kb-c", "unknown": "gone", "not-available": "nope"} {
		out["refusal/"+name] = aliasCall(t, r.handler, path, "concept_read", map[string]any{"kb": kbName, "id": "x"}).Content[0].Text
	}
	out["prefixed-name"] = aliasCall(t, r.handler, path, "kb_a__search", map[string]any{"kb": "kb-a"}).Content[0].Text
	return out
}

// TestGenericConnectionIsNeverToldToRunACLICommand is the D1101 guard: no text
// a connection without ?provisioned=1 receives names a `cartographer` command,
// so a new message with one fails here. The provisioned twin proves the same
// requests still carry them.
func TestGenericConnectionIsNeverToldToRunACLICommand(t *testing.T) {
	t.Parallel()
	rig := newOperatorTextRig(t)
	generic := RoutedMountPath + "?kbs=kb-old,kb-b,gone"
	for what, text := range rig.everyText(t, generic) {
		assertNoCLICommand(t, what, text)
	}
	if !strings.Contains(rig.everyText(t, generic)["kb_status"], "re-synchronizes") {
		t.Error("the generic connection hint is missing")
	}

	// A KB that declares secrets (#2825): the guide's authority line, for the
	// generic connection, names `cartographer run` only as conditional on the client.
	sh := secretListHarness(t)
	if g := guideFor(t, sh, resolverAdmin); !strings.Contains(g, "This KB has secrets") {
		t.Fatalf("the harness KB declares no secrets line:\n%s", g)
	} else {
		assertNoCLICommand(t, "secrets guide line", g)
	}
	if g := guideForCtx(t, sh, withProvisioned(auth.ContextWithPrincipal(context.Background(), resolverAdmin))); !strings.Contains(g, "cartographer run") {
		t.Errorf("a provisioned guide lost the cartographer run line:\n%s", g)
	}

	// Static texts: conflicts_list and the write's conflict error.
	k, sha := setupGitKB(t)
	handleConflictError(k, &gitx.RebaseConflictError{Files: []string{"data/a.md"}, LocalSHA: sha, RemoteSHA: sha, Branch: "main"})
	res, _ := toolConflictsList(k).Handler(authLocalContext(), nil)
	assertNoCLICommand(t, "conflicts_list", res.Content[0].Text)
	// Only git_conflict_resolve clears the registry; a concept_write leaves the conflict open.
	if !strings.Contains(res.Content[0].Text, "kb_guide") || !strings.Contains(res.Content[0].Text, "git_conflict_resolve") ||
		strings.Contains(res.Content[0].Text, "cartographer-kb-conflict-resolve") {
		t.Errorf("conflicts_list guidance = %s", res.Content[0].Text)
	}
	for _, msg := range []string{conflictMessage(1, nil, nil), conflictMessage(0, []string{"data/log.md"}, nil), conflictMessage(1, []string{"data/log.md"}, nil)} {
		assertNoCLICommand(t, "conflict error", msg)
		if strings.Contains(msg, "-kb-conflict-resolve") {
			t.Errorf("conflict error names the skill: %q", msg)
		}
	}

	// Identity rejection: the write warning and kb_status.push_last_error.
	k.SetGitStatus("failed", &kb.ErrIdentityRejected{Branch: "main", Git: "remote: rejected"})
	var warned ToolResult
	appendSyncWarning(authLocalContext(), &warned, k, false)
	generic1 := warned.Content[0].Text
	assertNoCLICommand(t, "write sync warning", generic1)
	var warnedOp ToolResult
	appendSyncWarning(withProvisioned(authLocalContext()), &warnedOp, k, false)
	if !strings.Contains(warnedOp.Content[0].Text, "cartographer kb reauthor") {
		t.Errorf("a provisioned write warning lost the command: %s", warnedOp.Content[0].Text)
	}
	// sync_status is hidden from tools/list but callable by name: same rule.
	st, _ := toolSyncStatus(k).Handler(authLocalContext(), nil)
	assertNoCLICommand(t, "sync_status", st.Content[0].Text)
	stOp, _ := toolSyncStatus(k).Handler(withProvisioned(authLocalContext()), nil)
	if !strings.Contains(stOp.Content[0].Text, "cartographer kb reauthor") {
		t.Errorf("a provisioned sync_status lost the command: %s", stOp.Content[0].Text)
	}
	if !strings.Contains(statusError(withOperator(authLocalContext()), k, k.GitStatusSnapshot()), "cartographer kb reauthor") {
		t.Error("the operator surface lost the full identity text")
	}

	// The removed-key note reaches every connection.
	assertNoCLICommand(t, "DoctorKeysRemoved", kb.DoctorKeysRemoved)
}

func TestProvisionedConnectionKeepsTheCLITexts(t *testing.T) {
	t.Parallel()
	rig := newOperatorTextRig(t)
	got := rig.everyText(t, provisionedPath(RoutedMountPath+"?kbs=kb-old,kb-b,gone"))
	for what, want := range map[string]string{
		"refusal/mounted-not-bound": "cartographer workspace resolve",
		"refusal/unknown":           "run cartographer sync on this client",
		"refusal/not-available":     "cartographer service restart",
		"prefixed-name":             "`cartographer doctor` flags the old names",
		"kb_status":                 "cartographer kb reauthor",
	} {
		if !strings.Contains(got[what], want) {
			t.Errorf("%s lost %q for a provisioned connection: %.400s", what, want, got[what])
		}
	}
	var s struct {
		Connection struct{ Hint string } `json:"connection"`
	}
	if err := json.Unmarshal([]byte(got["kb_status"]), &s); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{routedConnectionHint, routedUnknownHint, routedRenamedHint} {
		if !strings.Contains(s.Connection.Hint, want) {
			t.Errorf("provisioned hint %q lacks %q", s.Connection.Hint, want)
		}
	}
	// Two requests, one handler: the wording follows the request only.
	generic := rig.everyText(t, RoutedMountPath+"?kbs=kb-old,kb-b,gone")
	if strings.Contains(generic["refusal/unknown"], "cartographer sync") {
		t.Errorf("a generic request inherited a provisioned wording: %s", generic["refusal/unknown"])
	}
}

func TestGenericRefusalsKeepTheirFacts(t *testing.T) {
	t.Parallel()
	rig := newOperatorTextRig(t)
	got := rig.everyText(t, RoutedMountPath+"?kbs=kb-old,kb-b,gone")
	for what, want := range map[string]string{
		"refusal/mounted-not-bound": `kb "kb-c" is mounted on this server but is not part of this connection`,
		"refusal/unknown":           `kb "gone" is named by this connection's URL`,
		"refusal/not-available":     fmt.Sprintf("kb %q is not available on this connection", "nope"),
		"prefixed-name":             "Restart your agent session to load the new tool list",
	} {
		if !strings.Contains(got[what], want) {
			t.Errorf("%s = %.300s, want %q", what, got[what], want)
		}
	}
}

// A generic connection that names a KB it cannot read gets the text of a name
// that does not exist, byte for byte but for the name: no operator, no restart,
// nothing that says the KB exists.
func TestGenericNotAvailableIsNeutralForAnUnreadableKB(t *testing.T) {
	t.Parallel()
	path := RoutedMountPath + "?kbs=kb-old,kb-b,gone"
	missing := newOperatorTextRig(t).everyText(t, path)["refusal/not-available"]
	want := fmt.Sprintf("kb %q is not available on this connection — allowed: %s. Use one of the allowed KBs.", "nope", allowedOf(t, missing))
	if missing != want {
		t.Errorf("generic not-available text = %q, want %q", missing, want)
	}
	// kb-c is mounted but the token holds no grant on it.
	rig := newOperatorTextRigFor(t, "kb-a", "kb-b")
	unreadable := aliasCall(t, rig.handler, path, "concept_read", map[string]any{"kb": "kb-c", "id": "x"}).Content[0].Text
	if got := strings.Replace(unreadable, `"kb-c"`, `"nope"`, 1); got != missing {
		t.Errorf("an unreadable KB is told %q, a missing one %q", unreadable, missing)
	}
}

// allowedOf returns the allowed list of a not-available text.
func allowedOf(t *testing.T, text string) string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "allowed: ")
	if !ok {
		t.Fatalf("no allowed list in %q", text)
	}
	list, _, _ := strings.Cut(rest, ". Use one")
	return list
}
