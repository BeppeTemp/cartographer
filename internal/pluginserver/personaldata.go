package pluginserver

import (
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/personaldata"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// Limits of a plugin's personal_data patterns. The expression language is Go's
// regexp (RE2), which matches in time linear in the text whatever the pattern,
// so a pattern cannot make a scan explode; the limits bound the loader, the
// approval preview and the cost of a scan by the number of expressions.
const (
	maxPersonalDataKind     = 60
	maxPersonalDataPattern  = 300
	maxPersonalDataPatterns = 32
)

type personalDataFile struct {
	Kind        string   `yaml:"kind"`
	Description string   `yaml:"description"`
	Pattern     string   `yaml:"pattern"`
	Flags       []string `yaml:"flags"`
}

// loadPersonalData reads personal_data/<name>.yaml. A file that does not judge
// clean is a problem and contributes nothing; at most maxPersonalDataPatterns
// load per plugin (the first by file name), the rest are problems.
func loadPersonalData(files []core.TreeFile) ([]core.Contribution, []string) {
	var out []core.Contribution
	var problems []string
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	kinds := map[string]bool{}
	for _, f := range files {
		stem, ok := strings.CutSuffix(strings.TrimPrefix(f.Path, "personal_data/"), ".yaml")
		if !ok || strings.Contains(stem, "/") || !contract.ValidArtifactName(stem) {
			problems = append(problems, f.Path+": expected a file personal_data/<name>.yaml")
			continue
		}
		if f.Executable {
			problems = append(problems, f.Path+": a server family holds data, not an executable file")
			continue
		}
		pat, err := parsePersonalData(f.Content)
		if err == nil && kinds[strings.ToLower(pat.Kind)] {
			err = fmt.Errorf("kind %q is declared by another file of the plugin", pat.Kind)
		}
		if err == nil && len(out) >= maxPersonalDataPatterns {
			err = fmt.Errorf("a plugin holds at most %d personal_data patterns", maxPersonalDataPatterns)
		}
		if err != nil {
			problems = append(problems, f.Path+": "+err.Error())
			continue
		}
		kinds[strings.ToLower(pat.Kind)] = true
		out = append(out, core.Contribution{Point: "personal_data", Kind: "personal_data", Name: stem, Files: []contract.ArtifactFile{{Path: stem + ".yaml", Content: f.Content}}, Description: pat.Description, PersonalData: &pat})
	}
	return out, problems
}

func parsePersonalData(data []byte) (core.PersonalDataPattern, error) {
	var pf personalDataFile
	if err := decode(data, &pf); err != nil {
		return core.PersonalDataPattern{}, err
	}
	kind := pf.Kind
	switch {
	case strings.TrimSpace(kind) == "" || kind != strings.TrimSpace(kind) || len(kind) > maxPersonalDataKind:
		return core.PersonalDataPattern{}, fmt.Errorf("kind must be one trimmed non-empty line of at most %d characters", maxPersonalDataKind)
	case strings.IndexFunc(kind, func(r rune) bool { return unicode.IsControl(r) || r == '|' || r == '/' }) >= 0:
		// '|' would corrupt the stable head of a finding's message and '/' the
		// <plugin>/<kind> qualification.
		return core.PersonalDataPattern{}, fmt.Errorf("kind must not hold a control character, '|' or '/'")
	}
	for _, b := range personaldata.BuiltinKinds() {
		if strings.EqualFold(kind, b) {
			return core.PersonalDataPattern{}, fmt.Errorf("kind %q is a built-in kind", kind)
		}
	}
	if msg := oneLine(pf.Description); msg != "" {
		return core.PersonalDataPattern{}, fmt.Errorf("%s", msg)
	}
	ignoreCase := false
	for _, fl := range pf.Flags {
		if fl != "ignore_case" {
			return core.PersonalDataPattern{}, fmt.Errorf("unknown flag %q (only ignore_case)", fl)
		}
		ignoreCase = true
	}
	if _, err := CompilePersonalData(pf.Pattern, ignoreCase); err != nil {
		return core.PersonalDataPattern{}, err
	}
	return core.PersonalDataPattern{Kind: kind, Description: pf.Description, Pattern: pf.Pattern, IgnoreCase: ignoreCase}, nil
}

// CompilePersonalData judges and compiles a plugin pattern: at most
// maxPersonalDataPattern characters, valid RE2, no named group, never matching
// the empty string (it would match on every line).
func CompilePersonalData(pattern string, ignoreCase bool) (*regexp.Regexp, error) {
	if strings.TrimSpace(pattern) == "" || len(pattern) > maxPersonalDataPattern {
		return nil, fmt.Errorf("pattern must be non-empty and at most %d characters", maxPersonalDataPattern)
	}
	src := pattern
	if ignoreCase {
		src = "(?i)" + src
	}
	re, err := regexp.Compile(src)
	if err != nil {
		return nil, fmt.Errorf("pattern: %v", err)
	}
	for _, n := range re.SubexpNames() {
		if n != "" {
			return nil, fmt.Errorf("pattern must not hold a named group")
		}
	}
	if re.MatchString("") {
		return nil, fmt.Errorf("pattern must not match the empty string")
	}
	return re, nil
}

// Extras compiles the personal_data patterns of the plugins, the kind qualified
// as <plugin>/<kind>, in plugin then file order.
func Extras(plugins []*core.Plugin) ([]personaldata.Extra, error) {
	var out []personaldata.Extra
	for _, p := range plugins {
		for _, c := range p.Contributions["personal_data"] {
			re, err := CompilePersonalData(c.PersonalData.Pattern, c.PersonalData.IgnoreCase)
			if err != nil {
				return nil, fmt.Errorf("plugin %s: personal_data/%s: %v", p.Manifest.Name, c.Name, err)
			}
			out = append(out, personaldata.Extra{Kind: p.Manifest.Name + "/" + c.PersonalData.Kind, Re: re})
		}
	}
	return out, nil
}

// previewPersonalData prints the kind and the pattern: what the approver
// accepts is what will scan every page of every KB of the server.
func previewPersonalData(w io.Writer, c core.Contribution) {
	flags := ""
	if c.PersonalData.IgnoreCase {
		flags = " (ignore case)"
	}
	fmt.Fprintf(w, "personal data %q: pattern %s%s\n", c.PersonalData.Kind, c.PersonalData.Pattern, flags)
}
