package search

import (
	"reflect"
	"strings"
	"testing"
)

// AC-search-stopwords-6
func TestOrTerms(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, lang, in, want string }{
		{"english", "en", "how do We rotate THE certificates", "rotate certificates"},
		{"english contractions", "en", "what s the gateway s port", "gateway port"},
		{"english contractions unsplit", "en", "what's don’t the gateway's port", "gateway's port"},
		{"italian elided unsplit", "it", "dov'è dell'accesso", "dell'accesso"},
		{"italian", "it", "Perché come ruotare i certificati per the gateway", "ruotare certificati gateway"},
		{"italian elided", "it", "dell all dall nell sull dallo dagli sullo sugli c d accesso", "accesso"},
		{"french elided", "fr", "qu j n s c m t accès", "accès"},
		{"spanish", "es", "Cómo rotar los certificados del gateway", "rotar certificados gateway"},
		{"french", "fr", "Où être les certificats avec the clé", "certificats clé"},
		{"german", "de", "Wie können wir die Zertifikate für das Gateway", "Zertifikate Gateway"},
		{"portuguese", "pt", "Como são os certificados não Gateway", "certificados Gateway"},
		{"all stopwords", "en", "What is THE", "What is THE"},
		{"all stopwords across both", "it", "come the per", "come the per"},
		{"no language", "", "come per die the gateway", "come per die gateway"},
		{"unknown language", "xx", "come the gateway", "come gateway"},
		{"another language", "de", "come the gateway", "come gateway"},
	} {
		got := OrTerms(strings.Fields(c.in), c.lang)
		if want := strings.Fields(c.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: OrTerms(%q, %q) = %q, want %q", c.name, c.in, c.lang, got, want)
		}
	}
}

func TestStopwordListsAreFoldedAndUnique(t *testing.T) {
	t.Parallel()
	if len(stopwordLists) != 6 {
		t.Fatalf("%d lists, want 6", len(stopwordLists))
	}
	for lang, list := range stopwordLists {
		words := strings.Fields(list)
		if len(words) < 40 || len(words) > 130 {
			t.Errorf("%s: %d words, want 40 to 130", lang, len(words))
		}
		seen := map[string]bool{}
		for _, w := range words {
			if w != Fold(w) || seen[w] {
				t.Errorf("%s: %q is not folded or is repeated", lang, w)
			}
			seen[w] = true
		}
	}
}
