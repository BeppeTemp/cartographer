package mcpserver

import (
	"encoding/json"
	"testing"
	"time"
)

// kb_status.stale_count reads review_after like every other check: a plain
// date, an RFC 3339 value (its UTC day) and an unparseable value.
func TestKBStatusStaleCountReadsReviewAfterLikeLint(t *testing.T) {
	pinToday(t, time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	k, s, _ := missFixture(t)
	for name, v := range map[string]string{
		"plain-past":  "2026-05-20",
		"rfc-past":    "2026-05-20T09:00:00Z",
		"rfc-offset":  "2026-06-01T01:00:00+05:00",
		"plain-today": "2026-06-01",
		"rfc-today":   "2026-06-01T09:00:00Z",
		"rfc-future":  "2026-06-02T09:00:00Z",
		"garbage":     "soon",
	} {
		writeTestFile(t, k.DataRoot(), "stale/"+name+".md", "---\ntype: Topic\ntitle: "+name+"\nreview_after: \""+v+"\"\n---\nBody.\n")
	}
	var m struct {
		StaleCount int `json:"stale_count"`
	}
	if err := json.Unmarshal([]byte(callOK(t, s, "kb_status", `{}`)), &m); err != nil {
		t.Fatal(err)
	}
	// plain-past, rfc-past and rfc-offset (2026-05-31 UTC).
	if m.StaleCount != 3 {
		t.Errorf("stale_count = %d, want 3", m.StaleCount)
	}
}
