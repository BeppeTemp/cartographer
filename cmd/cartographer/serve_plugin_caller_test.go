package main

import (
	"context"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// callerOf reads the call's principal: its id, its kind (human by default)
// and never the token behind a proxied person.
func TestCallerOfNamesThePrincipal(t *testing.T) {
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "ana", Via: "proxy-tok"})
	got := callerOf(ctx)
	if got["id"] != "ana" || got["kind"] != "human" || got["client"] != "" || len(got) != 3 {
		t.Fatalf("callerOf = %v", got)
	}
	ctx = auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "bot", Kind: auth.KindClient})
	if got := callerOf(ctx); got["kind"] != "client" {
		t.Fatalf("callerOf = %v", got)
	}
	if got := callerOf(context.Background()); got != nil {
		t.Fatalf("no principal: callerOf = %v, want nil", got)
	}
}

// An export sees the caller of the call that reached it, under its own
// permissions.kb: a dependency pinned without it is refused.
func TestAnExportReadsTheSameCaller(t *testing.T) {
	const dep = "def who(a):\n    return kb.caller()[\"id\"]\n\nexport(\"who\", who, \"Who.\")\n"
	const app = "def with_kb(a):\n    return plugins.call(\"kb-svc\", \"who\")\n\ndef without(a):\n    return plugins.call(\"net-svc\", \"who\")\n\n" +
		"tool(\"with_kb\", with_kb, \"w\")\ntool(\"without\", without, \"o\")\n"
	tools := serveSvcs(t,
		svc{name: "kb-svc", version: "1.0.0", perms: "      kb: read\n", script: dep, kbs: []string{"docs"}},
		svc{name: "net-svc", version: "1.0.0", perms: "      net: [a.example.org]\n", script: dep, kbs: []string{"docs"}},
		svc{name: "app-svc", version: "1.0.0", perms: "      kb: read\n", depends: "  kb-svc: \">=1.0.0\"\n  net-svc: \">=1.0.0\"\n", script: app, kbs: []string{"docs"}},
	)
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "ana"})
	run := func(name string) (string, error) {
		for _, tool := range pluginToolsFor(tools, "docs") {
			if tool.ServedName() == name {
				return tool.Run(ctx, []byte(`{}`), &probeKB{})
			}
		}
		t.Fatalf("%s is not served", name)
		return "", nil
	}
	if out, err := run("app_svc_with_kb"); err != nil || !strings.Contains(out, "ana") {
		t.Errorf("an export with permissions.kb: %q %v", out, err)
	}
	if out, err := run("app_svc_without"); err == nil || !strings.Contains(err.Error(), "permissions.kb") {
		t.Errorf("an export without permissions.kb: %q %v", out, err)
	}
}
