package contract

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/secretscan"
)

// RunEnvKey is the SKILL.md frontmatter key that declares the environment a
// skill script needs: a block list of "NAME=value" strings (a list, not a
// nested map: the OKF reader and the approval gate read lists reliably, and
// `requires` already is one). The key sits in the frontmatter every approval
// hash covers, so changing it asks again.
const RunEnvKey = "run_env"

// MaxRunEnv caps the entries of one run_env list.
const MaxRunEnv = 32

// tokenEnvPrefix covers the client's token variable (CARTOGRAPHER_TOKENS by
// default): contract cannot see a custom name, the launcher never takes the
// variable from the caller either way.
const tokenEnvPrefix = "CARTOGRAPHER_TOKEN"

// RunEnvEntry is one parsed run_env entry. Template is true when the value
// holds "${": it may then hold ${secret:<concept>#NAME},
// ${keychain:<service>/<account>} and ${VAR}; a value
// without it is a literal constant.
type RunEnvEntry struct {
	Name     string
	Value    string
	Template bool
}

// Kind says what the entry's value is, for the approval preview: "secret"
// (it holds at least one secret reference), "keychain" (a keychain one and no secret one), "env" (only ${VAR} references) or
// "literal".
func (e RunEnvEntry) Kind() string {
	switch {
	case len(SecretRefs(e.Value)) > 0:
		return "secret"
	case len(KeychainRefs(e.Value)) > 0:
		return "keychain"
	case e.Template:
		return "env"
	}
	return "literal"
}

// RunEnvFromFrontmatter reads the `run_env` key: (nil, false, nil) when absent,
// an error when it is not a list of strings (a scalar or a nested block).
func RunEnvFromFrontmatter(fm *okf.Frontmatter) ([]string, bool, error) {
	v, ok := fm.Get(RunEnvKey)
	if !ok {
		return nil, false, nil
	}
	list, isList := v.([]string)
	if !isList {
		return nil, true, fmt.Errorf("run_env must be a list of NAME=value strings (quote an entry that holds a brace)")
	}
	return list, true, nil
}

// forbiddenRunEnvName reports the names that load code into the child before
// the script runs: nothing a skill needs is worth that.
func forbiddenRunEnvName(name string) bool {
	return name == "BASH_ENV" || name == "ENV" ||
		strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") ||
		strings.HasPrefix(name, tokenEnvPrefix)
}

// runEnvCodeLoaders are the names, besides the ones forbiddenRunEnvName
// refuses, that change how the script's tools load or run code. They stay
// allowed (a skill may set PATH or NODE_OPTIONS); the approval preview marks
// them. An explicit list, never a pattern.
var runEnvCodeLoaders = []string{
	"PATH", "SHELLOPTS", "BASHOPTS", "PS4", "NODE_OPTIONS", "PYTHONSTARTUP",
	"PYTHONPATH", "PERL5OPT", "RUBYOPT", "JAVA_TOOL_OPTIONS", "GIT_SSH_COMMAND",
}

// RunEnvLoadsCode reports whether name is on the list the preview marks.
func RunEnvLoadsCode(name string) bool { return slices.Contains(runEnvCodeLoaders, name) }

