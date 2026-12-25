package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// The KB's language picks the stopwords of the any-term pass, on both
// backends, for a whole and for a narrowed caller, and a change of
// settings.yaml applies to the next search after the refresh.
//
// AC-search-stopwords-7
func TestSearchStopwordsFollowTheKBLanguage(t *testing.T) {
	t.Parallel()
	freshnessBackends(t, func(t *testing.T, k *kb.KB, s *Server) {
		k.AuthName = "docs"
		for name, body := range map[string]string{
			"words": "come per the gateway",
			"certs": "certificati del gateway",
		} {
			page := "---\ntype: Note\n---\n" + body + "\n"
			if err := os.WriteFile(filepath.Join(k.DataRoot(), "manutenzione", name+".md"), []byte(page), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		k.SettingsReload = func(k *kb.KB) {
			st, err := k.ReadSettings()
			if err != nil {
				t.Error(err)
			}
			k.SetPolicy(kb.Policy{Language: st.Settings.Language()})
		}
		setLanguage := func(yaml string) {
			if err := os.WriteFile(filepath.Join(k.Root, kb.SettingsFile), []byte(yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			k.RefreshSettings()
		}
		narrowed := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Maps: []string{"manutenzione"}}}})
		check := func(when, query string, words bool) {
			t.Helper()
			args, _ := json.Marshal(map[string]string{"query": query})
			tr := s.callTool(narrowed, "search", args)
			if tr.IsError {
				t.Fatalf("narrowed search: %+v", tr.Content)
			}
			for who, out := range map[string]string{"whole": searchText(t, s, query), "narrowed": tr.Content[0].Text} {
				got := []bool{strings.Contains(out, "manutenzione/words"), strings.Contains(out, "manutenzione/certs")}
				if !slices.Equal(got, []bool{words, true}) {
					t.Errorf("%s, %s, %q: words/certs found = %v, want words %v", when, who, query, got, words)
				}
			}
		}
		check("no language", "come per certificati", true)
		check("no language", "the certificati", false)
		setLanguage("language: it\n")
		check("it", "come per certificati", false)
		setLanguage("language: de\n# changed\n")
		check("de", "come nowhere certificati", true)
		check("de", "the certificati", false)
	})
}
