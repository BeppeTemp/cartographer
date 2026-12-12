package mcpserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
)

// reachFixture mounts one KB of the session ("kb-a") and n reach KBs.
func reachFixture(t *testing.T, n int, aliases []config.KBAlias) (*viewFixture, []string) {
	t.Helper()
	reach := make([]string, n)
	for i := range reach {
		reach[i] = fmt.Sprintf("kb-r%02d", i)
	}
	return newViewFixtureWithBundle(t, skillbundle.FS, aliases, append([]string{"kb-a"}, reach...)...), reach
}

func reachQuery(reach []string) string {
	return "?readonly=" + strings.Join(reach, ",") + "&reach=" + strings.Join(reach, ",")
}

// AC-compact-reach-3: on a routed connection with one bound KB and 12 reach KBs
// the initialize guide is at most the guide of the one KB plus 700 bytes, and
// without the reach line (a server or client that has no reach) the same
// fixture is at least 2 KiB larger.
func TestGuide_ReachKBsAreOneLine(t *testing.T) {
	t.Parallel()
	f, reach := reachFixture(t, 12, nil)
	one := f.instructions(t, tokAdmin, RoutedMountPath+"?kbs=kb-a")
	with := f.instructions(t, tokAdmin, RoutedMountPath+reachQuery(reach))
	without := f.instructions(t, tokAdmin, RoutedMountPath+"?readonly="+strings.Join(reach, ","))
	t.Logf("one KB: %d bytes, with the reach line: %d, without: %d", len(one), len(with), len(without))
	if len(with) > len(one)+contract.MaxReachSentenceBytes {
		t.Errorf("the guide with 12 reach KBs is %d bytes, over the one-KB guide (%d) plus %d", len(with), len(one), contract.MaxReachSentenceBytes)
	}
	if len(without) < len(with)+2048 {
		t.Errorf("without the line the guide is %d bytes, want at least 2 KiB more than %d", len(without), len(with))
	}
	if n := strings.Count(with, "Maps:"); n != 1 {
		t.Errorf("only the bound KB has a map line, got %d:\n%s", n, with)
	}
	for _, n := range reach {
		if strings.Contains(with, "pass `kb: "+fmt.Sprintf("%q", n)+"`") {
			t.Errorf("reach KB %s has a routing paragraph", n)
		}
	}
	if !strings.Contains(with, `12 KBs are readable here, read-only`) || !strings.Contains(with, `"kb-r07" and 4 more.`) || strings.Contains(with, `"kb-r08"`) {
		t.Errorf("the line names 8 and counts 4:\n%s", with)
	}
	// An older server, or a client that sends no reach=, gets the guide it
	// always had.
	if strings.Contains(without, "KBs are readable here") || !strings.Contains(without, "pass `kb: \"kb-r00\"`") {
		t.Errorf("no reach, no line:\n%s", without)
	}
}

// A session with no KB of its own (every KB is reach) is guided as before.
func TestGuide_ReachWithoutAnAnchorIsTheLegacyGuide(t *testing.T) {
	t.Parallel()
	f, reach := reachFixture(t, 3, nil)
	path := RoutedMountPath + "?kbs=" + strings.Join(reach, ",") + "&readonly=" + strings.Join(reach, ",") + "&reach=" + strings.Join(reach, ",")
	got := f.instructions(t, tokAdmin, path)
	if strings.Contains(got, "KBs are readable here") || !strings.Contains(got, "pass `kb: \"kb-r00\"`") {
		t.Errorf("a session of reach KBs alone must get the legacy guide:\n%s", got)
	}
}

