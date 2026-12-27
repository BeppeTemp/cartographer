// Package mcpexec resolves an approved MCP descriptor and its secrets.
// It is what a client needs to start an MCP server that a KB distributes.
// It is the shared core of `cartographer mcp exec` and of the probe; running
// the server is left to the caller. A secret value lives only in Launch.Env
// and Launch.Headers: nothing here writes, caches or logs one.
package mcpexec

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// Deps is what Resolve needs from its caller, so tests and the probe can fake it.
type Deps interface {
	// Call runs a tool on the routed endpoint and returns the text of its
	// result (the first block when the server appends a notice); a tool error
	// is the error. The caller adds the kb argument's value from args.
	Call(ctx context.Context, tool string, args map[string]any) (string, error)
	// Approved returns the content hash the person approved for mcp/<slug>.json
	// of kb, with ok false when there is none.
	Approved(kb, slug string) (hash string, ok bool)
	// ApprovedBinding returns the secret binding recorded with that approval
	// (contract.SecretBinding), "" when it holds none.
	ApprovedBinding(kb, slug string) string
	// Environ is the environment the launcher inherited (os.Environ).
	Environ() []string
}

// TokenEnver is implemented by a Deps that knows the variable carrying the
// Cartographer bearer token. The launcher needs it for its own calls to the
// server and no descriptor may read it or inherit it: the token would reach a
// third-party process or host.
type TokenEnver interface {
	TokenEnv() string
}

// ApprovalHasher is implemented by a Deps that also keeps the approval hash
// recorded with an approval (contract.ApprovalHashFiles): a descriptor whose
// content hash changed but whose approved part did not (a `requires` edit)
// still launches. A Deps without it judges on the content hash alone.
type ApprovalHasher interface {
	// ApprovedDescriptorHash returns the stored approval hash of mcp/<slug>.json
	// of kb, "" when there is none.
	ApprovedDescriptorHash(kb, slug string) string
}

// PlaceholderResolver is implemented by a Deps that resolves the
// {{repo:...}}/{{path:...}} placeholders of a stdio descriptor on this machine
// (D75). The approval binds the paths they resolve to, so a launch resolves
// them through the scope of the descriptor's own KB and compares.
type PlaceholderResolver interface {
	// ResolvePlaceholder answers one placeholder of a descriptor of kb.
	ResolvePlaceholder(ctx context.Context, kb, kind, key string) (string, bool)
	// ApprovedPaths returns the placeholder binding recorded with the approval
	// of mcp/<slug>.json (contract.PlaceholderBinding, "" when none) and the
	// entries it was computed from.
	ApprovedPaths(kb, slug string) (binding string, targets map[string]string)
}

// RegistryErrorer is implemented by a PlaceholderResolver that reads the KB's
// declared paths from the server: it says why they could not be read, so a
// refusal tells a failed pull from a key that is simply not declared.
type RegistryErrorer interface {
	RegistryError(kb string) error
}

