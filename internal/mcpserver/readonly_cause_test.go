package mcpserver

import (
	"strings"
	"testing"
)

// #2836: kb_guide of a KB the request reaches read-only is the read-only guide,
// and the read_only_kb refusal names the cause the request knows.
func TestKBGuide_ReadOnlyForAKBTheRequestReachesReadOnly(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	guide := func(path, kbArg string) string {
		res := f.call(t, tokAdmin, path, "kb_guide", map[string]any{"kb": kbArg})
		if res.IsError {
			t.Fatalf("kb_guide: %+v", res)
		}
		return res.Content[0].Text
	}
	writable := guide(RoutedMountPath, "kb-b")
	if !strings.Contains(writable, "concept_write") {
		t.Fatalf("the writable guide does not mention concept_write: the check below would prove nothing")
	}
	for _, path := range []string{
		RoutedMountPath + "?readonly=kb-b",
		RoutedMountPath + "?readonly=kb-b&reach=kb-b",
	} {
		got := guide(path, "kb-b")
		if got == writable {
			t.Errorf("%s: the guide of a read-only KB equals the writable one", path)
		}
		if strings.Contains(got, "concept_write") {
			t.Errorf("%s: invites concept_write", path)
		}
	}
	// The KB the request leaves writable keeps its guide.
	if got := guide(RoutedMountPath+"?readonly=kb-b", "kb-a"); got != guide(RoutedMountPath, "kb-a") {
		t.Errorf("a writable KB's guide changed")
	}
	if strings.Contains(writable, "read-only") && !strings.Contains(guide(RoutedMountPath+"?readonly=kb-b", "kb-b"), "read-only") {
		t.Errorf("read-only guide does not say so")
	}
}

func TestReadOnlyKBRefusal_NamesTheCause(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b", "kb-c")
	text := func(path, kbArg string) string {
		res := f.call(t, tokAdmin, path, "concept_write", writeArgs(kbArg))
		if !res.IsError || !strings.Contains(res.Content[0].Text, denyReadOnlyKB) {
			t.Fatalf("write = %+v, want %s", res, denyReadOnlyKB)
		}
		return res.Content[0].Text
	}
	path := RoutedMountPath + "?readonly=kb-b,kb-c&reach=kb-b"
	reached := text(path, "kb-b")
	if !strings.Contains(reached, "subtree") || strings.Contains(reached, "access: read") {
		t.Errorf("reached KB refusal: %s", reached)
	}
	set := text(path, "kb-c")
	if !strings.Contains(set, "access: read") || strings.Contains(set, "subtree") {
		t.Errorf("client read-only refusal: %s", set)
	}
	for _, other := range []string{"kb-a", "kb-c"} {
		if strings.Contains(reached, other) {
			t.Errorf("refusal names %s: %s", other, reached)
		}
	}
	// Every KB read-only (the all-KBs mode) names the cause too.
	all := RoutedMountPath + "?readonly=kb-a,kb-b&kbs=kb-a,kb-b&reach=kb-b"
	if got := text(all, "kb-b"); !strings.Contains(got, "subtree") {
		t.Errorf("all-KBs mode: %s", got)
	}
}