// AC-compact-reach-4: kb_guide of a reach KB still returns its routing
// paragraph and maps, and does not claim it was sent in initialize.
func TestKBGuide_OfAReachKBStaysWhole(t *testing.T) {
	t.Parallel()
	f, reach := reachFixture(t, 12, nil)
	path := RoutedMountPath + reachQuery(reach)
	res := f.call(t, tokAdmin, path, "kb_guide", map[string]any{"kb": "kb-r03"})
	if res.IsError {
		t.Fatalf("kb_guide: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, "pass `kb: \"kb-r03\"`") || !strings.Contains(text, "Maps:") {
		t.Errorf("a reach KB's guide must carry its routing paragraph and maps:\n%s", text)
	}
	if strings.Contains(text, "already sent in the `initialize`") {
		t.Errorf("a reach KB was not sent in initialize:\n%s", text)
	}
	own := f.call(t, tokAdmin, path, "kb_guide", map[string]any{"kb": "kb-a"})
	if !strings.Contains(own.Content[0].Text, "already sent in the `initialize`") {
		t.Errorf("the bound KB was sent in initialize:\n%s", own.Content[0].Text)
	}
}

// AC-compact-reach-5: with reach KBs the read-only sentence names only the
// read-only KBs that are not reach ones and says the reached ones are
// read-only; without reach KBs it is the sentence it always was.
func TestReadOnlyKBsSentence_Reach(t *testing.T) {
	t.Parallel()
	if got, want := readOnlyKBsSentence([]string{"kb-a", "kb-b"}, nil), "Read-only on this connection: kb-a, kb-b; the others are writable."; got != want {
		t.Errorf("without reach: %q, want %q", got, want)
	}
	got := readOnlyKBsSentence([]string{"kb-a", "kb-r00", "kb-r01"}, []string{"kb-r00", "kb-r01"})
	if want := "Read-only on this connection: kb-a and the KBs reached read-only; the others are writable."; got != want || strings.Contains(got, "kb-r0") {
		t.Errorf("one read-only KB of its own: %q", got)
	}
	if got := readOnlyKBsSentence([]string{"kb-r00"}, []string{"kb-r00"}); got != "The KBs reached read-only are read-only here; the others are writable." {
		t.Errorf("reach KBs alone: %q", got)
	}
	// Through the handshake of a provisioned connection.
	f, reach := reachFixture(t, 3, nil)
	got = instructionsOf(t, f.post(t, tokAdmin, RoutedMountPath+reachQuery(reach)+"&provisioned=1", initializeBody))
	if !strings.Contains(got, "The KBs reached read-only are read-only here; the others are writable.") || strings.Contains(got, "kb-r00") {
		t.Errorf("handshake: %q", got)
	}
	plain := instructionsOf(t, f.post(t, tokAdmin, RoutedMountPath+"?readonly=kb-r00&provisioned=1", initializeBody))
	if !strings.Contains(plain, "Read-only on this connection: kb-r00; the others are writable.") {
		t.Errorf("without reach the sentence is today's: %q", plain)
	}
}

// AC-compact-reach-6: a reach name outside the served set, or not read-only on
// the request, is ignored and never a 400; two requests that differ only in
// reach share one routed view.
func TestRoutedReach_IgnoredNamesAndSharedView(t *testing.T) {
	t.Parallel()
	f, reach := reachFixture(t, 2, []config.KBAlias{{From: "kb-old", To: "kb-r01"}})
	ro := "?readonly=" + strings.Join(reach, ",")
	for _, q := range []string{
		ro + "&reach=nope",
		ro + "&reach=",
		ro + "&reach=kb-a",            // served, but not read-only on this request
		ro + "&reach=kb-r00,%20,nope", // one valid name among junk
		ro + "&reach=kb-old",          // renamed: applied to its target
	} {
		if rr := f.post(t, tokAdmin, RoutedMountPath+q, initializeBody); rr.Code != 200 {
			t.Errorf("%s: status %d", q, rr.Code)
		}
	}
	got := f.instructions(t, tokAdmin, RoutedMountPath+ro+"&reach=kb-a,nope")
	if !strings.Contains(got, "pass `kb: \"kb-a\"`") || strings.Contains(got, "KBs are readable here") {
		t.Errorf("a name not read-only here, or unknown, is no reach KB:\n%s", got)
	}
	got = f.instructions(t, tokAdmin, RoutedMountPath+ro+"&reach=kb-old")
	if !strings.Contains(got, "1 KBs are readable here") || !strings.Contains(got, `"kb-r01"`) {
		t.Errorf("a renamed name is applied to its target:\n%s", got)
	}
	// The view is the one of the read-only names, never of reach.
	ctx := f.ctx(t, tokAdmin)
	a, _, _, _, err := f.multi.routedForReadOnly(ctx, nil, "", []string{strings.Join(reach, ",")}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, _, err := f.multi.routedForReadOnly(ctx, nil, "", []string{strings.Join(reach, ",")}, false)
	if err != nil || a != b {
		t.Errorf("one view expected, got %p and %p (err %v)", a, b, err)
	}
	if rr := f.post(t, tokAdmin, RoutedMountPath+ro+"&reach=kb-r00", initializeBody); rr.Header().Get(ReadonlyHeader) == "" {
		t.Error("the readonly confirmation must not depend on reach")
	}
	if len(routedReach(ctx)) != 0 {
		t.Error("reach rides the request, never the principal's context")
	}
}