// expandPlaceholders resolves the placeholders a stdio descriptor cites in
// command, args and env_literal, and refuses the launch unless every one
// resolves, to the paths the approval bound, and the result passes the rules a
// literal descriptor does.
func expandPlaceholders(ctx context.Context, d Deps, kb, slug, ref string, spec contract.MCPServerSpec) (contract.MCPServerSpec, error) {
	cited := contract.MCPPlaceholders(spec)
	if len(cited) == 0 {
		// Nothing to resolve; an escaped {{\repo:x}} is still unescaped, like
		// every other kind.
		out, _ := contract.ExpandMCPSpec(spec, func(string, string) (string, bool) { return "", false })
		if err := contract.ValidateExpandedMCPSpec(slug, out); err != nil {
			return spec, fmt.Errorf("%s", client.Escape(err.Error()))
		}
		return out, nil
	}
	pr, ok := d.(PlaceholderResolver)
	if !ok {
		return spec, fmt.Errorf("mcp %s: it cites placeholders this launcher cannot resolve", ref)
	}
	entries := map[string]string{}
	var unresolved []string
	out, _ := contract.ExpandMCPSpec(spec, func(kind, key string) (string, bool) {
		v, found := pr.ResolvePlaceholder(ctx, kb, kind, key)
		if found {
			entries[kind+":"+key] = v
		} else {
			entries[kind+":"+key] = contract.UnresolvedPlaceholder
		}
		return v, found
	})
	for id, v := range entries {
		if v == contract.UnresolvedPlaceholder {
			unresolved = append(unresolved, id)
		}
	}
	if len(unresolved) > 0 {
		sort.Strings(unresolved)
		why := ""
		if re, ok := d.(RegistryErrorer); ok {
			if err := re.RegistryError(kb); err != nil {
				// Distinct from "not resolved": the KB's declarations could not be read.
				why = fmt.Sprintf(" (the KB's paths.yaml could not be read from the server: %s)", client.Escape(err.Error()))
			}
		}
		var fix, rename strings.Builder
		for _, id := range unresolved[:min(len(unresolved), 3)] {
			if cmd, ok := okf.PathsSetCommand(id); ok {
				fmt.Fprintf(&fix, ", `%s`", cmd)
			} else if _, key, _ := okf.SplitPlaceholderID(id); !okf.ValidPlaceholderKey(key) {
				// `paths set` refuses it: only the KB can fix it.
				fmt.Fprintf(&rename, "; rename the key %s in the KB that cites it", okf.ShownPlaceholderID(id))
			} else {
				fmt.Fprintf(&fix, ", `cartographer paths set` with the key %s", okf.ShownPlaceholderID(id))
			}
		}
		return spec, fmt.Errorf("mcp %s: placeholder(s) %s not resolved on this machine%s; run `cartographer paths list`%s, then `cartographer sync`%s", ref, client.Escape(strings.Join(unresolved, ", ")), why, fix.String(), rename.String())
	}
	have, targets := pr.ApprovedPaths(kb, slug)
	switch {
	case have == "":
		return spec, fmt.Errorf("mcp %s: approved before its resolved paths were bound; approve again with %s", ref, approveCommand(kb, slug))
	case have != contract.PlaceholderBinding(entries):
		msg := fmt.Sprintf("mcp %s: a placeholder resolves differently from the approved one", ref)
		for _, c := range contract.PlaceholderChanges(targets, entries) {
			msg += "\n  " + client.Escape(c)
		}
		return spec, fmt.Errorf("%s\nreview and approve: %s", msg, approveCommand(kb, slug))
	}
	if err := contract.ValidateExpandedMCPSpec(slug, out); err != nil {
		return spec, fmt.Errorf("%s", client.Escape(err.Error()))
	}
	return out, nil
}

