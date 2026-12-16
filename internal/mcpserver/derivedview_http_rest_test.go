package mcpserver

import (
	"strings"
	"testing"
)

// The remaining HTTP views: lists, work, status, administration. The contract
// and the worlds are in derivedview_harness_test.go. The fixture's hidden pages
// carry an unchecked item, which the work view lists. A failing row is a defect
// of that view: report it, never exempt it.
//
// refused rows match what the handler does for a partial reader: journal
// (uiapi_reference.go:643), status (uiapi_home.go:137) and revision
// (uiapi_home.go:201) need WholeVisible, audit needs an admin.
//
// Not rows here: the journal and the sources are not in the fixture (the
// journal is served to a reader of the whole KB only, so a partial reader gets
// the refusal in both worlds, which its row pins).
var derivedRestRows = []derivedViewRow{
	{name: "/kbs", request: "/kbs"},
	{name: "/kb-map", request: "/kb-map"},
	{name: "/kbs/{kb}/work", request: "/kbs/{kb}/work"},
	{name: "/kbs/{kb}/sources", request: "/kbs/{kb}/sources"},
	{name: "/kbs/{kb}/sources", request: "/kbs/{kb}/sources?status=*&limit=1"},
	{name: "/kbs/{kb}/services", request: "/kbs/{kb}/services"},
	{name: "/kbs/{kb}/conflicts", request: "/kbs/{kb}/conflicts"},
	{name: "/kbs/{kb}/feeds", request: "/kbs/{kb}/feeds"},
	{name: "/kbs/{kb}/journal", request: "/kbs/{kb}/journal", refused: true},
	{name: "/kbs/{kb}/status", request: "/kbs/{kb}/status", refused: true},
	{name: "/kbs/{kb}/revision", request: "/kbs/{kb}/revision", refused: true},
	{name: "/kbs/{kb}/dashboards", request: "/kbs/{kb}/dashboards"},
	{name: "/kbs/{kb}/dashboards/{name}", request: "/kbs/{kb}/dashboards/main"},
	{name: "/kbs/{kb}/maintenance/review", request: "/kbs/{kb}/maintenance/review"},
	{name: "/kbs/{kb}/maintenance/summary", request: "/kbs/{kb}/maintenance/summary"},
	{name: "/kbs/{kb}/components", request: "/kbs/{kb}/components"},
	{name: "/kbs/{kb}/surveyor-history", request: "/kbs/{kb}/surveyor-history"},
	{name: "/kbs/{kb}/artifacts", request: "/kbs/{kb}/artifacts"},
	{name: "/kbs/{kb}/artifact", request: "/kbs/{kb}/artifact?path=skills/none/SKILL.md"},
	{name: "/kbs/{kb}/placeholders", request: "/kbs/{kb}/placeholders"},
	{name: "/kbs/{kb}/secrets", request: "/kbs/{kb}/secrets"},
	{name: "/feedback/candidates", request: "/feedback/candidates"},
	{name: "/feedback/candidates/draft", request: "/feedback/candidates/draft?id=none"},
	// uiSettings (uiapi_settings.go:34) answers every reader the settings
	// template narrowed to the KBs it sees (names only, no page): a plain row.
	{name: "/settings", request: "/settings"},
	// uiAudit refuses a non-admin with the not-found answer (uiapi_reference.go:831).
	{name: "/kbs/{kb}/audit", request: "/kbs/{kb}/audit", refused: true},
}

// Exemptions, each checked against its handler: none reads a page of a KB.
var derivedRestExempt = map[string]string{
	"/whoami":                "no KB content: the caller's own permission rules",
	"/extensions":            "public by design: server-level plugin views and apps, no KB page",
	"/branding":              "public by design: the plugin branding, no KB page",
	"/branding/logo-light":   "public by design: a branding image",
	"/branding/logo-dark":    "public by design: a branding image",
	"/releases":              "public by design: release notes of the server",
	"/plugins/{plugin}/page": "no KB content: a capability URL for a plugin's static page files",
	"/tokens/last-use":       "no KB content: the token roster with its last audited use, admin only (404 to anyone else)",
}

// AC-derived-view-confidentiality-6: every route of this list is a row (bytes
// identical to the world without the hidden pages) or an exemption with a
// reason, and an admin-only route answers a partial reader the same refusal in
// both worlds.
func TestDerivedViews_HTTPRestLeavesNoTrace(t *testing.T) {
	t.Parallel()
	for _, reader := range confidentialityReaders {
		reader := reader
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			with := buildConfidentialityWorld(t, reader, true, false)
			without := buildConfidentialityWorld(t, reader, false, false)
			for _, row := range derivedRestRows {
				path := row.path(reader)
				codeA, bodyA := with.answer(t, path)
				codeB, bodyB := without.answer(t, path)
				if msg := compareViews(row.compare, false, codeA, bodyA, codeB, bodyB); msg != "" {
					t.Errorf("%s (%s): a trace of a hidden page\n%s", row.name, path, msg)
				}
				if row.refused && (codeA == 200 || strings.Contains(bodyA, reader.hidden)) {
					t.Errorf("%s: a partial reader got %d, want a refusal: %s", row.name, codeA, bodyA)
				}
			}
		})
	}
}
