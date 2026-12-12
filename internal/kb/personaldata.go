package kb

import "gopkg.in/yaml.v3"

// PersonalDataMode is the KB's policy for personal data in a page, as its
// settings.yaml `personal_data` says it: Warn (the default) reports the
// finding and lets the write pass, Block makes the write gate refuse a write
// that introduces one, Off evaluates nothing. The zero value is Warn.
type PersonalDataMode string

const (
	PersonalDataWarn  PersonalDataMode = "warn"
	PersonalDataBlock PersonalDataMode = "block"
	PersonalDataOff   PersonalDataMode = "off"
)

// PersonalDataKey is the settings.yaml key that carries the mode.
const PersonalDataKey = "personal_data"

// PersonalData returns the mode the working copy's settings.yaml declares,
// Warn when it declares none or a value it left out.
func (s Settings) PersonalData() PersonalDataMode {
	if s.personal == "" {
		return PersonalDataWarn
	}
	return s.personal
}

// parsePersonalData checks the value of `personal_data`: a scalar, `warn`,
// `block` or `off`.
func parsePersonalData(v *yaml.Node) (PersonalDataMode, string) {
	if v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
		switch PersonalDataMode(v.Value) {
		case PersonalDataWarn, PersonalDataBlock, PersonalDataOff:
			return PersonalDataMode(v.Value), ""
		}
	}
	return "", "must be warn, block or off; the key is ignored and the mode is warn"
}

// PersonalDataMode is the working copy's personal_data mode of the KB: Warn
// when the file is absent, unreadable or unparseable, or the key is absent or
// left out. The working copy counts, not the default branch: no tool writes
// settings.yaml, so a writer cannot loosen it (D746).
func (k *KB) PersonalDataMode() PersonalDataMode {
	st, err := k.ReadSettings()
	if err != nil || st.Unparseable {
		return PersonalDataWarn
	}
	return st.Settings.PersonalData()
}