// sameEnvKey compares variable names the way the OS does.
func sameEnvKey(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Launch is a descriptor ready to run.
type Launch struct {
	Spec    contract.MCPServerSpec
	Command string
	Args    []string
	// Env is the inherited environment plus the descriptor's: the only place a
	// resolved secret lives together with Headers.
	Env     []string
	URL     string
	Headers map[string]string

	ref       string
	redactKey map[string]bool // env names that carry a resolved value
	redactHdr map[string]bool // header names whose value held a reference
	secrets   []string        // every resolved value, to scrub errors
	pieces    []string        // every substituted value, secret or ${VAR}, as it was before composition
}

// Pieces returns every value the launch substituted into the descriptor, each
// ${VAR}, ${secret:...} and ${keychain:...} alone: the composed "Bearer abc" hides abc only if
// abc is scrubbed too. A caller that prints a child's or a server's text uses
// them to scrub it; they are never printed themselves.
func (l Launch) Pieces() []string { return append([]string(nil), l.pieces...) }

// Redacted is the same launch without any resolved value, for reports: only the
// descriptor's own variables are listed, never the inherited environment.
type Redacted struct {
	Ref     string
	Command string
	Args    []string
	Env     []string
	URL     string
	Headers map[string]string
}

const redactedText = "<redacted>"

// Redacted returns the printable form of l.
func (l Launch) Redacted() Redacted {
	r := Redacted{Ref: l.ref, Command: l.Command, Args: l.Args, URL: l.URL, Headers: map[string]string{}}
	for k, v := range l.Headers {
		if l.redactHdr[k] {
			v = redactedText
		}
		r.Headers[k] = v
	}
	listed := map[string]bool{}
	for _, e := range l.Env {
		k, v, _ := strings.Cut(e, "=")
		if listed[k] {
			continue
		}
		if _, own := l.Spec.Env[k]; own {
			v = redactedText
		} else if _, lit := l.Spec.EnvLiteral[k]; !lit {
			continue
		}
		listed[k] = true
		r.Env = append(r.Env, k+"="+v)
	}
	return r
}

// String keeps a stray %v or %+v of a Launch from printing a value.
func (l Launch) String() string { return fmt.Sprintf("%+v", l.Redacted()) }

// GoString does the same for %#v.
func (l Launch) GoString() string { return l.String() }

// ParseRef splits "[<server>/]<kb>/<slug>", every part a valid name; kb keeps
// the server when the reference carries one.
func ParseRef(ref string) (kb, slug string, err error) {
	parts := strings.Split(ref, "/")
	if len(parts) < 2 || len(parts) > 3 || slices.ContainsFunc(parts, func(p string) bool { return !contract.ValidArtifactName(p) }) {
		return "", "", fmt.Errorf("%q is not [<server>/]<kb>/<slug>", client.Escape(ref))
	}
	return strings.Join(parts[:len(parts)-1], "/"), parts[len(parts)-1], nil
}

// approvalHashStands reports whether the stored approval hash of the descriptor
// equals the one recomputed here from the fetched bytes, under the stored
// scheme: never a value the server sent.
func approvalHashStands(d Deps, kb, slug string, data []byte) bool {
	ah, ok := d.(ApprovalHasher)
	if !ok {
		return false
	}
	stored := ah.ApprovedDescriptorHash(kb, slug)
	scheme, ok := contract.ApprovalHashScheme(stored)
	if !ok {
		return false
	}
	got, known := contract.ApprovalHashFilesAs(scheme, "mcp", []contract.ArtifactFile{{Path: slug + ".json", Content: data}})
	return known && got != "" && got == stored
}

var varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Resolve reads the descriptor from the server, refuses it unless it is the
// one approved, and expands its environment references. Nothing is cached: a
// server that cannot be reached is an error, never a stale secret.
func Resolve(ctx context.Context, d Deps, ref string) (*Launch, error) {
	kb, slug, err := ParseRef(ref)
	if err != nil {
		return nil, err
	}
	res := &resolver{d: d, kb: kb, bound: map[string]string{}}
	data, err := res.readDescriptor(ctx, slug)
	if err != nil {
		return nil, err
	}
	spec, err := contract.ParseMCPServerSpec(slug, data)
	if err != nil {
		return nil, fmt.Errorf("%s", client.Escape(err.Error()))
	}
	hash := contract.HashArtifactFiles([]contract.ArtifactFile{{Path: slug + ".json", Content: data}})
	if want, ok := d.Approved(kb, slug); !ok || (want != hash && !approvalHashStands(d, kb, slug, data)) {
		return nil, fmt.Errorf("mcp %s: not approved, or the descriptor changed since you approved it; run `cartographer sync`, then %s", ref, approveCommand(kb, slug))
	}
	// A machine with no keychain reader fails before any value is read.
	if len(spec.KeychainRefList()) > 0 {
		if _, own := d.(KeychainReader); !own {
			if err := keychainSupported(); err != nil {
				return nil, fmt.Errorf("mcp %s: %w", ref, err)
			}
		}
	}
	// Before any secret is read: a launch that is refused fetches nothing.
	if spec, err = expandPlaceholders(ctx, d, kb, slug, ref, spec); err != nil {
		return nil, err
	}
	l := &Launch{Spec: spec, Command: spec.Command, Args: spec.Args, URL: spec.URL, ref: ref,
		redactKey: map[string]bool{}, redactHdr: map[string]bool{}, Headers: map[string]string{}}
	if te, ok := d.(TokenEnver); ok {
		res.tokenEnv = te.TokenEnv()
	}
	// A key the descriptor sets replaces the inherited one (the child would see
	// both, and getenv takes the first); the token variable never reaches it.
	set := map[string]bool{}
	for k := range spec.Env {
		set[k] = true
	}
	for k := range spec.EnvLiteral {
		set[k] = true
	}
	var env []string
	for _, e := range d.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if res.tokenEnv != "" && sameEnvKey(k, res.tokenEnv) {
			continue
		}
		own := false
		for sk := range set {
			if sameEnvKey(k, sk) {
				own = true
				break
			}
		}
		if !own {
			env = append(env, e)
		}
	}
	for _, k := range sortedKeys(spec.EnvLiteral) {
		env = append(env, k+"="+spec.EnvLiteral[k])
	}
	for _, k := range sortedKeys(spec.Env) {
		v, err := res.expand(ctx, spec.Env[k])
		if err != nil {
			return nil, fmt.Errorf("mcp %s: env %s: %w", ref, k, err)
		}
		env = append(env, k+"="+v)
		l.redactKey[k] = true
	}
	for _, k := range sortedKeys(spec.Headers) {
		v, err := res.expand(ctx, spec.Headers[k])
		if err != nil {
			return nil, fmt.Errorf("mcp %s: header %s: %w", ref, k, err)
		}
		l.Headers[k] = v
		l.redactHdr[k] = strings.Contains(spec.Headers[k], "${")
	}
	// The approval binds where each cited name points, not only the descriptor
	// bytes: what was resolved above came with the targets of the same read.
	if len(res.bound) > 0 {
		have := d.ApprovedBinding(kb, slug)
		switch {
		case have == "":
			return nil, fmt.Errorf("mcp %s: approved before secret references were bound; approve again with %s", ref, approveCommand(kb, slug))
		case have != contract.SecretBinding(res.bound):
			return nil, fmt.Errorf("mcp %s: secret references changed; approve again (%s)", ref, approveCommand(kb, slug))
		}
	}
	l.Env, l.secrets, l.pieces = env, res.secrets, res.pieces
	return l, nil
}

