package mcpserver

import (
	"strings"
	"testing"
)

// The rest of the read tools: governance, work, services, artifacts, sync.
// The arguments reach the hidden page where the tool takes an id. A failing
// row is a defect of the tool: report it, never exempt it.
//
// A tool of the whole-KB class (resourceWhole, policy.go:105) refuses a partial
// reader before its handler runs (policy.go:159-166): its row is `refused`, so
// it is not counted as a content view, and the two worlds must give the same
// refusal. The others are content views and carry `reads`, the text of the
// visible counterpart that proves the answer is not empty.
var derivedToolRestRows = []derivedViewRow{
	{name: "lint", request: `{}`, refused: true},
	{name: "lint", request: `{"scope":"visible"}`, refused: true},
	{name: "validate", request: `{}`, refused: true},
	{name: "gate_check", request: `{"changed_ids":["visible/alpha"]}`, refused: true},
	{name: "gate_check", request: `{"changed_ids":["{hidden}"]}`, refused: true},
	{name: "kb_status", request: `{}`, reads: `"access"`},
	{name: "secret_list", request: `{}`, refused: true},
	{name: "kb_review", request: `{}`, refused: true},
	{name: "kb_review", request: `{"limit":1}`, refused: true},
	{name: "work_list", request: `{}`, reads: `"entries":[{`},
	{name: "work_list", request: `{"limit":1}`, reads: `"entries":[{`},
	{name: "dashboard_list", request: `{}`, reads: "main"},
	{name: "dashboard_get", request: `{"name":"main"}`, reads: `"widgets":[{`},
	{name: "conflicts_list", request: `{}`, refused: true},
	{name: "source_list", request: `{}`, reads: `[{"id":"`},
	{name: "source_list", request: `{"status":"*","limit":1}`, reads: `[{"id":"`},
	{name: "skill_list", request: `{}`, refused: true},
	{name: "service_get", request: `{"service_id":"visible/svc"}`, reads: "Visible service"},
	{name: "service_get", request: `{"service_id":"{hiddensvc}"}`},
	{name: "service_list", request: `{}`, reads: "visible/svc"},
	{name: "artifact_list", request: `{}`, refused: true},
	{name: "artifact_read", request: `{"path":"skills/none/SKILL.md"}`, refused: true},
	{name: "template_list", request: `{}`, refused: true},
	{name: "preset_list", request: `{}`, refused: true},
	{name: "sync_status", request: `{}`, refused: true},
	{name: "sync_check", request: `{}`, refused: true},
	{name: "sync_pull", request: `{}`, refused: true},
	// kb_guide reads the KB's skills and directives, never a page: a row anyway.
	{name: "kb_guide", request: `{}`},
}

// AC-caller-access-6: the kb_status row, a scoped caller's answer is the same
// with and without the pages it cannot read.
//
// AC-derived-view-confidentiality-9: each row answers the two callers with
// bytes identical to the world without the hidden pages.
func TestDerivedViews_RestToolsLeaveNoTrace(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			with := buildConfidentialityWorld(t, reader, true, false)
			without := buildConfidentialityWorld(t, reader, false, false)
			for _, row := range derivedToolRestRows {
				args := toolArgs(row, reader, "")
				codeA, bodyA := with.callTool(t, row.name, args)
				codeB, bodyB := without.callTool(t, row.name, args)
				if msg := compareViews(row.compare, false, codeA, bodyA, codeB, bodyB); msg != "" {
					t.Errorf("%s %s: a trace of a hidden page\n%s", row.name, row.request, msg)
				}
				// A row is not vacuous: a refused row is refused in both
				// worlds, any other succeeds in one at least, and reads shows
				// the visible counterpart in the world without the hidden pages.
				switch {
				case row.refused && (!strings.Contains(bodyA, denyNeedsWholeKB) || !strings.Contains(bodyB, denyNeedsWholeKB)):
					t.Errorf("%s %s: the answer is not the %s refusal (%d, %d): %s", row.name, row.request, denyNeedsWholeKB, codeA, codeB, bodyA)
				case row.refused && (codeA == 200 || codeB == 200):
					t.Errorf("%s %s: a partial reader was served (%d, %d), the row says refused", row.name, row.request, codeA, codeB)
				case !row.refused && !strings.Contains(row.request, "{hidden") && codeA != 200 && codeB != 200:
					t.Errorf("%s %s: answers an error in both worlds, so it compares nothing: %s", row.name, row.request, bodyB)
				case row.reads != "" && !strings.Contains(bodyB, row.reads):
					t.Errorf("%s %s: the answer lacks %q, so it compares nothing: %s", row.name, row.request, row.reads, bodyB)
				}
			}
		})
	}
}

// A row must not exercise a `tool:param` that classifiedLater still waits for:
// the entry would be stale, and the parameter checked by nothing it names.
func TestDerivedViews_ClassifiedLaterIsNotExercised(t *testing.T) {
	t.Parallel()
	rows := append(append([]derivedViewRow{}, derivedToolRows...), derivedToolRestRows...)
	for name := range classifiedLater {
		tool, param, ok := strings.Cut(name, ":")
		if !ok {
			continue
		}
		for _, row := range rows {
			if row.name == tool && strings.Contains(row.request, `"`+param+`"`) {
				t.Errorf("row %s %s exercises %s, still in classifiedLater: remove the entry", row.name, row.request, name)
			}
		}
	}
}

// AC-derived-view-confidentiality-8: with the last change of the chain landed,
// every route and read-only tool is a row or an exemption (the two guards), and
// what classifiedLater still holds waits for a change outside the chain.
func TestDerivedViews_ClassifiedLaterWaitsOnlyForOutsideChanges(t *testing.T) {
	t.Parallel()
	for name, e := range classifiedLater {
		slug := e.slug
		if strings.HasPrefix(slug, "derived-view-") {
			t.Errorf("%s waits for %s, a change of this chain that has landed", name, slug)
		}
	}
}
