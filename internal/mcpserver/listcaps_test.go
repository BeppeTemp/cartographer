package mcpserver

import (
	"fmt"
	"strings"
	"testing"
)

// graph_neighbors cuts a large neighbourhood to its nearest pages (#2645).
func TestGraphNeighborsLimitKeepsTheNearestThenID(t *testing.T) {
	t.Parallel()
	files := map[string]string{"ops/root.md": "[a](b.md) [b](a.md) [c](far.md)\n", "ops/far.md": "[z](z.md)\n", "ops/z.md": "End.\n", "ops/a.md": "A\n", "ops/b.md": "B\n"}
	s := graphToolKB(t, files)
	text, isErr := callJSON(t, s, adminCtx, "graph_neighbors", `{"id":"ops/root","depth":3,"limit":3}`)
	if isErr {
		t.Fatal(text)
	}
	out := decodeJSON(t, text)
	var ids []string
	for _, raw := range out["neighbors"].([]interface{}) {
		ids = append(ids, raw.(map[string]interface{})["id"].(string))
	}
	if got := strings.Join(ids, ","); got != "ops/a,ops/b,ops/far" || out["truncated"] != true || out["total"].(float64) != 4 || out["count"].(float64) != 3 {
		t.Fatalf("got %s %v", got, out)
	}
	text, _ = callJSON(t, s, adminCtx, "graph_neighbors", `{"id":"ops/root","depth":3}`)
	if out := decodeJSON(t, text); out["truncated"] != nil || out["count"].(float64) != 4 {
		t.Fatalf("default must not truncate a small result: %v", out)
	}
}

func TestGraphNeighborsDefaultCapsALargeNeighbourhood(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	files := map[string]string{}
	for i := 0; i < defaultNeighborsLimit+5; i++ {
		fmt.Fprintf(&sb, "[x](n%03d.md)\n", i)
		files[fmt.Sprintf("ops/n%03d.md", i)] = "x\n"
	}
	files["ops/root.md"] = sb.String()
	s := graphToolKB(t, files)
	text, _ := callJSON(t, s, adminCtx, "graph_neighbors", `{"id":"ops/root"}`)
	out := decodeJSON(t, text)
	if out["count"].(float64) != defaultNeighborsLimit || out["truncated"] != true || out["total"].(float64) != defaultNeighborsLimit+5 {
		t.Fatalf("%v", out)
	}
}

// concept_list pages with offset/next_offset like work_list (#2645).
func TestConceptListOffsetPages(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		files["ops/"+n+".md"] = "---\ntype: Note\ntitle: " + n + "\n---\n"
	}
	s := graphToolKB(t, files)
	page := func(args string) (string, map[string]interface{}) {
		text, isErr := callJSON(t, s, adminCtx, "concept_list", args)
		if isErr {
			t.Fatal(text)
		}
		out := decodeJSON(t, text)
		var ids []string
		for _, raw := range out["results"].([]interface{}) {
			ids = append(ids, raw.(map[string]interface{})["id"].(string))
		}
		return strings.Join(ids, ","), out
	}
	ids, out := page(`{"scope":"ops","limit":2}`)
	if ids != "ops/a,ops/b" || out["next_offset"].(float64) != 2 || out["truncated"] != true {
		t.Fatalf("%s %v", ids, out)
	}
	ids, out = page(`{"scope":"ops","limit":2,"offset":2}`)
	if ids != "ops/c,ops/d" || out["next_offset"].(float64) != 4 || out["total"].(float64) != 5 {
		t.Fatalf("%s %v", ids, out)
	}
	ids, out = page(`{"scope":"ops","limit":2,"offset":4}`)
	if ids != "ops/e" || out["next_offset"] != nil || out["truncated"] != nil {
		t.Fatalf("%s %v", ids, out)
	}
	ids, out = page(`{"scope":"ops","offset":99}`)
	if ids != "" || out["next_offset"] != nil || out["count"].(float64) != 0 {
		t.Fatalf("%s %v", ids, out)
	}
}

// A limit above the maximum clamps to it; zero or negative means the default (#2645).
func TestGraphNeighborsLimitBounds(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	files := map[string]string{}
	for i := 0; i < maxNeighborsLimit+5; i++ {
		fmt.Fprintf(&sb, "[x](n%04d.md)\n", i)
		files[fmt.Sprintf("ops/n%04d.md", i)] = "x\n"
	}
	files["ops/root.md"] = sb.String()
	s := graphToolKB(t, files)
	for limit, want := range map[string]float64{"5000": maxNeighborsLimit, "-3": defaultNeighborsLimit, "0": defaultNeighborsLimit} {
		text, isErr := callJSON(t, s, adminCtx, "graph_neighbors", `{"id":"ops/root","limit":`+limit+`}`)
		if isErr {
			t.Fatal(text)
		}
		if out := decodeJSON(t, text); out["count"].(float64) != want || out["truncated"] != true {
			t.Fatalf("limit %s: %v", limit, out["count"])
		}
	}
}