// Targets asks the server where each reference of a descriptor points now,
// without any value: what `cartographer approve` shows and binds. The keys are
// "concept#NAME" (contract.SecretRef.Key).
func Targets(ctx context.Context, d Deps, kb string, refs []contract.SecretRef) (map[string]string, error) {
	res := &resolver{d: d, kb: kb}
	out := make(map[string]string, len(refs))
	for _, r := range refs {
		got, err := res.resolveRef(ctx, r, false)
		if err != nil {
			return nil, err
		}
		out[r.Key()] = got.Target
	}
	return out, nil
}

type resolver struct {
	d       Deps
	kb      string
	secrets []string
	pieces  []string
	// tokenEnv is the Cartographer token variable, which expand refuses.
	tokenEnv string
	// bound is the target of every reference resolved, by "concept#NAME".
	bound map[string]string
}

// keychainReader is the Deps' own reader when it has one, else the OS keychain.
// Any Deps with a Read(ctx, string, string) (string, error) method is taken as
// the reader, whatever else it is for.
func (r *resolver) keychainReader() KeychainReader {
	if kr, ok := r.d.(KeychainReader); ok {
		return kr
	}
	return osKeychain{}
}

// call runs a tool and scrubs the values resolved so far from its error.
func (r *resolver) call(ctx context.Context, tool string, args map[string]any) (string, error) {
	args["kb"] = r.kb
	out, err := r.d.Call(ctx, tool, args)
	if err != nil {
		msg := err.Error()
		for _, s := range r.secrets {
			msg = strings.ReplaceAll(msg, s, redactedText)
		}
		hint := ""
		if strings.Contains(msg, "needs_whole_kb") {
			hint = "; resolving the descriptor's ${secret:} references needs an unscoped rw rule on the whole KB that allows secrets (on a kind: client token it says secrets: allow), and this token's rules are narrowed to part of the KB (Maps, journals or types)"
		}
		return "", fmt.Errorf("%s: %s%s (secrets are never cached, the MCP server was not started)", tool, client.Escape(msg), hint)
	}
	return out, nil
}

func (r *resolver) readDescriptor(ctx context.Context, slug string) ([]byte, error) {
	out, err := r.call(ctx, "artifact_read", map[string]any{"path": "mcp/" + slug + ".json"})
	if err != nil {
		return nil, err
	}
	var a struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		return nil, errors.New("artifact_read: the answer is not a descriptor")
	}
	if a.Encoding == "base64" {
		b, err := base64.StdEncoding.DecodeString(a.Content)
		if err != nil {
			return nil, errors.New("artifact_read: invalid base64 content")
		}
		return b, nil
	}
	return []byte(a.Content), nil
}

// expandRef spots one ${VAR}, ${secret:...} or ${keychain:...} in a value.
var expandRef = regexp.MustCompile(`\$\{(secret:[^}]*|keychain:[^}]*|[A-Za-z_][A-Za-z0-9_]*)\}`)

