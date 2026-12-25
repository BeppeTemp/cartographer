package kb

import (
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// LanguageKey is the settings.yaml key that carries the language of a KB.
const LanguageKey = "language"

// DefaultLanguage is the language of a KB that declares none.
const DefaultLanguage = "en"

// languages is the closed set of LanguageKey.
var languages = []string{"en", "it", "es", "fr", "de", "pt"}

// parseLanguage checks the value of `language`: one of the codes, as written.
// There is no case folding and no region tag, so a typo is a finding.
func parseLanguage(v *yaml.Node) (string, string) {
	if v.Kind == yaml.ScalarNode && v.Tag != "!!null" && slices.Contains(languages, v.Value) {
		return v.Value, ""
	}
	return "", "must be one of " + strings.Join(languages, ", ") + "; the key is ignored and " + DefaultLanguage + " is used"
}

// Language returns the language the file declares, DefaultLanguage when it
// declares none or a value it left out.
func (s Settings) Language() string {
	if s.language == "" {
		return DefaultLanguage
	}
	return s.language
}

// Language is the effective language of the KB, from its policy snapshot:
// DefaultLanguage for a KB opened without serve, whose Policy is zero.
func (k *KB) Language() string {
	if l := k.Policy().Language; l != "" {
		return l
	}
	return DefaultLanguage
}
