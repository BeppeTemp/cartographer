package mcpserver

import (
	"strings"
	"testing"
)

// #2483: a Contradiction with a missing or empty resolution_status is open for
// kb_status and work_list (one rule, kb.IsOpenResolution); the gate warns about
// it and passes, and only an explicit "open" blocks.
func TestContradictionWithoutStatusIsOpenEverywhereButBlocksOnlyWhenExplicit(t *testing.T) {
	t.Parallel()
	c := func(status string) string {
		return "---\ntype: Contradiction\ntitle: C\ninvolves: [ops/x]\ncontradiction_kind: factual\n" + status + "---\nBody.\n"
	}
	cases := []struct {
		name, status  string
		blocks, warns bool
	}{
		{"missing", "", false, true},
		{"empty", "resolution_status: \"\"\n", false, true},
		{"bare", "resolution_status:\n", false, true},
		{"open", "resolution_status: open\n", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := graphToolKBWithKB(t, map[string]string{
				"ops/x.md": "x\n",
				"ops/c.md": c(tc.status),
			})
			for _, args := range []string{`{"changed_ids":["ops/x"]}`, `{}`} {
				out := decodeJSON(t, mustText(t, s, "gate_check", args))
				blockers, _ := out["gate_blockers"].([]interface{})
				if (len(blockers) == 1) != tc.blocks {
					t.Errorf("gate_check %s: blockers %v, want blocks=%v", args, blockers, tc.blocks)
				}
				w := strings.Join(gateWarnings(t, s, args), " ")
				if strings.Contains(w, "ops/c.md") != tc.warns || (tc.warns && !strings.Contains(w, "concept_patch")) {
					t.Errorf("gate_check %s: warnings %q, want warns=%v", args, w, tc.warns)
				}
			}
			cg := decodeJSON(t, mustText(t, s, "commit_gate", `{"changed_ids":["ops/x"]}`))
			if (cg["pass"] == false) != tc.blocks {
				t.Errorf("commit_gate pass=%v, want blocks=%v", cg["pass"], tc.blocks)
			}
			if _, has := cg["warnings"]; has != tc.warns {
				t.Errorf("commit_gate warnings present=%v, want %v", has, tc.warns)
			}
			st := decodeJSON(t, mustText(t, s, "kb_status", `{}`))
			if st["open_contradictions"] != float64(1) {
				t.Errorf("kb_status open_contradictions = %v, want 1", st["open_contradictions"])
			}
			wl := decodeJSON(t, mustText(t, s, "work_list", `{}`))
			br, _ := wl["by_reason"].(map[string]interface{})
			if br["contradiction"] != float64(1) {
				t.Errorf("work_list by_reason = %v, want contradiction 1", wl["by_reason"])
			}
		})
	}
}

// #2483: contradiction_report reads the status like the other readers: missing,
// empty and bare are "open"; a non-string value is closed ("invalid") and the
// gate, kb_status and work_list agree.
func TestContradictionReportAndNonStringStatus(t *testing.T) {
	t.Parallel()
	c := func(status string) string {
		return "---\ntype: Contradiction\ntitle: C\ninvolves: [ops/x]\ncontradiction_kind: factual\n" + status + "---\nBody.\n"
	}
	s, _ := graphToolKBWithKB(t, map[string]string{
		"ops/x.md":       "x\n",
		"ops/c-miss.md":  c(""),
		"ops/c-empty.md": c("resolution_status: \"\"\n"),
		"ops/c-bare.md":  c("resolution_status:\n"),
		"ops/c-num.md":   c("resolution_status: [a, b]\n"),
	})
	open := mustText(t, s, "contradiction_report", `{"status":"open"}`)
	for _, id := range []string{"c-miss", "c-empty", "c-bare"} {
		if !strings.Contains(open, "ops/"+id) {
			t.Errorf("report status=open lacks %s: %s", id, open)
		}
	}
	if strings.Contains(open, "ops/c-num") {
		t.Errorf("a non-string status is listed as open: %s", open)
	}
	if all := mustText(t, s, "contradiction_report", `{"status":"*"}`); !strings.Contains(all, "invalid") {
		t.Errorf("non-string status not reported as invalid: %s", all)
	}
	st := decodeJSON(t, mustText(t, s, "kb_status", `{}`))
	if st["open_contradictions"] != float64(3) {
		t.Errorf("kb_status open_contradictions = %v, want 3", st["open_contradictions"])
	}
	wl := decodeJSON(t, mustText(t, s, "work_list", `{}`))
	if br, _ := wl["by_reason"].(map[string]interface{}); br["contradiction"] != float64(3) {
		t.Errorf("work_list by_reason = %v, want contradiction 3", wl["by_reason"])
	}
}

// A gap without a status is open work but never blocks and never warns.
func TestGapWithoutStatusNeverWarns(t *testing.T) {
	t.Parallel()
	s, _ := graphToolKBWithKB(t, map[string]string{
		"ops/x.md": "x\n",
		"ops/g.md": "---\ntype: Contradiction\ntitle: G\ninvolves: [ops/x]\ncontradiction_kind: open_question\n---\nBody.\n",
	})
	for _, args := range []string{`{"changed_ids":["ops/x"]}`, `{}`} {
		if w := gateWarnings(t, s, args); len(w) != 0 {
			t.Errorf("gate_check %s: gap warned: %v", args, w)
		}
	}
	cg := decodeJSON(t, mustText(t, s, "commit_gate", `{"changed_ids":["ops/x"]}`))
	if _, has := cg["warnings"]; has || cg["pass"] != true {
		t.Errorf("commit_gate on a gap: %v", cg)
	}
}
