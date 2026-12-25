package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AC-search-stopwords-1
func TestParseSettingsLanguage(t *testing.T) {
	for _, code := range []string{"en", "it", "es", "fr", "de", "pt"} {
		s, bad, err := ParseSettings([]byte("language: " + code + "\n"))
		if err != nil || len(bad) != 0 || !s.Has(LanguageKey) || s.Language() != code {
			t.Errorf("%s: language=%q bad=%v err=%v", code, s.Language(), bad, err)
		}
	}
	for _, yml := range []string{"", "usage_stale_days: 30\n"} {
		s, bad, err := ParseSettings([]byte(yml))
		if err != nil || len(bad) != 0 || s.Language() != DefaultLanguage {
			t.Errorf("%q: language=%q bad=%v err=%v", yml, s.Language(), bad, err)
		}
	}
}

// AC-search-stopwords-2
func TestParseSettingsLanguageInvalid(t *testing.T) {
	for _, value := range []string{"nl", "IT", "it-IT", "italian", "[it]", "{it: true}", `""`, "", "null"} {
		s, bad, err := ParseSettings([]byte("language: " + value + "\n"))
		if err != nil || len(bad) != 1 {
			t.Errorf("%q: bad=%v err=%v", value, bad, err)
			continue
		}
		if bad[0].Key != LanguageKey || !strings.Contains(bad[0].Reason, "en, it, es, fr, de, pt") {
			t.Errorf("%q: finding = %v", value, bad[0])
		}
		if s.Has(LanguageKey) || s.Language() != DefaultLanguage {
			t.Errorf("%q: the key must be left out, language=%q", value, s.Language())
		}
	}
}

// AC-search-stopwords-1
func TestKBLanguage(t *testing.T) {
	k := &KB{Root: t.TempDir()}
	st, err := k.ReadSettings()
	if err != nil || len(st.Malformed) != 0 || st.Settings.Language() != DefaultLanguage {
		t.Fatalf("no file: %+v, %v", st, err)
	}
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte("language: fr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = k.ReadSettings()
	if err != nil || st.Settings.Language() != "fr" {
		t.Fatalf("file: %+v, %v", st, err)
	}
	if got := k.Language(); got != DefaultLanguage {
		t.Errorf("zero policy: language = %q", got)
	}
	k.SetPolicy(Policy{Language: "fr"})
	if got := k.Language(); got != "fr" {
		t.Errorf("language = %q, want fr", got)
	}
}