// ParseRunEnv validates a run_env list and returns its entries. Every error
// names the position and, once it parsed, the variable name, and never the
// value: a value may be one a person typed by mistake as a secret.
func ParseRunEnv(list []string) ([]RunEnvEntry, error) {
	if len(list) > MaxRunEnv {
		return nil, fmt.Errorf("run_env holds %d entries, the cap is %d", len(list), MaxRunEnv)
	}
	seen := map[string]bool{}
	out := make([]RunEnvEntry, 0, len(list))
	for i, raw := range list {
		name, value, ok := strings.Cut(raw, "=")
		if !ok || !envNamePattern.MatchString(name) {
			return nil, fmt.Errorf("run_env entry %d is not NAME=value with a portable variable name", i+1)
		}
		if seen[name] {
			return nil, fmt.Errorf("run_env names %s twice", name)
		}
		seen[name] = true
		if forbiddenRunEnvName(name) {
			if strings.HasPrefix(name, tokenEnvPrefix) {
				return nil, fmt.Errorf("run_env[%s]: this variable carries the Cartographer token, which the script never receives, so it cannot be set", name)
			}
			return nil, fmt.Errorf("run_env[%s]: this variable loads code into the script before it runs and cannot be set", name)
		}
		if strings.ContainsAny(value, "\x00\n\r") {
			return nil, fmt.Errorf("run_env[%s] holds a NUL or a newline", name)
		}
		e := RunEnvEntry{Name: name, Value: value, Template: strings.Contains(value, "${")}
		if e.Template {
			if err := validateRunEnvTemplate(value); err != nil {
				return nil, fmt.Errorf("run_env[%s]: %w", name, err)
			}
		}
		// The literal text is scanned with or without references around it: a
		// token glued to ${HOME} is still a literal secret. Each segment between
		// references is scanned on its own; the error names the variable only.
		for _, seg := range runEnvLiteralSegments(value) {
			if m := secretscan.Find(seg); len(m) > 0 {
				return nil, fmt.Errorf("run_env[%s] looks like a secret (%s): use a ${secret:...} reference", name, m[0].Kind)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// runEnvLiteralSegments cuts value at every "${...}" reference and returns the
// text between them. A value with no reference is one segment. It runs after
// validateRunEnvTemplate, so every opening closes; an unclosed one would stay
// in the segment.
func runEnvLiteralSegments(value string) []string {
	var out []string
	for {
		i := strings.Index(value, "${")
		if i < 0 {
			return append(out, value)
		}
		j := strings.Index(value[i:], "}")
		if j < 0 {
			return append(out, value)
		}
		out = append(out, value[:i])
		value = value[i+j+1:]
	}
}

// validateRunEnvTemplate checks that every "${" of value closes and holds a
// well-formed secret reference or a plain variable name.
func validateRunEnvTemplate(value string) error {
	rest := value
	for {
		i := strings.Index(rest, "${")
		if i < 0 {
			return nil
		}
		end := strings.Index(rest[i:], "}")
		if end < 0 {
			return fmt.Errorf("a reference is not closed")
		}
		ref := rest[i : i+end+1]
		inner := ref[2 : len(ref)-1]
		switch {
		case strings.HasPrefix(inner, "secret:"):
			if _, err := parseSecretRefs(ref); err != nil {
				return err
			}
		case strings.HasPrefix(inner, "keychain:"):
			if _, err := parseKeychainRefs(ref); err != nil {
				return err
			}
		case envNamePattern.MatchString(inner):
		default:
			return fmt.Errorf("a reference is neither ${VAR}, ${secret:<concept-id>#NAME} nor ${keychain:<service>/<account>}")
		}
		rest = rest[i+end+1:]
	}
}

// ValidateRunEnv is ParseRunEnv for a caller that wants only the verdict.
func ValidateRunEnv(list []string) error {
	_, err := ParseRunEnv(list)
	return err
}

// ValidateFrontmatterRunEnv is the check of a skill's frontmatter.
func ValidateFrontmatterRunEnv(fm *okf.Frontmatter) error {
	list, has, err := RunEnvFromFrontmatter(fm)
	if err != nil || !has {
		return err
	}
	return ValidateRunEnv(list)
}

// RunEnvSecretRefs returns the distinct secret references of the entries,
// sorted by "concept#NAME": the set an approval binds to its targets.
func RunEnvSecretRefs(entries []RunEnvEntry) []SecretRef {
	seen := map[string]bool{}
	var out []SecretRef
	for _, e := range entries {
		for _, r := range SecretRefs(e.Value) {
			if k := r.Key(); !seen[k] {
				seen[k] = true
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b SecretRef) int { return strings.Compare(a.Key(), b.Key()) })
	return out
}

// RunEnvKeychainRefs returns the distinct keychain references of the entries,
// sorted by "service/account". Nothing binds them but the approval's hash: they
// are literal text of the frontmatter the hash covers (see KeychainRef).
func RunEnvKeychainRefs(entries []RunEnvEntry) []KeychainRef {
	seen := map[string]bool{}
	var out []KeychainRef
	for _, e := range entries {
		for _, r := range KeychainRefs(e.Value) {
			if k := r.Key(); !seen[k] {
				seen[k] = true
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b KeychainRef) int { return strings.Compare(a.Key(), b.Key()) })
	return out
}

// RunEnvOfFiles reads the run_env entries of a skill from its files (the
// SKILL.md at the artifact's root). No SKILL.md or no key is no entries; a
// frontmatter that does not parse or a bad list is an error.
func RunEnvOfFiles(files []ArtifactFile) ([]RunEnvEntry, error) {
	for _, f := range files {
		if path.Clean(f.Path) != "SKILL.md" {
			continue
		}
		fmRaw, _, ok := okf.SplitFrontmatter(string(f.Content))
		if !ok {
			return nil, nil
		}
		fm, err := okf.ParseFrontmatter(fmRaw)
		if err != nil {
			return nil, fmt.Errorf("parse frontmatter: %w", err)
		}
		list, has, err := RunEnvFromFrontmatter(fm)
		if err != nil || !has {
			return nil, err
		}
		return ParseRunEnv(list)
	}
	return nil, nil
}
