package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// A file refused for changing under two merges is never described as invalid (#2639).
func TestChangedConfigIsNotWordedAsInvalid(t *testing.T) {
	ref := "/home/user/.claude.json" + changedSuffix
	line, ok := providerStatusLine("claude", markUnusable(map[string][]string{"claude": {partMCPEntry}}, map[string]string{"claude": ref})["claude"], provisioning.AppliedResult{}, false, "")
	if ok || !strings.Contains(line, "changed by another process") || strings.Contains(line, "valid JSON") {
		t.Errorf("status line = %q", line)
	}
	r := disconnectResult{Providers: []disconnectProviderResult{{Provider: "claude", UnusableConfig: ref}}}
	msg := r.keptConnectedMessage("disconnect", false)
	if !strings.Contains(msg, "changed by another process") || strings.Contains(msg, "valid JSON") || strings.Contains(msg, changedSuffix) {
		t.Errorf("disconnect message = %q", msg)
	}
	if refPath(ref) != "/home/user/.claude.json" {
		t.Error("refPath keeps the marker")
	}
}
