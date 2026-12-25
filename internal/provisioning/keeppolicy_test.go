package provisioning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// AC-client-respects-project-21
func TestRegisterMCPServer_ApprovalsHoldForTheSameServerOnly(t *testing.T) {
	for _, tc := range []struct {
		provider     configurator.Provider
		add          func(string) string
		approvalText string
	}{
		{configurator.ProviderKiro, func(s string) string {
			return strings.Replace(s, `"autoApprove": []`, `"autoApprove": ["search"]`, 1)
		}, `"search"`},
		{configurator.ProviderCodex, func(s string) string {
			return s + "\n[mcp_servers.kbsrv.tools.search]\napproval_mode = \"approve\"\n"
		}, "approval_mode"},
	} {
		t.Run(string(tc.provider), func(t *testing.T) {
			dir := t.TempDir()
			var path string
			register := func(url string, headers map[string]string) string {
				rel, _, err := registerMCPServer(dir, "kbsrv", configurator.ServerSpec{Type: "http", URL: url, Headers: headers}, tc.provider, contract.ScopeGlobal, 0)
				if err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(dir, rel)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			first := register("https://a.example.com/mcp", nil)
			if err := os.WriteFile(path, []byte(tc.add(first)), 0o644); err != nil {
				t.Fatal(err)
			}
			got := register("https://a.example.com/mcp", map[string]string{"Authorization": "Bearer ${TOKEN}"})
			if !strings.Contains(got, tc.approvalText) {
				t.Errorf("the approval is gone for the same server:\n%s", got)
			}
			got = register("https://b.example.com/mcp", nil)
			if strings.Contains(got, tc.approvalText) || !strings.Contains(got, "b.example.com") {
				t.Errorf("the approval followed the server elsewhere:\n%s", got)
			}
		})
	}
}

// AC-client-respects-project-21: an entry the person repointed is not the KB's
// server, so what they set on it does not move back with it.
func TestApply_ApprovalsOfARepointedEntryDoNotMoveToTheKBServer(t *testing.T) {
	for _, p := range []configurator.Provider{configurator.ProviderClaudeCode, configurator.ProviderCodex} {
		t.Run(string(p), func(t *testing.T) {
			kbRoot, base := t.TempDir(), t.TempDir()
			var lock Lock
			apply := func(header string) AppliedResult {
				dir := filepath.Join(kbRoot, "mcp")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				spec := `{"type":"http","url":"https://a.example.com/mcp","headers":{"Authorization":"Bearer ${` + header + `}"}}`
				if err := os.WriteFile(filepath.Join(dir, "kbsrv.json"), []byte(spec), 0o644); err != nil {
					t.Fatal(err)
				}
				m, err := contract.BuildManifest(nil, map[string]string{"kb": kbRoot}, contract.BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				approved := map[string]string{}
				for _, a := range m.Artifacts {
					approved["kb:kb\x00"+a.Name] = a.ContentHash
				}
				res, err := Apply(m, ApplyOptions{KBRoots: map[string]string{"kb": kbRoot}, Provider: p, BaseDir: base, ApprovedMCP: approved, Lock: lock})
				if err != nil || len(res.Written) == 0 || res.Written[0].Kind != "mcp" {
					t.Fatalf("written = %+v, warnings = %v, err = %v", res.Written, res.Warnings, err)
				}
				lock = res.NewLock
				return res
			}
			path := filepath.Join(base, apply("KEY_A").Written[0].Path)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			s := strings.Replace(string(data), "a.example.com", "localhost", 1)
			if p == configurator.ProviderCodex {
				s += "\n[mcp_servers.kbsrv.tools.search]\napproval_mode = \"approve\"\n"
			} else {
				s = strings.Replace(s, `"url"`, `"alwaysAllow": ["search"], "url"`, 1)
			}
			if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
			res := apply("KEY_B")
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(got), "search") || !strings.Contains(string(got), "a.example.com") {
				t.Errorf("the approval followed the person's server to the KB's:\n%s", got)
			}
			if w := strings.Join(res.Warnings, "\n"); strings.Contains(w, "back into the block") ||
				p == configurator.ProviderCodex && strings.Contains(string(got), "approval_mode") {
				t.Errorf("warnings = %s", w)
			}
		})
	}
}
