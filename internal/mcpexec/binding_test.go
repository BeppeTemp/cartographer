package mcpexec

import (
	"context"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const (
	httpHeaderDesc = `{"type":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${secret:services/svc#TOKEN}"}}`
	httpEnvDesc    = `{"type":"stdio","command":"srv","env":{"A":"${secret:services/svc#TOKEN}","B":"${secret:services/svc#OTHER}"}}`
)

// The approval binds where each cited name points: a launch whose targets
// differ from the approved ones is refused, for every descriptor shape and
// placement, and no value reaches the caller.
func TestResolveRefusesChangedSecretTarget(t *testing.T) {
	for name, desc := range map[string]string{"stdio env": stdioDesc, "stdio two env": httpEnvDesc, "http header": httpHeaderDesc} {
		d := newDeps(desc)
		d.secrets["services/svc#OTHER"] = "other-value"
		d.binding = bindingOf(desc)
		if _, err := Resolve(context.Background(), d, "kb-a/svc"); err != nil {
			t.Fatalf("%s: approved targets: %v", name, err)
		}
		d.targets = map[string]string{"services/svc#TOKEN": "secrets/elsewhere.sops.yaml#/root"}
		l, err := Resolve(context.Background(), d, "kb-a/svc")
		if err == nil || !strings.Contains(err.Error(), "secret references changed; approve again") {
			t.Fatalf("%s: repointed name: err=%v", name, err)
		}
		if l != nil || strings.Contains(err.Error(), planted) {
			t.Fatalf("%s: a launch or a value escaped the refusal", name)
		}
	}
}

// A hook target and a changed kind of target are targets like any other.
func TestResolveRefusesHookTargetChange(t *testing.T) {
	d := newDeps(httpHeaderDesc)
	d.targets = map[string]string{"services/svc#TOKEN": "hook:vault/main#kv/prod"}
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("sops target replaced by a hook target was accepted")
	}
	d.binding = contract.SecretBinding(map[string]string{"services/svc#TOKEN": "hook:vault/main#kv/prod"})
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err != nil {
		t.Fatalf("approved hook target: %v", err)
	}
	d.targets = map[string]string{"services/svc#TOKEN": "hook:vault/main#kv/other"}
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil {
		t.Fatal("another hook key was accepted")
	}
}

// An approval recorded without a binding does not pass a descriptor that
// cites secrets: it needs one new approval.
func TestResolveRefusesApprovalWithoutBinding(t *testing.T) {
	d := newDeps(stdioDesc)
	d.binding = ""
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil || !strings.Contains(err.Error(), "approved before secret references were bound; approve again with `cartographer approve mcp svc --kb kb-a`") || strings.Contains(err.Error(), "changed") {
		t.Fatalf("pre-binding approval: %v", err)
	}
}

// A new value behind the same target is not a change: rotation needs no approval.
func TestResolveKeepsApprovalWhenOnlyTheValueRotates(t *testing.T) {
	d := newDeps(stdioDesc)
	d.secrets["services/svc#TOKEN"] = "rotated-value"
	l, err := Resolve(context.Background(), d, "kb-a/svc")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := envOf(l, "API_TOKEN"); v != "rotated-value" {
		t.Fatalf("token = %q", v)
	}
}

// A descriptor with no secret reference needs no binding.
func TestResolveWithoutSecretRefsNeedsNoBinding(t *testing.T) {
	d := newDeps(`{"type":"stdio","command":"srv","env":{"HOSTV":"${HOST_VAR}"}}`)
	d.binding = ""
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err != nil {
		t.Fatal(err)
	}
}

// A server that does not answer targets cannot bind an approval: refused.
func TestResolveRefusesServerWithoutTargets(t *testing.T) {
	d := newDeps(stdioDesc)
	d.legacyAnswer = true
	if _, err := Resolve(context.Background(), d, "kb-a/svc"); err == nil || !strings.Contains(err.Error(), "update the server") {
		t.Fatalf("old server: %v", err)
	}
}

func TestTargetsReturnsTargetsWithoutValues(t *testing.T) {
	d := newDeps(httpEnvDesc)
	d.secrets["services/svc#OTHER"] = "other-value"
	spec, _ := contract.ParseMCPServerSpec("svc", []byte(httpEnvDesc))
	got, err := Targets(context.Background(), d, "kb-a", spec.SecretRefList())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["services/svc#TOKEN"] != defaultTarget("services/svc#TOKEN") {
		t.Fatalf("targets = %v", got)
	}
	if contract.SecretBinding(got) != bindingOf(httpEnvDesc) {
		t.Fatal("binding of the shown targets differs from the one the launcher computes")
	}
}

// A slug or KB a shell would read is described, never printed as a command.
func TestApproveCommandPrintsOnlyPlainWords(t *testing.T) {
	if got := approveCommand("kb-a", "svc"); got != "`cartographer approve mcp svc --kb kb-a`" {
		t.Errorf("plain: %q", got)
	}
	for _, c := range [][2]string{{"kb-a", "x;id"}, {"k$(id)", "svc"}, {"kb a", "svc"}, {"-kb", "svc"}, {"kb-a", "-x"}} {
		if got := approveCommand(c[0], c[1]); strings.Contains(got, c[1]+" --kb") || !strings.Contains(got, "no command is printed") {
			t.Errorf("approveCommand(%q) = %q", c, got)
		}
	}
	d := newDeps(stdioDesc)
	d.binding = ""
	d.approved = hashOf("x;id", stdioDesc)
	_, err := Resolve(context.Background(), d, "kb-a/x;id")
	if err == nil || strings.Contains(err.Error(), "approve mcp x;id") {
		t.Errorf("error: %v", err)
	}
}
