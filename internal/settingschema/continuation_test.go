package settingschema_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// A continuation line of the Values note that opens with `# name:` reads as a
// commented-out setting (entryRe and claims) and realign drops it on every run:
// adding a value to the Values of knowledge_bases once moved `signing_keys: [...]`
// there. The wrapper breaks wherever the text happens to, so rewording Values
// moves the break; the test names the key and the line. (A description line
// that opens that way is harmless: the text before it is a sentence, not the
// notes block.)
func TestNoValuesContinuationReadsAsASetting(t *testing.T) {
	entry := regexp.MustCompile(`^([a-z_][A-Za-z0-9_]*):`)
	for _, r := range registries() {
		// The names the realignment knows as settings of the file: the keys of the
		// table and the ones it moved or removed.
		known := map[string]bool{}
		for _, k := range r.schema.Keys {
			first, _, _ := strings.Cut(k.Path, ".")
			known[first] = true
		}
		for _, e := range r.retired.Removed {
			first, _, _ := strings.Cut(e.Path, ".")
			known[first] = true
		}
		for _, e := range r.retired.Moved {
			first, _, _ := strings.Cut(e.From, ".")
			known[first] = true
		}
		for _, k := range r.schema.Keys {
			for _, shown := range []bool{false, true} {
				inValues := false
				for _, l := range settingschema.Describe(k, shown) {
					if strings.HasPrefix(l, "Values:") {
						inValues = true
						continue
					}
					if m := entry.FindStringSubmatch(l); inValues && m != nil && known[m[1]] {
						t.Errorf("%s %s: a continuation line of its Values starts with %q, a name the file knows as a setting, and reads as a commented-out one: reword Values in %s so the break moves", r.name, k.Path, m[0], r.keysIn)
					}
				}
			}
		}
	}
}
