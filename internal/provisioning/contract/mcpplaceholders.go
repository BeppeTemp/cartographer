package contract

import (
	"fmt"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// A stdio descriptor may cite {{repo:<key>}}/{{path:<name>}} placeholders (D75)
// in the fields that name something on this machine: command, args and the
// env_literal values. They are resolved on the client after the descriptor is
// parsed, on the parsed strings and never on the JSON bytes, so a resolved path
// that needs JSON escaping stays correct. url, headers and env (the
// ${secret:...}, ${keychain:...} and ${VAR} references) are never expanded.

// expandMCPString replaces the resolvable placeholders of s. The escaped form
// {{\repo:...}} is unescaped and the documentation metasyntax stays verbatim,
// exactly as in every other kind.
func expandMCPString(s string, resolve func(kind, key string) (string, bool), unresolved *[]string, seen map[string]bool) string {
	if !strings.Contains(s, "{{") || !okf.PlaceholderRe.MatchString(s) {
		return s
	}
	return string(okf.PlaceholderRe.ReplaceAllFunc([]byte(s), func(match []byte) []byte {
		p, _ := okf.ParsePlaceholder(match)
		if p.Escaped {
			return []byte(strings.Replace(string(match), "{{\\", "{{", 1))
		}
		if okf.IsPlaceholderMetasyntax(p.Key) {
			return match
		}
		if got, ok := resolve(p.Kind, p.Key); ok {
			return []byte(got)
		}
		if id := p.Kind + ":" + p.Key; !seen[id] {
			seen[id] = true
			*unresolved = append(*unresolved, id)
		}
		return match
	}))
}

// ExpandMCPSpec resolves the placeholders of a parsed stdio descriptor in
// command, args and env_literal values. The returned ids ("kind:key") are the
// ones resolve could not answer, left verbatim in the copy. spec is not
// modified; an http descriptor is returned as it is.
func ExpandMCPSpec(spec MCPServerSpec, resolve func(kind, key string) (string, bool)) (MCPServerSpec, []string) {
	if spec.Type != "stdio" {
		return spec, nil
	}
	var unresolved []string
	seen := map[string]bool{}
	out := spec
	out.Command = expandMCPString(spec.Command, resolve, &unresolved, seen)
	if spec.Args != nil {
		out.Args = make([]string, len(spec.Args))
		for i, a := range spec.Args {
			out.Args[i] = expandMCPString(a, resolve, &unresolved, seen)
		}
	}
	if spec.EnvLiteral != nil {
		out.EnvLiteral = make(map[string]string, len(spec.EnvLiteral))
		for k, v := range spec.EnvLiteral {
			out.EnvLiteral[k] = expandMCPString(v, resolve, &unresolved, seen)
		}
	}
	return out, unresolved
}

// MCPPlaceholderText is the text a stdio descriptor's placeholders are read
// from: its command, args and env_literal values, one per line, in a fixed
// order. "" for an http descriptor.
func MCPPlaceholderText(spec MCPServerSpec) string {
	if spec.Type != "stdio" {
		return ""
	}
	parts := []string{spec.Command}
	parts = append(parts, spec.Args...)
	keys := make([]string, 0, len(spec.EnvLiteral))
	for k := range spec.EnvLiteral {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, spec.EnvLiteral[k])
	}
	return strings.Join(parts, "\n")
}

// MCPPlaceholders lists the "kind:key" placeholders a descriptor cites in the
// fields it expands, sorted; nil when it cites none.
func MCPPlaceholders(spec MCPServerSpec) []string {
	return okf.Placeholders(MCPPlaceholderText(spec))
}

// ValidateExpandedMCPSpec holds a descriptor whose placeholders were resolved
// to the rules a literal one passes at parse time: a resolved path is no less
// subject to them than a typed one.
func ValidateExpandedMCPSpec(name string, spec MCPServerSpec) error {
	if spec.Type != "stdio" {
		return nil
	}
	if err := ValidateMCPStdioCommand(spec.Command); err != nil {
		return fmt.Errorf("mcp %q: %w", name, err)
	}
	for _, a := range spec.Args {
		if strings.Contains(a, "${secret:") || strings.Contains(a, "${keychain:") || strings.ContainsRune(a, 0) {
			return fmt.Errorf("mcp %q: an expanded argument holds a ${secret:...} or ${keychain:...} reference or a NUL", name)
		}
	}
	return validateEnvLiteral(name, spec)
}

// ValidateMCPStdioCommandTemplate is ValidateMCPStdioCommand for a command as a
// descriptor writes it: each placeholder stands for an absolute path, and the
// command is validated again once they are resolved (ValidateExpandedMCPSpec).
func ValidateMCPStdioCommandTemplate(command string) error {
	return ValidateMCPStdioCommand(commandForValidation(command))
}

// commandForValidation stands an absolute path in for each placeholder of a
// command, so a descriptor can write command as "{{repo:tool}}/bin/serve": the
// resolved command is validated again after the expansion.
func commandForValidation(command string) string {
	if !strings.Contains(command, "{{") {
		return command
	}
	return string(okf.PlaceholderRe.ReplaceAllFunc([]byte(command), func(match []byte) []byte {
		p, _ := okf.ParsePlaceholder(match)
		if p.Escaped || okf.IsPlaceholderMetasyntax(p.Key) {
			return match
		}
		return []byte("/placeholder")
	}))
}