// expand replaces every ${VAR} from the launcher's environment and every
// ${secret:c#N} through one secret_resolve call each. A substituted value is
// never scanned again.
func (r *resolver) expand(ctx context.Context, v string) (string, error) {
	var b strings.Builder
	last := 0
	for _, m := range expandRef.FindAllStringSubmatchIndex(v, -1) {
		b.WriteString(v[last:m[0]])
		last = m[1]
		tok := v[m[2]:m[3]]
		if strings.HasPrefix(tok, "secret:") {
			refs := contract.SecretRefs(v[m[0]:m[1]])
			if len(refs) != 1 {
				return "", errors.New("malformed secret reference")
			}
			val, err := r.secret(ctx, refs[0])
			if err != nil {
				return "", err
			}
			r.pieces = append(r.pieces, val)
			b.WriteString(val)
			continue
		}
		if strings.HasPrefix(tok, "keychain:") {
			refs := contract.KeychainRefs(v[m[0]:m[1]])
			if len(refs) != 1 {
				return "", errors.New("malformed keychain reference")
			}
			val, err := r.keychainReader().Read(ctx, refs[0].Service, refs[0].Account)
			if err != nil {
				return "", err
			}
			r.secrets = append(r.secrets, val)
			r.pieces = append(r.pieces, val)
			b.WriteString(val)
			continue
		}
		if r.tokenEnv != "" && sameEnvKey(tok, r.tokenEnv) {
			return "", fmt.Errorf("${%s} is the Cartographer token variable: a descriptor may not read it", tok)
		}
		val, ok := environValue(r.d.Environ(), tok)
		if !ok {
			return "", fmt.Errorf("${%s} is not set in the environment this launcher inherited: the client was started without it (the \"Connection closed\" case); export it before starting the client", tok)
		}
		r.pieces = append(r.pieces, val)
		b.WriteString(val)
	}
	b.WriteString(v[last:])
	return b.String(), nil
}

func environValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && sameEnvKey(k, name) {
			return v, true
		}
	}
	return "", false
}

// secretAnswer is one entry of a secret_resolve answer asked with targets.
type secretAnswer struct {
	Target string `json:"target"`
	Value  string `json:"value"`
}

// resolveRef is one secret_resolve call per name (a value with a newline makes
// a multi-name answer ambiguous). The answer carries the target with the value
// of the same read; a server that answers anything else cannot bind an approval
// and is refused.
func (r *resolver) resolveRef(ctx context.Context, ref contract.SecretRef, reveal bool) (secretAnswer, error) {
	out, err := r.call(ctx, "secret_resolve", map[string]any{"concept_id": ref.Concept, "names": []string{ref.Name}, "reveal": reveal, "targets": true})
	if err != nil {
		// The server's secrets_restricted text already says what to change.
		if strings.Contains(err.Error(), "secrets_restricted") {
			return secretAnswer{}, err
		}
		return secretAnswer{}, fmt.Errorf("%w (secret_resolve needs an rw rule, which on a kind: client token also says secrets: allow)", err)
	}
	var m map[string]secretAnswer
	if json.Unmarshal([]byte(out), &m) != nil {
		return secretAnswer{}, errors.New("secret_resolve: the server does not report the target of a secret reference: update the server")
	}
	a, ok := m[ref.Name]
	if !ok || a.Target == "" {
		return secretAnswer{}, fmt.Errorf("secret %s: the server named no target", ref.Key())
	}
	return a, nil
}

// secret resolves one reference and records its target for the binding check.
func (r *resolver) secret(ctx context.Context, ref contract.SecretRef) (string, error) {
	a, err := r.resolveRef(ctx, ref, true)
	if err != nil {
		return "", err
	}
	if a.Value == "" || a.Value == redactedText {
		return "", fmt.Errorf("secret %s#%s came back empty or redacted", ref.Concept, ref.Name)
	}
	r.secrets = append(r.secrets, a.Value)
	if prev, seen := r.bound[ref.Key()]; seen && prev != a.Target {
		return "", fmt.Errorf("secret %s changed target while it was being resolved; approve again", ref.Key())
	}
	r.bound[ref.Key()] = a.Target
	return a.Value, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
