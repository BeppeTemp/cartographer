package mcpserver

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// D-new-compact-agent-start: the guide of `initialize` names at most
// contract.MaxGuideKBs KBs and one sentence for the rest.

func capNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("kb-%03d", i)
	}
	return names
}

// AC-compact-agent-start-3, AC-compact-agent-start-5: the first 50 by name are
// rendered, the others are one sentence with the count of the KBs the caller
// reads (a token that reads 55 of 60 gets "5 more"), a KB past the cap has its
// instructions.md unsent, and a KB the caller cannot read is never named.
func TestGuide_CapsTheKBsAndCountsOnlyTheReadableOnes(t *testing.T) {
	t.Parallel()
	names := capNames(60)
	f := newViewFixtureWithBundle(t, skillbundle.FS, nil, names...)
	for _, n := range names {
		writeInstructions(t, f, n, "Curated rules of "+n+".\n")
	}
	// A token reading 55 of the 60: the last five are the ones it cannot read.
	var scopes []auth.KBScope
	for _, n := range names[:55] {
		scopes = append(scopes, auth.KBScope{KB: n})
	}
	f.store = auth.NewScopedTokenStore([]auth.ScopedToken{
		{Token: tokAdmin, Policy: auth.Policy{Admin: true}},
		{Token: tokRO, Scopes: scopes},
	})
	f.handler = f.store.Middleware(f.multi.Handler())

	got := f.instructions(t, tokRO, RoutedMountPath)
	for _, n := range names[:contract.MaxGuideKBs] {
		if !strings.Contains(got, fmt.Sprintf("pass `kb: %q`", n)) || !strings.Contains(got, "Curated rules of "+n+".") {
			t.Fatalf("%s is within the cap and must be rendered whole", n)
		}
	}
	for _, n := range names[contract.MaxGuideKBs:] {
		if strings.Contains(got, n) {
			t.Errorf("%s is past the cap or unreadable and must not be named", n)
		}
	}
	if want := contract.MoreKBsSentence(5); !strings.Contains(got, strings.TrimRight(want, "\n")) {
		t.Errorf("want the sentence for 5 more KBs, got:\n%s", got)
	}
	if strings.Count(got, "Operational instructions:") != 1 {
		t.Errorf("the bullets appear once:\n%s", got)
	}

	// The admin reads all 60: ten more.
	adm := f.instructions(t, tokAdmin, RoutedMountPath)
	if !strings.Contains(adm, strings.TrimRight(contract.MoreKBsSentence(10), "\n")) {
		t.Errorf("want the sentence for 10 more KBs:\n%s", adm)
	}
	if strings.Contains(adm, "Curated rules of kb-050.") {
		t.Error("the instructions.md of a KB past the cap was sent")
	}
}

// AC-compact-agent-start-6, AC-compact-agent-start-7: a KB past the cap is
// reached by kb_guide with its name, whole and with its curated text; a call
// naming no kb is refused with every name; and the `kb` description is fixed,
// names no KB and points at those two routes.
func TestGuide_KBPastTheCapIsReachedOnDemand(t *testing.T) {
	t.Parallel()
	names := capNames(60)
	f := newViewFixtureWithBundle(t, skillbundle.FS, nil, names...)
	writeInstructions(t, f, "kb-055", "Curated rules of kb-055.\n")

	res := f.call(t, tokAdmin, RoutedMountPath, "kb_guide", map[string]any{"kb": "kb-055"})
	if res.IsError {
		t.Fatalf("kb_guide: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, "Curated rules of kb-055.") || !strings.Contains(text, "Operational instructions:") {
		t.Errorf("kb_guide of a KB past the cap must return its whole guide:\n%s", text)
	}
	if strings.Contains(text, "already sent in the `initialize`") {
		t.Errorf("a KB past the cap was not sent in initialize:\n%s", text)
	}
	inCap := f.call(t, tokAdmin, RoutedMountPath, "kb_guide", map[string]any{"kb": "kb-001"})
	if !strings.Contains(inCap.Content[0].Text, "already sent in the `initialize`") {
		t.Errorf("a KB within the cap was sent in initialize:\n%s", inCap.Content[0].Text)
	}

	refused := f.call(t, tokAdmin, RoutedMountPath, "search", map[string]any{"query": "x"})
	if !refused.IsError {
		t.Fatal("a routed call with no kb must be refused")
	}
	for _, n := range []string{"kb-000", "kb-059"} {
		if !strings.Contains(refused.Content[0].Text, n) {
			t.Errorf("the refusal must name every KB, lacks %s: %s", n, refused.Content[0].Text)
		}
	}

	for _, route := range []string{"kb_guide", "without `kb`", "instructions"} {
		if !strings.Contains(routedKBDescription, route) {
			t.Errorf("the kb description must point at %q: %s", route, routedKBDescription)
		}
	}
	if strings.Contains(routedKBDescription, "kb-0") {
		t.Error("the kb description names a KB")
	}
	if rr := f.post(t, tokAdmin, RoutedMountPath, toolsListBody); rr.Code != http.StatusOK {
		t.Fatalf("tools/list: %d", rr.Code)
	}
}

// AC-compact-agent-start-11: the docs say the cap and that it is not a setting.
func TestDocsStateTheGuideCap(t *testing.T) {
	t.Parallel()
	want := fmt.Sprintf("%d", contract.MaxGuideKBs)
	for _, f := range []string{"control-plane.md", "configurator.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", f))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, "at most "+want+" KBs") && !strings.Contains(text, "first "+want+" the caller reads") {
			t.Errorf("docs/%s does not state the cap of %s KBs", f, want)
		}
		if !strings.Contains(text, "not a setting") {
			t.Errorf("docs/%s does not say the cap is not a setting", f)
		}
	}
}

// A name in the routed set that no mount resolves takes no place among the
// rendered ones (connectionGuide skips it), and a KB outside the readable set
// was not sent.
func TestSentInInitialize_StaleNameAndUnreadableKB(t *testing.T) {
	t.Parallel()
	names := capNames(contract.MaxGuideKBs + 1)
	f := newViewFixture(t, nil, names...)
	ms := kb.NewMounts(f.kbs, names, nil)
	for _, k := range f.kbs {
		k.SetMounts(ms)
	}
	// "kb-000-ghost" sorts first; counted, it would push kb-049 past the cap.
	ctx := withRoutedSet(f.ctx(t, tokAdmin), append([]string{"kb-000-ghost"}, names...))
	k := f.kbs["kb-049"]
	if !sentInInitialize(ctx, k, "kb-049") {
		t.Error("a stale name took a place: kb-049 was rendered")
	}
	if sentInInitialize(ctx, f.kbs["kb-050"], "kb-050") {
		t.Error("kb-050 is the 51st and was not sent")
	}
	if sentInInitialize(ctx, k, "not-in-the-set") {
		t.Error("a name outside the readable set was not sent")
	}
}
