package lint

import "testing"

// AC-secrets-run-6 (lint half): mcp_shell_command is an observation about an
// artifact file, whole-KB only; a descriptor without a shell string is quiet,
// and an invalid one is mcp_invalid's.
func TestMCPShellObservationItem(t *testing.T) {
	t.Parallel()
	k, path := obsFixtures["mcp_shell_command"](t)
	writeFile(t, k.Root, "mcp/plain.json", `{"type":"stdio","command":"srv","args":["-c","cfg"]}`)
	writeFile(t, k.Root, "mcp/http.json", `{"type":"http","url":"https://example.com/mcp"}`)
	writeFile(t, k.Root, "mcp/broken.json", `{"type":"stdio"`)
	var got []ReviewItem
	for _, it := range itemsOf(review(t, k), ReviewObservation) {
		if it.Check == "mcp_shell_command" {
			got = append(got, it)
		}
	}
	if len(got) != 1 {
		t.Fatalf("items = %+v", got)
	}
	if got[0].Artifact != path || len(got[0].Concepts) != 0 || !got[0].wholeGraph {
		t.Errorf("item = %+v", got[0])
	}
	if kept := FilterReview(got, func(string) bool { return true }, false); len(kept) != 0 {
		t.Error("a partial-scope caller received an artifact item")
	}
}
