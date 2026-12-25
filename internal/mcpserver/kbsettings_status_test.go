package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// D746: kb_status says where a gate comes from, and and the entries of the file that were left out.
func TestKBStatus_ReportsKBSettingsAndFindings(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	k.SetSettingsInfo(kb.SettingsInfo{
		Present:  true,
		FromKB:   []string{"usage_stale_days"},
		Findings: []string{"write_gate: removed setting, ignored"},
	})
	res, err := s.Tools()["kb_status"].Handler(authLocalContext(), json.RawMessage(`{}`))
	if err != nil || res.IsError {
		t.Fatalf("kb_status = %+v, %v", res, err)
	}
	var out struct {
		Capabilities map[string]KBCapability `json:"capabilities"`
		Findings     []string                `json:"settings_findings"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if c := out.Capabilities["mount"]; c.State == "" {
		t.Errorf("mount = %+v", c)
	}
	if len(out.Findings) != 1 {
		t.Errorf("findings=%v", out.Findings)
	}

	// A KB with no settings.yaml reports nothing new.
	k.SetSettingsInfo(kb.SettingsInfo{})
	res, _ = s.Tools()["kb_status"].Handler(authLocalContext(), json.RawMessage(`{}`))
	var plain map[string]json.RawMessage
	_ = json.Unmarshal([]byte(res.Content[0].Text), &plain)
	if _, ok := plain["settings_findings"]; ok {
		t.Error("settings_findings present for a KB without settings.yaml")
	}
}

// kb_status reports the effective language, and the finding of an invalid value.
// AC-search-stopwords-4
func TestKBStatus_ReportsLanguage(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	status := func() (out struct {
		Language string   `json:"language"`
		Findings []string `json:"settings_findings"`
	}) {
		res, err := s.Tools()["kb_status"].Handler(authLocalContext(), json.RawMessage(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("kb_status = %+v, %v", res, err)
		}
		if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := status().Language; got != "en" {
		t.Errorf("default language = %q, want en", got)
	}
	k.SetPolicy(kb.Policy{Language: "pt"})
	if got := status().Language; got != "pt" {
		t.Errorf("language = %q, want pt", got)
	}
	_, bad, err := kb.ParseSettings([]byte("language: italian\n"))
	if err != nil || len(bad) != 1 {
		t.Fatalf("bad = %v, %v", bad, err)
	}
	k.SetPolicy(kb.Policy{})
	k.SetSettingsInfo(kb.SettingsInfo{Present: true, Findings: []string{bad[0].String()}})
	got := status()
	if got.Language != "en" || len(got.Findings) != 1 || !strings.Contains(got.Findings[0], "en, it, es, fr, de, pt") {
		t.Errorf("language=%q findings=%v", got.Language, got.Findings)
	}
}
