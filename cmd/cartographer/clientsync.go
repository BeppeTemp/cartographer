package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/agents"
	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// pulledFileJSON/pulledArtifactJSON/pulledManifestJSON mirror the sync_pull tool's
// response shape (internal/mcpserver/tools_sync.go), decoded client-side.
type pulledFileJSON struct {
	Path       string `json:"path"`
	ContentB64 string `json:"content_b64"`
	Executable bool   `json:"executable"`
}

type pulledArtifactJSON struct {
	Kind         string                 `json:"kind"`
	Name         string                 `json:"name"`
	Source       string                 `json:"source"`
	Version      string                 `json:"version,omitempty"`
	ContentHash  string                 `json:"content_hash"`
	ApprovalHash string                 `json:"approval_hash,omitempty"`
	Signed       bool                   `json:"signed"`
	BuiltIn      bool                   `json:"built_in,omitempty"`
	Signature    *artifactsig.Signature `json:"signature,omitempty"`
	Files        []pulledFileJSON       `json:"files"`
}

type pulledManifestJSON struct {
	Revision  string               `json:"revision"`
	Artifacts []pulledArtifactJSON `json:"artifacts"`
	// Placeholders are the "kind:key" placeholders the KB cites (D262),
	// outside revision and unsigned. An older server sends none, and the
	// client falls back to the keys found in the artifacts themselves.
	Placeholders []string `json:"placeholders,omitempty"`
	// PathRegistry is the KB's declared placeholder vocabulary (paths.yaml,
	// D263), unsigned and outside revision. nil when the KB has none or the
	// server predates it.
	PathRegistry *contract.PathRegistry `json:"path_registry,omitempty"`
	// Relations is the KB's `depends_on` as the server resolved it, unsigned
	// and outside revision. A server that supports it always sends it (empty
	// arrays when the KB declares none): nil means an older server, never
	// "no relations".
	Relations *contract.Relations `json:"relations,omitempty"`
	// Inheritance is the KB's ancestor chain as the server resolved it for this
	// caller, with the artifacts a projected ancestor hands down (always sent by
	// a server that supports it, empty when none: nil means an older server).
	// InheritanceUnavailable replaces it when the server could not read the
	// chain: neither "none" nor an older server.
	Inheritance            *pulledInheritanceJSON `json:"inheritance,omitempty"`
	InheritanceUnavailable bool                   `json:"inheritance_unavailable,omitempty"`
	// RelationsUnavailable replaces Relations when the server could not read
	// them (a fresh clone has no origin/HEAD yet): the artifacts are delivered,
	// and the client must not read the absence as "no relations".
	RelationsUnavailable bool `json:"relations_unavailable,omitempty"`
	// Descendants is the KBs the pulled KB groups, answered only when the call
	// asked for them: nil is an older server (or a call that did not ask), never
	// "none" (an empty Names). DescendantsUnavailable replaces it when the
	// server could not walk `contains`. Untrusted: names are validated on use.
	Descendants            *contract.Descendants `json:"descendants,omitempty"`
	DescendantsUnavailable bool                  `json:"descendants_unavailable,omitempty"`
	// Issues are the artifacts the server left out of this response and why
	// (Manifest.Issues); server text, escaped wherever it is printed.
	Issues []string `json:"issues,omitempty"`
	// Feedback is the server's feedback.destination mode; absent means github
	// (an older server, or the default), so both ends agree.
	Feedback *struct {
		Destination string `json:"destination"`
	} `json:"feedback,omitempty"`
}

// pulledInheritanceJSON is sync_pull's `inheritance` field. Artifacts appear on a
// projected entry only; each is the ancestor's own (source kb:<entry>), signed by it.
type pulledInheritanceJSON struct {
	Ancestors []struct {
		Name      string               `json:"name"`
		Mode      string               `json:"mode"`
		Parents   []string             `json:"parents"`
		Artifacts []pulledArtifactJSON `json:"artifacts,omitempty"`
	} `json:"ancestors"`
}

// lockFilePath returns the path to the v2 multi-provider lockfile inside targetDir.
func lockFilePath(targetDir string) string {
	return filepath.Join(targetDir, provisioning.LockFileName)
}

// resolveToken returns the bearer token for cfg when cfg.Auth is true: the
// literal `token`, or the environment variable a `${NAME}` token names when
// set, otherwise the private token file
// `connect` wrote next to .cartographer.yaml (D699), otherwise "" (no
// Authorization header is sent). The file exists because an unattended run
// (sync timer, scheduled doctor) never inherits a login shell's exports.
func resolveToken(cfg *clientconfig.Config) string {
	tok, _ := resolveTokenErr(cfg)
	return tok
}

// resolveTokenErr is resolveToken plus the reason the token file was not
// usable (unsafe mode, symlink), so the preflight can name it instead of
// reporting a plain "not set".
func resolveTokenErr(cfg *clientconfig.Config) (string, error) {
	if !cfg.Auth || strings.TrimSpace(cfg.Token) == "" {
		return "", nil
	}
	if lit := cfg.LiteralToken(); lit != "" {
		return lit, nil
	}
	if v := os.Getenv(cfg.TokenEnv()); v != "" {
		return v, nil
	}
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return "", nil
	}
	// The file of this server only: the first server's token goes to no other.
	return cfg.ReadTokenFile(dir)
}

// tokenEnvName returns the environment variable resolveToken reads for cfg, or
// empty when this config sends no credential at all or a literal one. Passed to
// the client so a 401 names the variable instead of "the env var" (D222).
func tokenEnvName(cfg *clientconfig.Config) string {
	if !cfg.Auth || cfg.LiteralToken() != "" {
		return ""
	}
	return cfg.TokenEnv()
}

// tokenSpecValue is the value of a token spec ("${NAME}" or a literal), without
// the token file: what a probe made before anything is written can know.
func tokenSpecValue(spec string) string {
	c := &clientconfig.Config{Token: spec}
	if lit := c.LiteralToken(); lit != "" {
		return lit
	}
	if name := c.TokenEnv(); name != "" {
		return os.Getenv(name)
	}
	return ""
}

// candidateSet holds the sync_pull responses UNMERGED, one entry per KB, which
// is what makes a per-provider projection possible (D170): the selection has to
// happen on these responses, before any client-side merge, because
// MergeArtifacts discards candidates and the server has already merged
// KB-over-bundle inside each single-KB pull.
//
// Bare holds the response of a nameless endpoint — a server that advertises no
// KB metadata, or one asked before any KB name was known. No binding can name
// it, so it is handled separately rather than filed under an invented key.
type candidateSet struct {
	Named map[string][]contract.Artifact
	// Qualified says where each <server>/<kb> name of this set lives; nil
	// for one server.
	Qualified map[string]serverKB
	Bare      []contract.Artifact
	HasBare   bool
	// Placeholders is, per KB, the placeholder keys its sync_pull listed
	// (D262); BarePlaceholders the unnamed endpoint's. Selected per
	// projection exactly like the artifacts, by placeholdersForProjection.
	Placeholders     map[string][]string
	BarePlaceholders []string
	// Issues is, per KB, what its sync_pull said it left out of the response
	// (#1775); BareIssues the unnamed endpoint's. Selected per projection by
	// issuesForProjection, like the placeholder keys.
	Issues     map[string][]string
	BareIssues []string
	// PathRegistries is, per KB, the paths.yaml its sync_pull served (D263);
	// BarePathRegistry the unnamed endpoint's. Selected per projection by
	// pathRegistriesForProjection, like the placeholder keys.
	PathRegistries   map[string]contract.PathRegistry
	BarePathRegistry *contract.PathRegistry
	// Relations is, per KB whose sync_pull carried a `relations` field, that
	// field. A KB that answered without one (an older server) has no entry:
	// the lineage code reads that as "unknown", never as "none".
	Relations map[string]contract.Relations
	// RelationsUnavailable names the KBs whose sync_pull said it could not
	// read its relations (relations_unavailable): neither "none" nor an older
	// server.
	RelationsUnavailable map[string]bool
	// Descendants is, per KB whose sync_pull was asked for them and answered,
	// that field; a KB with no entry is "unknown" (not asked, an older server,
	// a failure), never "none". DescendantsUnavailable names the KBs whose
	// answer said the server could not walk `contains`. DescendantsRefused is
	// true when a server refused the argument (it predates it): the pull was
	// retried without it.
	Descendants            map[string]contract.Descendants
	DescendantsUnavailable map[string]bool
	DescendantsRefused     bool
	// Chains is, per KB whose sync_pull carried `inheritance`, its ancestry:
	// the precedence of a lineage reads these and nothing else, so an older
	// server (no entry) keeps D171. Projected is, per such KB, the artifacts
	// its projected ancestors handed down (source kb:<ancestor>, signed by it):
	// they join a projection that holds the KB, never another.
	Chains    map[string]provisioning.Chain
	Projected map[string][]contract.Artifact
	// Plugins are the skills, agents and hooks of the active plugins
	// (loadActivePlugins). They are not a KB's: no binding selects them and
	// kb_options does not apply, so they join each projection after the KB
	// selection (forProvider, forProjection) and before the collision drop.
	Plugins []contract.Artifact
	// FeedbackModes is, per KB, the feedback.destination mode its sync_pull
	// said ("" is github); BareFeedback the unnamed endpoint's. Selected per
	// projection by feedbackForProjection, like the placeholder keys, so a KB
	// whose pull failed never downgrades the block of a projection that does
	// not read it (a projection that does is skipped whole).
	FeedbackModes map[string]string
	BareFeedback  string
}

// feedbackForProjection returns the feedback mode of the KBs a projection
// reads, by placeholdersForProjection's selection. Across KBs off wins, then
// custom (an offer that names the wrong tracker is worse than none).
func (cs candidateSet) feedbackForProjection(cfg *clientconfig.Config, p syncProjection) string {
	if p.BundleOnly {
		return ""
	}
	if cs.HasBare {
		if p.Workspace != "" {
			return ""
		}
		if bound, explicit := cfg.BoundKBs(p.Provider); explicit && len(bound) == 0 {
			return ""
		}
		return cs.BareFeedback
	}
	kbs := p.KBs
	if p.Workspace == "" {
		kbs, _ = cfg.BoundKBs(p.Provider)
	}
	mode := ""
	for _, kb := range kbs {
		mode = mergeFeedbackMode(mode, cs.FeedbackModes[kb])
	}
	return mode
}

// pathRegistriesForProjection returns the declared vocabularies of the KBs a
// projection is bound to, KB name -> registry ("" for the unnamed endpoint),
// selected by the same rules as placeholdersForProjection. Apply merges them
// in the provider's KB order. nil when there is none.
func (cs candidateSet) pathRegistriesForProjection(cfg *clientconfig.Config, p syncProjection) map[string]contract.PathRegistry {
	if p.BundleOnly {
		return nil
	}
	out := map[string]contract.PathRegistry{}
	if cs.HasBare {
		if p.Workspace != "" || cs.BarePathRegistry == nil {
			return nil
		}
		if bound, explicit := cfg.BoundKBs(p.Provider); explicit && len(bound) == 0 {
			return nil
		}
		out[""] = *cs.BarePathRegistry
	} else {
		kbs := p.KBs
		if p.Workspace == "" {
			kbs, _ = cfg.BoundKBs(p.Provider)
		}
		for _, kb := range kbs {
			if reg, ok := cs.PathRegistries[kb]; ok {
				out[kb] = reg
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// placeholdersForProjection returns the placeholder keys a projection must
// resolve, "kind:key" -> the KBs citing it, following forProjection's rules:
// a bundle-only projection has no KB and no key, a workspace receives its own
// KBs' keys, the global projection its provider's bound KBs'. Keys from the
// unnamed endpoint carry no KB. nil when there is none.
func (cs candidateSet) placeholdersForProjection(cfg *clientconfig.Config, p syncProjection) map[string][]string {
	if p.BundleOnly {
		return nil
	}
	out := map[string][]string{}
	if cs.HasBare {
		if p.Workspace != "" {
			return nil
		}
		if bound, explicit := cfg.BoundKBs(p.Provider); explicit && len(bound) == 0 {
			return nil
		}
		for _, id := range cs.BarePlaceholders {
			out[id] = nil
		}
	} else {
		kbs := p.KBs
		if p.Workspace == "" {
			kbs, _ = cfg.BoundKBs(p.Provider)
		}
		sorted := append([]string(nil), kbs...)
		sort.Strings(sorted)
		for _, kb := range sorted {
			for _, id := range cs.Placeholders[kb] {
				out[id] = append(out[id], kb)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// issuesForProjection returns the manifest issues of the KBs a projection
// reads, following placeholdersForProjection's selection, each with its KB
// ("" for the unnamed endpoint), and the KBs read. The KB is kept so that the
// run-level list can decide the prefix once (manifestIssues, #1799).
func (cs candidateSet) issuesForProjection(cfg *clientconfig.Config, p syncProjection) ([]contract.KBIssue, []string) {
	if p.BundleOnly {
		return nil, nil
	}
	var out []contract.KBIssue
	if cs.HasBare {
		if p.Workspace != "" {
			return nil, nil
		}
		if bound, explicit := cfg.BoundKBs(p.Provider); explicit && len(bound) == 0 {
			return nil, nil
		}
		for _, is := range cs.BareIssues {
			out = append(out, contract.KBIssue{Text: is})
		}
		return out, nil
	}
	kbs := p.KBs
	if p.Workspace == "" {
		kbs, _ = cfg.BoundKBs(p.Provider)
	}
	sorted := append([]string(nil), kbs...)
	sort.Strings(sorted)
	for _, kb := range sorted {
		for _, is := range cs.Issues[kb] {
			out = append(out, contract.KBIssue{KB: kb, Text: is})
		}
	}
	return out, sorted
}

// manifestIssues is the distinct issues of every manifest of a run, in
// projection-key order: the same KB read by three providers is one line, and
// the same issue reached through a global and a workspace projection too. A
// line carries its KB's name when the run as a whole reads more than one KB.
func manifestIssues(manifests map[string]contract.Manifest) []string {
	keys := make([]string, 0, len(manifests))
	for k := range manifests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	read := map[string]bool{}
	var distinct []contract.KBIssue
	for _, k := range keys {
		for _, kb := range manifests[k].ReadKBs {
			read[kb] = true
		}
		for _, is := range manifests[k].KBIssues {
			if !slices.Contains(distinct, is) {
				distinct = append(distinct, is)
			}
		}
	}
	var out []string
	for _, is := range distinct {
		text := is.Text
		if is.KB != "" && len(read) > 1 {
			text = is.KB + ": " + text
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

// dropPullDuplicates removes from the apply results the warning of an artifact
// whose file path the client refuses when the pull already reported it with its
// remedy (pullTarget, #2540): the two say the same thing, and only the pull's
// line names the fix.
func dropPullDuplicates(results map[string]provisioning.AppliedResult, manifests map[string]contract.Manifest) {
	issues := manifestIssues(manifests)
	if len(issues) == 0 {
		return
	}
	const marker = " not installed: " + "provisioning: invalid artifact file"
	for p, r := range results {
		var kept []string
		for _, w := range r.Warnings {
			if i := strings.Index(w, marker); i > 0 {
				id := w[:i] + " not installed: "
				if slices.ContainsFunc(issues, func(is string) bool { return strings.HasPrefix(is, id) || strings.Contains(is, ": "+id) }) {
					continue
				}
			}
			kept = append(kept, w)
		}
		r.Warnings = kept
		results[p] = r
	}
}

// all returns every candidate, in a deterministic order.
func (cs candidateSet) all() []contract.Artifact {
	out := append([]contract.Artifact(nil), cs.Bare...)
	names := make([]string, 0, len(cs.Named))
	for name := range cs.Named {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, cs.Named[name]...)
	}
	return append(out, cs.Plugins...)
}

// forKBs concatenates the responses of the named KBs, in a deterministic order.
// A name with no response contributes nothing — it is not an error here: the
// caller validated the binding against /health before pulling.
func (cs candidateSet) forKBs(names []string) []contract.Artifact {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	var out []contract.Artifact
	for _, name := range sorted {
		out = append(out, cs.Named[name]...)
	}
	return out
}

// precedence is the union of the chains the pulled KBs reported: X wins over Y
// only if Y is an ancestor of X. It is empty (D171 as before) when no pull
// carried one.
func (cs candidateSet) precedence() provisioning.Precedence {
	names := make([]string, 0, len(cs.Chains))
	for n := range cs.Chains {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make(provisioning.Precedence, 0, len(names))
	for _, n := range names {
		out = append(out, cs.Chains[n])
	}
	return out
}

// projectedFor returns the artifacts the projected ancestors of the named KBs
// hand down, in a deterministic order. Only skills join a projection for now:
// an ancestor's instructions region reaches a block through the order and the
// tracked-file rules of kb-inheritance-rules, never before (D2400). A KB that
// is itself named arrives whole from its own pull, so it is not added twice.
//
// What a carrier hands down follows the carrier's own options: a KB with
// `artifacts: false` installs none of what it carries, whatever the ancestor's
// options are (the ancestor is not bound, so they never applied to it).
func (cs candidateSet) projectedFor(cfg *clientconfig.Config, names []string) []contract.Artifact {
	own := make(map[string]bool, len(names))
	for _, n := range names {
		own["kb:"+n] = true
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	seen := map[string]bool{}
	var out []contract.Artifact
	for _, n := range sorted {
		if !cfg.KBArtifacts(n) {
			continue
		}
		for _, a := range cs.Projected[n] {
			key := a.Kind + "\x00" + a.Name + "\x00" + a.Source
			if a.Kind != "skill" || own[a.Source] || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, a)
		}
	}
	return out
}

// projectsKB reports whether one of names carries artifacts of the projected
// ancestor kb: a projection receives them, so `approve --kb <ancestor>` must
// reach them although the ancestor is in no binding.
func (cs candidateSet) projectsKB(names []string, kb string) bool {
	for _, n := range names {
		for _, a := range cs.Projected[n] {
			if a.Source == "kb:"+kb {
				return true
			}
		}
	}
	return false
}

// forProvider returns the candidates one provider may receive.
//
// The bare endpoint is the one case bindings cannot express: there is no KB
// name to match, so every provider receives it, exactly as before D170 — a
// missing signal is not a reason to starve a client on a legacy or first-run
// server. The single exception is a provider explicitly bound to NO KBs, where
// the operator's declaration is unambiguous and is honoured.
func (cs candidateSet) forProvider(cfg *clientconfig.Config, provider string) []contract.Artifact {
	bound, explicit := cfg.BoundKBs(provider)
	if cs.HasBare {
		if explicit && len(bound) == 0 {
			return append([]contract.Artifact(nil), cs.Plugins...)
		}
		return append(append([]contract.Artifact(nil), cs.Bare...), cs.Plugins...)
	}
	// SelectForSources drops every plugin artifact and dropKBArtifacts only
	// touches kb: ones: the plugins are appended after both (decision 8).
	kept := dropKBArtifacts(cfg, provisioning.SelectForSources(cs.forKBs(bound), bound))
	kept = append(kept, cs.projectedFor(cfg, bound)...)
	return append(kept, cs.Plugins...)
}

// dropKBArtifacts removes the artifacts of every KB that has
// `knowledge_bases.<kb>.artifacts: false` (#1408), except its instructions artifact:
// the KB stays connected and its routing sentence must reach the block. It runs
// BEFORE the strict merge, so a name collision with an opted-out KB's skill no
// longer stops the sync; bundle artifacts belong to no KB and stay. The pruning
// of what was already installed is not done here: the artifacts leave the
// manifest, ComputeDiff lists them Removed and the lockfile-driven prune does
// the rest.
func dropKBArtifacts(cfg *clientconfig.Config, arts []contract.Artifact) []contract.Artifact {
	if len(cfg.KBOptions) == 0 {
		return arts
	}
	out := make([]contract.Artifact, 0, len(arts))
	for _, a := range arts {
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok && a.Kind != "instructions" && !cfg.KBArtifacts(kb) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// withoutOptedOutSkillsLines rewrites the instructions artifact of every KB
// with `artifacts: false` so its block no longer lists skills (#1408), and, in
// a bundle-only projection, of every KB it carries: a transversal KB's skills
// are not installed there, so the region must not name them. It must run on the
// manifest VerifiedManifest returned: the rewrite changes the hash the
// signature covers, and Apply trusts the Signed flag and never re-verifies.
func withoutOptedOutSkillsLines(cfg *clientconfig.Config, p syncProjection, m contract.Manifest) contract.Manifest {
	if len(cfg.KBOptions) == 0 && !p.BundleOnly {
		return m
	}
	for i, a := range m.Artifacts {
		if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok && a.Kind == "instructions" && (p.BundleOnly || !cfg.KBArtifacts(kb)) {
			m.Artifacts[i] = provisioning.WithoutSkillsLine(a)
		}
	}
	return m
}

// boundKBUnion is the set of KBs that must actually be pulled: the union of
// every connected provider's binding. A known KB nobody is bound to is not
// fetched at all.
//
// requiredBy maps each name to the providers that ask for it, so a stale
// binding can be reported with the provider that holds it rather than as an
// anonymous configuration error. anyDefault reports whether at least one
// provider has no explicit binding, which is what distinguishes "nothing is
// bound" from "nothing is known yet".
func boundKBUnion(cfg *clientconfig.Config, providers []string) (names []string, requiredBy map[string][]string, anyDefault bool) {
	requiredBy = make(map[string][]string)
	for _, p := range providers {
		bound, explicit := cfg.BoundKBs(p)
		if !explicit {
			anyDefault = true
		}
		// A transversal KB is pulled for the provider's user-level block even
		// when it is bound to nothing.
		for _, kb := range append(slices.Clone(bound), cfg.TransversalKBs(p)...) {
			if _, seen := requiredBy[kb]; !seen {
				names = append(names, kb)
			}
			if !slices.Contains(requiredBy[kb], p) {
				requiredBy[kb] = append(requiredBy[kb], p)
			}
		}
	}
	sort.Strings(names)
	return names, requiredBy, anyDefault
}

// projectionKBOrder is the KB order that sorts p's instructions sections. A
// workspace projection follows the order of the folder binding it serves
// (p.KBs: the explicit binding as written, a derived one's list), never the
// provider's global binding: Codex and OpenCode share a workspace AGENTS.md,
// and two different global orders made every sync rewrite it twice (#1809). A
// global projection keeps the provider's binding order (D182).
func projectionKBOrder(p syncProjection, global map[string][]string) []string {
	if p.Workspace != "" || p.BundleOnly {
		// A bundle-only projection holds the transversal KBs, in the order of
		// the list the projection was built with (sorted).
		return p.KBs
	}
	return global[p.Provider]
}

// kbOrderForProviders returns, for each provider in providers that has an
// EXPLICIT KB binding (D169/D170), that binding's declared KB order —
// clientconfig.ClientBinding.KBs is already an ordered YAML sequence. A
// provider with no explicit binding (bound to every known KB by default) is
// omitted, so materializeForProviders leaves its instructions block on the
// alphabetical fallback (D182 WP2).
func kbOrderForProviders(cfg *clientconfig.Config, providers []string) map[string][]string {
	out := make(map[string][]string, len(providers))
	for _, p := range providers {
		if kbs, explicit := cfg.BoundKBs(p); explicit {
			out[p] = kbs
		}
	}
	return out
}

// annotateStaleBinding appends the providers that require a KB the server no
// longer advertises. resolveKBTargets already names the KB; without this the
// operator still has to guess which client's binding to fix.
func annotateStaleBinding(err error, requiredBy map[string][]string) error {
	for kb, providers := range requiredBy {
		if strings.Contains(err.Error(), strconv.Quote(kb)) {
			sort.Strings(providers)
			return fmt.Errorf("%w (required by: %s)", err, strings.Join(providers, ", "))
		}
	}
	return err
}

// fetchMergedManifest is fetchMergedManifestFor without a KB: every projection
// is judged.
func fetchMergedManifest(cfg *clientconfig.Config) (contract.Manifest, error) {
	return fetchMergedManifestFor(cfg, "")
}

// fetchMergedManifestFor fetches the KBs' artifacts and merges them into one
// verified provisioning.Manifest, applying the same precedence rule (KB source
// wins over bundle) BuildManifest applies server-side for one KB.
//
// The merge is strict (D171) and judged per projection, as sync judges it
// (candidateSet.forProjection): two KBs claiming the same kind+name is an
// error only when one projection receives both, not the alphabetical coin flip
// preferArtifact would otherwise perform. Two KBs bound to disjoint workspaces
// may share a name (#2306). With kb set, only the projections that receive kb
// are judged, so a collision elsewhere cannot stop its approval. The result is
// the union of the projections' artifacts, one entry per source, kind and name.
// A KB no projection receives is merged alone: approve and mcp probe still see
// what it advertises.
func fetchMergedManifestFor(cfg *clientconfig.Config, kb string) (contract.Manifest, error) {
	cfg = withMergedKnown(cfg)
	// A bare name two servers serve says which spellings to use.
	if err := cfg.Moved(kb, cachedKBs(cfg)); err != nil {
		return contract.Manifest{}, err
	}
	kb = cfg.RunName(kb)
	server, _, err := cfg.Resolve(kb, cachedKBs(cfg))
	if err != nil {
		return contract.Manifest{}, err
	}
	kbs := slices.Clone(cfg.KnownKBs)
	lateCheck := false
	// A qualified name says its server, whose URL may be a per-KB endpoint.
	owner := cfg
	if server, _, err := cfg.Resolve(kb, nil); err == nil && slices.Contains(activeServers(cfg), server) {
		if owner, err = serverView(cfg, server); err != nil {
			return contract.Manifest{}, err
		}
	}
	perKB := client.PerKBName(owner.ServerURL)
	projections := approveProjections(cfg)
	if perKB != "" {
		// A per-KB endpoint serves its own KB only: the other KBs of the
		// server are not this client's (#2172).
		kbs = []string{perKB}
		if _, bare, ok := clientconfig.SplitQualified(kb); ok && bare == perKB {
			kbs = []string{kb}
		}
	} else {
		// approve judges what sync will pull: the known KBs and the ones the
		// projections are bound to, not yet synced (#2349). With kb set, only
		// the KBs of the projections that receive it.
		bound := false
		for _, p := range projections {
			if slices.Contains(p.KBs, kb) {
				bound = true
			}
		}
		// A KB in no binding may still be a projected ancestor of a bound one,
		// which only the pull tells: then every projection is pulled and the
		// check below runs on what came back.
		widen := kb != "" && !bound && !slices.Contains(cfg.KnownKBs, kb)
		for _, p := range projections {
			if kb != "" && !widen && !slices.Contains(p.KBs, kb) {
				continue
			}
			for _, k := range p.KBs {
				if !slices.Contains(kbs, k) {
					kbs = append(kbs, k)
				}
			}
		}
		lateCheck = widen && len(kbs) > 0
	}
	notBound := func() error {
		return fmt.Errorf("KB %s is not bound to any folder and not synced yet (not in known_kbs); bind it with cartographer workspace bind or run cartographer sync first, then retry", escapeControl(kb))
	}
	cs, failed, err := fetchCandidatesPartial(cfg, kbs)
	if err != nil {
		if lateCheck {
			// The KB may only have been a projected ancestor: with the pull
			// failed, what the operator can act on is the binding.
			return contract.Manifest{}, notBound()
		}
		return contract.Manifest{}, err
	}
	if lateCheck {
		reachable := false
		for _, p := range projections {
			reachable = reachable || cs.projectsKB(p.KBs, kb)
		}
		if !reachable {
			// Neither synced, bound nor projected: nothing here can see it (#2347).
			return contract.Manifest{}, notBound()
		}
	}
	// A failure of a known KB stays fatal; a bound-only KB (not mounted,
	// unreadable) leaves out the projections that need it, as sync does.
	unavailable := map[string]bool{}
	for _, f := range failed {
		// Another server's KB cannot change what is judged of one server's.
		other, _, _ := cfg.Resolve(f.KB, cachedKBs(cfg))
		if perKB != "" || slices.Contains(cfg.KnownKBs, f.KB) && (server == "" || other == "" || other == server) {
			return contract.Manifest{}, f.Err
		}
		unavailable[f.KB] = true
		fmt.Fprintf(os.Stderr, "warning: %s is bound but could not be pulled; collisions with it were not checked: %v\n", escapeControl(f.KB), f.Err)
	}
	pins, err := pinnedPublicKeys(cfg)
	if err != nil {
		return contract.Manifest{}, err
	}
	if cs.HasBare {
		// A server that names no KB has no binding to judge: one merge of
		// everything it serves, as sync's fail-closed projections cannot be
		// expressed against it.
		merged, err := mergeAcrossPlugins(cs.all(), cs.precedence(), nil, nil)
		if err != nil {
			return contract.Manifest{}, err
		}
		m, err := verifiedManifest(merged, pins, cfg.SigningKeys, cs.Qualified)
		m.Servers = servedBy(cs.Qualified)
		return m, err
	}
	var out contract.Manifest
	seen := map[string]bool{}
	first := true
	add := func(arts []contract.Artifact, inherited []string, prec provisioning.Precedence) error {
		merged, err := mergeAcrossPlugins(arts, prec, nil, nil)
		if err != nil {
			return err
		}
		m, err := verifiedManifest(merged, pins, cfg.SigningKeys, cs.Qualified)
		if err != nil {
			return err
		}
		m = provisioning.WithInheritedSkillNames(m, provisioning.NearestFirst(inherited, cs.precedence()), provisioning.InheritedSkillNamesMax)
		if first {
			out, out.Artifacts, first = m, nil, false
		}
		for _, a := range m.Artifacts {
			if key := a.Source + "\x00" + a.Kind + "\x00" + a.Name; !seen[key] {
				seen[key] = true
				out.Artifacts = append(out.Artifacts, a)
			}
		}
		return nil
	}
	reached := map[string]bool{}
	judged := 0
	for _, p := range projections {
		if kb != "" && !slices.Contains(p.KBs, kb) && !cs.projectsKB(p.KBs, kb) {
			continue
		}
		if needsAny(p.KBs, unavailable) {
			continue
		}
		for _, k := range p.KBs {
			reached[k] = true
		}
		judged++
		if err := add(cs.forProjection(cfg, p), p.lineageKBs(), cs.precedenceFor(p)); err != nil {
			if label := p.Label(); label != "" {
				err = fmt.Errorf("%s: %w%s", label, err, lineageCollisionHint(p, err))
			}
			return contract.Manifest{}, err
		}
	}
	for _, k := range kbs {
		if reached[k] || unavailable[k] || (kb != "" && k != kb) {
			continue
		}
		// A provider that failed to resolve its projections (allProjectionsPartial)
		// lands here too: its KBs are merged alone, with no collision check
		// among them; sync reports that provider.
		if err := add(dropKBArtifacts(cfg, cs.forKBs([]string{k})), nil, cs.precedence()); err != nil {
			return contract.Manifest{}, err
		}
	}
	if judged == 0 && first {
		return contract.Manifest{}, nil
	}
	out.Artifacts = kbShadowsBundle(out.Artifacts)
	// What each KB declares for its keys: an approval binds the paths its
	// placeholders resolve to, which a KB's own declaration takes part in.
	out.PathRegistries = maps.Clone(cs.PathRegistries)
	out.Servers = servedBy(cs.Qualified)
	return out, nil
}

// servedBy is the server of each KB name of home; nil with one server.
func servedBy(home map[string]serverKB) map[string]string {
	if home == nil {
		return nil
	}
	out := make(map[string]string, len(home))
	for name, h := range home {
		out[name] = h.Server
	}
	return out
}

// kbShadowsBundle drops a bundle artifact when a KB ships the same kind and
// name: the precedence one merge applies (a KB wins over the bundle) holds
// inside each projection, and the union of projections must keep it. The
// merge ranks a KB against the bundle only: a plugin claiming a KB's name
// never reaches the union (DropPluginCollisions drops both claimants).
func kbShadowsBundle(arts []contract.Artifact) []contract.Artifact {
	fromKB := map[string]bool{}
	for _, a := range arts {
		if strings.HasPrefix(a.Source, "kb:") {
			fromKB[a.Kind+"\x00"+a.Name] = true
		}
	}
	out := arts[:0:0]
	for _, a := range arts {
		if !strings.HasPrefix(a.Source, "kb:") && fromKB[a.Kind+"\x00"+a.Name] {
			continue
		}
		out = append(out, a)
	}
	return out
}

// approveProjections are the projections the connected providers have now: one
// per provider in the default scope, a bundle-only one and one per bound
// workspace in workspace scope. A provider whose workspaces cannot be resolved
// is left out (sync reports it); with no connected provider the whole known
// set is one projection, as before workspaces existed.
func approveProjections(cfg *clientconfig.Config) []syncProjection {
	ps, _ := allProjectionsPartial(cfg, cfg.Agents, "")
	if len(cfg.Agents) == 0 {
		ps = []syncProjection{globalProjection("", "", cfg.KnownKBs)}
	}
	return ps
}

// fetchCandidates connects to cfg.ServerURL, discovers the live per-KB
// tool-name prefixes from /health (D120: resolveKBTargets), and calls
// sync_pull — qualified with each target's advertised prefix — once per KB
// target (cfg.KnownKBs, or the server's default single-KB endpoint when empty),
// decoding each artifact's in-memory file contents (base64).
//
// It returns the artifacts UNMERGED, each still carrying the source it came
// from, so a caller can decide what to do with a kind+name several KBs claim
// (fetchMergedManifest refuses it; collisionsForProvider reports only the ones
// a given provider would actually be exposed to).
func fetchCandidates(cfg *clientconfig.Config, kbNames []string) (candidateSet, error) {
	cs, failed, err := fetchCandidatesPartial(cfg, kbNames)
	if len(failed) > 0 {
		// The failures precede any fatal error in target order, so the first
		// one is the error the all-or-nothing callers always reported.
		return cs, failed[0].Err
	}
	return cs, err
}

// kbPullFailure is one named KB whose sync_pull could not be used: the call
// failed, or its response did not decode or verify. Err is already worded for
// the operator and names the KB.
type kbPullFailure struct {
	KB  string
	Err error
}

// withWholeGrantRemedy appends the remedy to a pull the server refused with
// needs_whole_kb (the token reads the KB only in part): a KB bound explicitly
// is pulled and fails, where one held by lineage is left out (#2760).
func withWholeGrantRemedy(kb string, err error) error {
	if err == nil || !strings.Contains(err.Error(), "needs_whole_kb") {
		return err
	}
	k := escapeControl(kb)
	return fmt.Errorf("%w; give the token a whole-KB grant on %s, or unbind it (`cartographer client unbind <provider> %s`)", err, k, k)
}

// fetchCandidatesPartial is fetchCandidates for a caller that can go on
// without some KBs (#350): a named KB whose pull fails is recorded in the
// returned failures, in target order, and the others are still returned. What
// no single KB can be blamed for stays fatal: /health, target resolution, the
// server's unnamed endpoint, and two KBs serving one artifact with different
// signatures.
func fetchCandidatesPartial(cfg *clientconfig.Config, kbNames []string) (candidateSet, []kbPullFailure, error) {
	return fetchCandidatesAsking(cfg, kbNames, nil)
}

// fetchCandidatesAsking is fetchCandidatesPartial that also asks the pulls of
// the KBs in askDescendants for the KBs they group (`descendants: true`).
func fetchCandidatesAsking(cfg *clientconfig.Config, kbNames []string, askDescendants map[string]bool) (candidateSet, []kbPullFailure, error) {
	if servers := activeServers(cfg); len(servers) > 1 {
		return pullServers(cfg, servers, kbNames, askDescendants)
	}
	health, err := serverClient(cfg).Health(probeTimeout)
	if err != nil {
		return candidateSet{Named: make(map[string][]contract.Artifact), Placeholders: make(map[string][]string), PathRegistries: make(map[string]contract.PathRegistry)}, nil, fmt.Errorf("health: %w", err)
	}
	return pullCandidatesAsking(cfg, health, kbNames, askDescendants)
}

// serverClient is a client of cfg's server, carrying its token only.
func serverClient(cfg *clientconfig.Config) *client.MCPClient {
	return client.New(cfg.ServerURL, resolveToken(cfg)).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).WithTokenEnv(tokenEnvName(cfg))
}

// newCandidateSet is an empty candidate set with the machine's plugins.
func newCandidateSet(cfg *clientconfig.Config) candidateSet {
	return candidateSet{Named: make(map[string][]contract.Artifact), Placeholders: make(map[string][]string), PathRegistries: make(map[string]contract.PathRegistry), Relations: make(map[string]contract.Relations), Chains: make(map[string]provisioning.Chain), Projected: make(map[string][]contract.Artifact), Issues: make(map[string][]string), FeedbackModes: make(map[string]string), Plugins: loadActivePlugins(cfg).Artifacts}
}

// pullCandidatesPartial is fetchCandidatesPartial after /health: a caller that
// already holds the response (doctor, via serverFacts) passes it instead of
// probing the server again.
func pullCandidatesPartial(cfg *clientconfig.Config, health *client.Health, kbNames []string) (candidateSet, []kbPullFailure, error) {
	return pullCandidatesAsking(cfg, health, kbNames, nil)
}

// pullCandidatesAsking is pullCandidatesPartial with askDescendants (see
// fetchCandidatesAsking). It asks cfg's server only.
func pullCandidatesAsking(cfg *clientconfig.Config, health *client.Health, kbNames []string, askDescendants map[string]bool) (candidateSet, []kbPullFailure, error) {
	cs := newCandidateSet(cfg)
	token := resolveToken(cfg)
	tokenEnv := tokenEnvName(cfg)
	// A selection the server no longer advertises costs only the providers that
	// name it: it is a failure of that KB (#2199), like a pull that failed, and
	// the others are still pulled.
	var stale []kbPullFailure
	if health != nil && health.KBs != nil {
		mounted := make(map[string]bool, len(*health.KBs))
		for _, kb := range *health.KBs {
			mounted[kb.Name] = true
		}
		var live []string
		for _, name := range kbNames {
			if mounted[name] {
				live = append(live, name)
			} else {
				stale = append(stale, kbPullFailure{KB: name, Err: staleSelectionError(escapeControl(name))})
			}
		}
		if len(stale) > 0 {
			kbNames = live
			if len(live) == 0 {
				return cs, stale, nil
			}
		}
	}
	// A Cartographer server (it names its version, as a bare test double or a
	// pre-multi-KB peer does not) that lists no KB to this caller has nothing to pull: the bare
	// call resolveKBTargets would make for an empty selection is answered with
	// "kb parameter required", which would fail the sync that has to remove
	// what a follower of the server held (the listed, empty answer).
	if len(kbNames) == 0 && health.IsServer() && health.KBs != nil && len(*health.KBs) == 0 {
		return cs, nil, nil
	}
	targets, err := resolveKBTargets(health, kbNames)
	if err != nil {
		return cs, nil, err
	}

	// The pulls run concurrently (#362): each one can wait on a server-side
	// git fetch of its KB, and the server serializes git work per KB only, so
	// in series a sync costs the sum of those waits. Everything order-sensitive
	// — which error is reported, the signature dedup over seen — runs below,
	// in target order, so the outcome is the one the sequential loop gave.
	results := make([]pullResult, len(targets))
	sem := make(chan struct{}, maxConcurrentPulls)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			c := client.New(cfg.ServerURL, token).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).WithTokenEnv(tokenEnv).WithKB(target.Name)
			results[i] = pullTargetAsking(c, target, askDescendants[target.Name])
		}()
	}
	wg.Wait()

	for _, res := range results {
		if res.descendantsRefused {
			cs.DescendantsRefused = true
		}
	}

	seen := make(map[string]contract.Artifact)
	failed := stale

	for i, target := range targets {
		res := results[i]
		if res.callErr != nil || res.err != nil {
			err := res.err
			if res.callErr != nil {
				if target.Name == "" {
					err = fmt.Errorf("sync_pull: %w", res.callErr)
				} else {
					err = fmt.Errorf("sync_pull (kb=%s): %w", escapeControl(target.Name), res.callErr)
				}
			} else if target.Name != "" {
				err = fmt.Errorf("kb=%s: %w", escapeControl(target.Name), res.err)
			}
			// The unnamed endpoint is not a KB a provider is bound to, so
			// there is nothing to skip around: it stays fatal.
			if target.Name == "" {
				return cs, failed, err
			}
			failed = append(failed, kbPullFailure{KB: target.Name, Err: withWholeGrantRemedy(target.Name, err)})
			continue
		}
		if res.inheritanceUnavailable && target.Name != "" {
			// The server could not read the chain: never "no ancestors". This KB's
			// pull failed for every projection that holds it, which keeps its state.
			failed = append(failed, kbPullFailure{KB: target.Name, Err: fmt.Errorf("kb=%s: the server could not read its ancestors (inheritance_unavailable); its projections keep their state until it can", escapeControl(target.Name))})
			continue
		}
		if target.Name == "" {
			cs.BareFeedback = mergeFeedbackMode(cs.BareFeedback, res.feedback)
		} else if res.feedback != "" {
			cs.FeedbackModes[target.Name] = res.feedback
		}
		for _, a := range res.artifacts {
			key := a.Kind + "\x00" + a.Name + "\x00" + a.Source
			if previous, exists := seen[key]; exists && !sameSignature(previous.Signature, a.Signature) {
				return cs, failed, fmt.Errorf("sync_pull: conflicting signatures for %s/%s", escapeControl(a.Kind), escapeControl(a.Name))
			}
			seen[key] = a
			if target.Name == "" {
				cs.Bare = append(cs.Bare, a)
				cs.HasBare = true
			} else {
				cs.Named[target.Name] = append(cs.Named[target.Name], a)
			}
		}
		for _, a := range res.projected {
			// The same ancestor reached through two KBs must be one artifact.
			key := a.Kind + "\x00" + a.Name + "\x00" + a.Source
			if previous, exists := seen[key]; exists && (!sameSignature(previous.Signature, a.Signature) || previous.ContentHash != a.ContentHash || previous.ApprovalHash != a.ApprovalHash) {
				return cs, failed, fmt.Errorf("sync_pull: conflicting signatures for %s/%s", escapeControl(a.Kind), escapeControl(a.Name))
			}
			seen[key] = a
		}
		if target.Name == "" {
			cs.BarePlaceholders = append(cs.BarePlaceholders, res.placeholders...)
			cs.BarePathRegistry = res.pathRegistry
			cs.BareIssues = append(cs.BareIssues, res.issues...)
		} else {
			if len(res.issues) > 0 {
				cs.Issues[target.Name] = res.issues
			}
			if len(res.placeholders) > 0 {
				cs.Placeholders[target.Name] = res.placeholders
			}
			if res.pathRegistry != nil {
				cs.PathRegistries[target.Name] = *res.pathRegistry
			}
			if res.relations != nil {
				cs.Relations[target.Name] = *res.relations
			}
			if res.descendants != nil {
				if cs.Descendants == nil {
					cs.Descendants = map[string]contract.Descendants{}
				}
				cs.Descendants[target.Name] = *res.descendants
			}
			if res.descendantsUnavailable {
				if cs.DescendantsUnavailable == nil {
					cs.DescendantsUnavailable = map[string]bool{}
				}
				cs.DescendantsUnavailable[target.Name] = true
			}
			if res.chain != nil {
				cs.Chains[target.Name] = *res.chain
				cs.Projected[target.Name] = res.projected
			}
			if res.relationsUnavailable {
				if cs.RelationsUnavailable == nil {
					cs.RelationsUnavailable = map[string]bool{}
				}
				cs.RelationsUnavailable[target.Name] = true
			}
		}
		// A KB that answered with no artifacts at all still counts as answered:
		// without this, a provider bound only to it would fall through the
		// "nothing was pulled" branch instead of correctly receiving nothing.
		if target.Name != "" {
			if _, ok := cs.Named[target.Name]; !ok {
				cs.Named[target.Name] = nil
			}
		} else {
			cs.HasBare = true
		}
	}

	return cs, failed, nil
}

// maxConcurrentPulls bounds the sync_pull calls fetchCandidates keeps in
// flight: enough that a handful of KBs cost the slowest one rather than the
// sum, few enough not to open a fetch against every remote of a large setup
// at once.
const maxConcurrentPulls = 4

// pullResult is one target's sync_pull outcome. callErr is the transport or
// tool error, which fetchCandidates wraps with the KB name; err is a decoding
// or integrity error, already worded for the operator.
type pullResult struct {
	artifacts    []contract.Artifact
	placeholders []string
	pathRegistry *contract.PathRegistry
	relations    *contract.Relations
	// chain is the KB's ancestry when the response carried `inheritance`;
	// projected the artifacts its projected entries handed down.
	chain     *provisioning.Chain
	projected []contract.Artifact
	// inheritanceUnavailable: the server could not read the chain.
	inheritanceUnavailable bool
	// relationsUnavailable: the server could not read the relations.
	relationsUnavailable bool
	// descendants and descendantsUnavailable are the answer to a call that
	// asked for them; descendantsRefused: the server refused the argument
	// (it predates it) and the pull was retried without it.
	descendants            *contract.Descendants
	descendantsUnavailable bool
	descendantsRefused     bool
	issues                 []string
	feedback               string
	callErr                error
	err                    error
}

// pullTarget calls sync_pull on one target and decodes and hash-checks its
// artifacts. It touches no state shared with other targets, so fetchCandidates
// can run it from several goroutines.
func pullTarget(c *client.MCPClient, target kbTarget) pullResult {
	return pullTargetAsking(c, target, false)
}

// pullTargetAsking is pullTarget that, when askDescendants is set, also asks
// for the KBs the target groups. A server that predates the argument refuses
// it (JSON-RPC -32602 naming `descendants`): that error alone, and no other, is
// retried without it, and the result says so.
func pullTargetAsking(c *client.MCPClient, target kbTarget, askDescendants bool) pullResult {
	refused := false
	raw, err := callTool(c, target, "sync_pull", syncPullArgs(askDescendants))
	if err != nil && askDescendants && refusesDescendants(err) {
		refused = true
		raw, err = callTool(c, target, "sync_pull", syncPullArgs(false))
	}
	if err != nil {
		return pullResult{callErr: err}
	}
	var pm pulledManifestJSON
	if err := json.Unmarshal(raw, &pm); err != nil {
		return pullResult{err: fmt.Errorf("sync_pull: decode response: %w", err)}
	}
	arts := make([]contract.Artifact, 0, len(pm.Artifacts))
	issues := slices.Clone(pm.Issues)
	for _, pa := range pm.Artifacts {
		// A server cannot speak for a client-side source: "plugin:<name>" is
		// built here from an approved tree and never arrives over the wire
		// (WP7). Only the bundle and the pulled KB's own artifacts do.
		if pa.Source != "bundle" && !(target.Name == "" && strings.HasPrefix(pa.Source, "kb:")) && pa.Source != "kb:"+target.Name {
			return pullResult{err: fmt.Errorf("sync_pull: %s/%s has source %q, which is neither the bundle nor the KB %q", escapeControl(pa.Kind), escapeControl(pa.Name), pa.Source, target.Name)}
		}
		art, err := decodePulledArtifact(pa, &issues)
		if err != nil {
			return pullResult{err: err}
		}
		arts = append(arts, art)
	}
	chain, projected, ierr := decodeInheritance(pm.Inheritance, target, &issues)
	if ierr != nil {
		return pullResult{err: ierr}
	}
	fb := ""
	if pm.Feedback != nil {
		fb = pm.Feedback.Destination
	}
	return pullResult{artifacts: arts, placeholders: pm.Placeholders, pathRegistry: pm.PathRegistry, relations: pm.Relations, relationsUnavailable: pm.RelationsUnavailable, descendants: pm.Descendants, descendantsUnavailable: pm.DescendantsUnavailable, descendantsRefused: refused, chain: chain, projected: projected, inheritanceUnavailable: pm.InheritanceUnavailable, issues: issues, feedback: fb}
}

// refusesDescendants reports whether err is an older server's refusal of the
// `descendants` argument: JSON-RPC -32602 (invalid params) whose text names it.
// Another code, or another argument, is the pull's own failure.
func refusesDescendants(err error) bool {
	var re *client.RemoteError
	return errors.As(err, &re) && re.RPCCode == -32602 && strings.Contains(re.Message, "descendants")
}

// decodePulledArtifact decodes and hash-checks one artifact of a sync_pull
// response, whatever carried it (the response or a projected chain entry). The
// caller has already checked the source it is allowed to claim. A file path the
// client refuses becomes a line of issues, as before.
func decodePulledArtifact(pa pulledArtifactJSON, issues *[]string) (contract.Artifact, error) {
	files := make([]contract.ArtifactFile, len(pa.Files))
	for i, pf := range pa.Files {
		data, err := base64.StdEncoding.DecodeString(pf.ContentB64)
		if err != nil {
			return contract.Artifact{}, fmt.Errorf("sync_pull: decode file %s/%s/%s: %w", escapeControl(pa.Kind), escapeControl(pa.Name), escapeControl(pf.Path), err)
		}
		files[i] = contract.ArtifactFile{Path: pf.Path, Content: data, Executable: pf.Executable}
	}
	if hasControlRune(pa.Kind) || hasControlRune(pa.Source) || hasControlRune(pa.Version) {
		return contract.Artifact{}, fmt.Errorf("sync_pull: invalid metadata for artifact %q: control characters are refused", pa.Name)
	}
	if !provisioning.ValidArtifactName(pa.Name) {
		return contract.Artifact{}, fmt.Errorf("sync_pull: invalid artifact name %q for %s", pa.Name, pa.Kind)
	}
	// A file path the client refuses costs this artifact only, for the two
	// kinds whose Apply checks every path (copyArtifactFiles): it stays in
	// the manifest so that Apply refuses it (nothing is written, an
	// installed copy keeps its lock entry) and the rest of the KB syncs.
	// Any other kind takes its bytes without looking at a path, so it
	// would install: its refusal stays fatal for the pull.
	if badPath, err := provisioning.RefusedFilePath(files); err != nil {
		if pa.Kind != "skill" && pa.Kind != "hook" {
			return contract.Artifact{}, fmt.Errorf("sync_pull: %s/%s: %w", escapeControl(pa.Kind), escapeControl(pa.Name), err)
		}
		reason, remedy := refusedFileReason(badPath, err)
		*issues = append(*issues, fmt.Sprintf("%s/%s not installed: %s; %s", escapeControl(pa.Kind), escapeControl(pa.Name), reason, remedy))
	}
	if got := provisioning.ContentHashFiles(files); got != pa.ContentHash {
		return contract.Artifact{}, fmt.Errorf("sync_pull: content hash mismatch for %s/%s", escapeControl(pa.Kind), escapeControl(pa.Name))
	}
	// The approval hash is recomputed from the files, never taken from the
	// wire: a value of the client's own scheme that differs is refused like a
	// content hash, any other (empty, another scheme) is ignored. The bundle and
	// the kinds without one (instructions) carry none.
	approval := ""
	if pa.Source != "bundle" {
		approval = contract.ApprovalHashFiles(pa.Kind, files)
		if approval != "" && strings.HasPrefix(pa.ApprovalHash, contract.ApprovalSchemeCurrent+":") && pa.ApprovalHash != approval {
			return contract.Artifact{}, fmt.Errorf("sync_pull: approval hash mismatch for %s/%s", escapeControl(pa.Kind), escapeControl(pa.Name))
		}
	}
	art := contract.Artifact{
		Kind: pa.Kind, Name: pa.Name, Source: pa.Source, Version: pa.Version,
		ContentHash: pa.ContentHash, ApprovalHash: approval, BuiltIn: pa.BuiltIn, Signature: pa.Signature, Files: files,
	}
	if art.Kind == "agent" && len(files) == 1 {
		// Derived here rather than sent (D283): a restriction the target
		// client cannot express is a client-side fact.
		art.Restriction = contract.ParseAgentRestriction(files[0].Content)
		art.Clients = contract.AgentClientsOf(files[0].Content)
	}
	return art, nil
}

// maxChainEntries bounds the ancestors one response may name: the server's
// walk stops at 64 KBs, so more is not an honest answer.
const maxChainEntries = 64

var chainNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// decodeInheritance turns the `inheritance` field of a named KB's response into
// its chain and the artifacts its projected entries hand down. What the server
// sends is untrusted: an entry's artifacts are accepted only inside a projected
// entry, with source kb:<entry name> and kind skill or instructions, each
// validated and hash-checked like the response's own; anything else fails the
// pull. nil means no field (an older server or the unnamed endpoint).
func decodeInheritance(in *pulledInheritanceJSON, target kbTarget, issues *[]string) (*provisioning.Chain, []contract.Artifact, error) {
	if in == nil || target.Name == "" {
		return nil, nil, nil
	}
	if len(in.Ancestors) > maxChainEntries {
		return nil, nil, fmt.Errorf("sync_pull: inheritance names %d ancestors, more than %d", len(in.Ancestors), maxChainEntries)
	}
	chain := provisioning.Chain{Self: target.Name, Parents: make(map[string][]string, len(in.Ancestors))}
	for _, e := range in.Ancestors {
		if !chainNameRe.MatchString(e.Name) {
			return nil, nil, fmt.Errorf("sync_pull: inheritance names an ancestor %q that is not a KB name", escapeControl(e.Name))
		}
		chain.Parents[e.Name] = []string{}
	}
	var projected []contract.Artifact
	for _, e := range in.Ancestors {
		for _, p := range e.Parents {
			if _, ok := chain.Parents[p]; ok && p != e.Name {
				chain.Parents[e.Name] = append(chain.Parents[e.Name], p)
			}
		}
		if len(e.Artifacts) > 0 && e.Mode != "projected" {
			return nil, nil, fmt.Errorf("sync_pull: inheritance entry %q carries artifacts but is not projected", escapeControl(e.Name))
		}
		for _, pa := range e.Artifacts {
			if pa.Source != "kb:"+e.Name || (pa.Kind != "skill" && pa.Kind != "instructions") {
				return nil, nil, fmt.Errorf("sync_pull: %s/%s of inheritance entry %q has source %q: a projected artifact is a skill or instructions of its own ancestor", escapeControl(pa.Kind), escapeControl(pa.Name), escapeControl(e.Name), pa.Source)
			}
			art, err := decodePulledArtifact(pa, issues)
			if err != nil {
				return nil, nil, err
			}
			projected = append(projected, art)
		}
	}
	return &chain, projected, nil
}

// collisionsForProvider narrows DetectCollisions to the ones a single provider
// would actually be exposed to: a kind+name is only a problem for it when two
// or more of the KBs bound to *it* claim the name. Two colliding KBs bound to
// two different providers are not a conflict, and reporting them as one would
// train an operator to ignore the warning.
func collisionsForProvider(candidates []contract.Artifact, boundKBs []string, prec provisioning.Precedence) []provisioning.Collision {
	// A KB that depends on another wins its names: that is no collision.
	candidates, _ = provisioning.ResolveInheritance(candidates, prec)
	bound := make(map[string]bool, len(boundKBs))
	for _, kb := range boundKBs {
		bound["kb:"+kb] = true
	}
	var out []provisioning.Collision
	for _, c := range provisioning.DetectCollisions(candidates) {
		var claiming []string
		for _, source := range c.Sources {
			if bound[source] {
				claiming = append(claiming, source)
			}
		}
		if len(claiming) >= 2 {
			out = append(out, provisioning.Collision{Kind: c.Kind, Name: c.Name, Sources: claiming})
		}
	}
	return out
}

func sameSignature(a, b *artifactsig.Signature) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Algorithm == b.Algorithm && a.KeyID == b.KeyID && a.EnvelopeVersion == b.EnvelopeVersion && a.Value == b.Value
}

func pinnedPublicKeys(cfg *clientconfig.Config) (map[string][]ed25519.PublicKey, error) {
	pins := make(map[string][]ed25519.PublicKey)
	for kbName, encoded := range cfg.PinsFor() {
		for _, value := range encoded {
			key, err := artifactsig.ParsePublicKey(value)
			if err != nil {
				return nil, fmt.Errorf("invalid signing key pin for KB %q: %w", kbName, err)
			}
			pins[kbName] = append(pins[kbName], key)
		}
	}
	return pins, nil
}

// materializeForProviders applies each provider's own manifest (D170),
// persisting a single v2 LockFile at <targetDir>/.cartographer-sync.lock.json (one
// Lock entry per provider), stamped with serverVersion — the version of the
// server this state was materialized against (D142). An empty serverVersion
// means the server could not be asked, and leaves the recorded value
// unchanged: an offline sync must not erase what the client knew. The lockfile
// always lives in targetDir, but each
// provider materializes under its OWN base dir (a workspace projection writes
// into its repository), recorded in that provider's Lock so prune and verification later find the same files. There is no trust switch (D906): what a KB ships is
// installed, MCP descriptors only with an approval in approvalHashes.
// searchRoots/paths come from the loaded
// clientconfig.Config (cfg.SearchRoots/cfg.Paths) and drive placeholder expansion
// (D75 WP3) — this is the one place cmd/cartographer turns
// ApplyOptions.ExpandPlaceholders on; internal/mcpserver never does.
// portabilityOptions bundles the path-portability inputs (D75, D162): they travel
// together and a fourth positional argument in an eight-argument call is how the
// next bug gets written.
type portabilityOptions struct {
	SearchRoots []string
	Paths       map[string]string
	// Streams is where the pass reports its warnings; zero is the process's.
	Streams syncStreams
	// HeldPlugins are the plugins that cannot be read this run: their lock
	// entries are carried forward unchanged instead of pruned (heldPlugins).
	HeldPlugins map[string]bool
	// HeldKBs are the KBs the server could not mount this run (heldKBs): their
	// lock entries are carried forward and their region of the instructions
	// block is kept (provisioning.ApplyOptions.HeldKBs).
	HeldKBs map[string]bool
	// HeldFolders are the KBs the server could not mount whatever the
	// providers follow: a folder projection keeps the ones it carries
	// (syncProjection.heldCarried), since its list never follows the server.
	HeldFolders []string
	// HeldTransversal are, per provider in workspace scope, the transversal KBs
	// this run holds: the hold applies to the provider's bundle-only projection
	// whether or not the provider follows the server (Config.HeldTransversalKBs).
	HeldTransversal map[string][]string
	// HeldFor are the providers the hold applies to: the ones that follow the
	// server, in their global projection. An explicit list or a workspace list
	// naming a KB the server lost is a stale selection, as before.
	HeldFor map[string]bool
	// Fleet names the held KBs of several servers; nil with one.
	Fleet *serverFleet
	// MCPTokenEnv is the token variable of the client configuration, passed on
	// to a launcher entry (Codex filters the environment).
	MCPTokenEnv  string
	MCPTokenEnvs []string
	// MCPReservedNames are the server name of Cartographer's own entry: it and
	// every "<name>-<kb>" are out of reach of a KB descriptor.
	MCPReservedNames []string
	// PruneDenied, when set, collects the workspaces whose orphaned projection
	// could not be removed for lack of permission (#2178).
	PruneDenied *[]string
	// HeldDerived are the derived repositories waiting for the operator's
	// consent: an earlier projection there is neither pruned nor updated.
	HeldDerived map[string]bool
	// WriteDenied, when set, collects the providers whose write was denied
	// (#2242): the pass goes on with the others. Nil keeps the error fatal.
	WriteDenied *[]writeDenial
	// RemovalChanged, when set, collects per provider the client file that kept
	// changing under the removal of an orphaned projection.
	RemovalChanged map[string]string
}

// portabilityFor is the options of one materialize pass, shared by sync and
// connect so the two never differ in what they hold: the derived repositories
// waiting for consent, the plugins and KBs that cannot be read this run, and the
// transversal KBs held per provider (#2845).
func portabilityFor(cfg *clientconfig.Config, streams syncStreams, held []heldKB, followers []string, heldTransversal map[string][]string) portabilityOptions {
	return portabilityOptions{HeldDerived: cfg.HeldDerivedPaths(), SearchRoots: cfg.ScanRoots(), Paths: cfg.Paths, Streams: streams, HeldPlugins: heldPlugins(cfg), HeldKBs: heldSet(held, followers), HeldFolders: heldNames(held), HeldTransversal: heldTransversal, HeldFor: stringSet(followers), MCPTokenEnv: tokenEnvName(cfg), MCPTokenEnvs: serverTokenEnvs(cfg), MCPReservedNames: cfg.ServerNames()}
}

// collecting makes a denied prune or write a collected denial instead of a
// fatal error.
func (p portabilityOptions) collecting(prune *[]string, write *[]writeDenial) portabilityOptions {
	p.PruneDenied, p.WriteDenied = prune, write
	return p
}

// sweepLeftHooks removes the hook entries left in a directory that no longer
// installs the hook (#2938), and says so. A failure is a warning: the entry
// stays and `doctor` reports it.
func sweepLeftHooks(streams syncStreams, records []provisioning.HookRecord, lockFile provisioning.LockFile, dir, provider string, dryRun bool) {
	left, verb := []provisioning.LeftHookEntry(nil), "removed"
	if dryRun {
		left, verb = provisioning.LeftHookEntries(records, lockFile, dir, provider), "would remove"
	} else {
		var err error
		if left, err = provisioning.RemoveLeftHookEntries(records, lockFile, dir, provider); err != nil {
			fmt.Fprintf(streams.err(), "warning: a left hook entry could not be removed: %s\n", escapeControl(err.Error()))
		}
	}
	for _, e := range left {
		fmt.Fprintf(streams.err(), "[%s] %s the entry of hook %q left in %s: its script is gone\n", e.Provider, verb, e.Name, escapeControl(e.File))
	}
}

// kbOrder, keyed by provider, is the KB names in that provider's explicit
// binding order (D182 WP2) — omitted or nil for a provider entry means no
// explicit binding, so its instructions block keeps the alphabetical
// fallback. See kbOrderForProviders.
func materializeForProviders(manifests map[string]contract.Manifest, projections []syncProjection, targetDir, serverVersion string, dryRun, noHeal bool, portability portabilityOptions, kbOrder map[string][]string, approvalHashes ...map[string]string) (map[string]provisioning.AppliedResult, error) {
	lockPath := lockFilePath(targetDir)
	lockFile, err := provisioning.ReadLockFile(lockPath)
	if err != nil {
		return nil, readLockError(lockPath, err)
	}
	// Read before an orphaned projection is pruned: its record is evidence.
	hookRecords := provisioning.HookRecords(lockFile, targetDir)

	// The launcher a client starts for a descriptor with a secret reference or a
	// header it cannot carry. Without one such a descriptor is skipped, never
	// emitted half-working.
	mcpLauncher, launcherErr := bridgeCommand()
	if launcherErr != nil || !filepath.IsAbs(mcpLauncher) {
		mcpLauncher = ""
	}
	var mcpLauncherEnv []string
	if portability.MCPTokenEnv != "" {
		mcpLauncherEnv = []string{portability.MCPTokenEnv}
	}
	results := make(map[string]provisioning.AppliedResult, len(projections))
	var approvedMCP map[string]string
	if len(approvalHashes) > 0 {
		approvedMCP = approvalHashes[0]
	}
	// Validate every authorized local command for every destination before any
	// provider file or lockfile can change, and — for a workspace projection —
	// check the repository hygiene rules too (D193 WP5). Both refusals are free
	// here: nothing has been written yet. The projection is carried into errors
	// so a failed multi-projection sync identifies the configuration it
	// protected.
	skippedProjections := map[string]bool{}
	for _, p := range projections {
		if p.Unreadable != "" {
			fmt.Fprintf(portability.Streams.err(), "warning: workspace %s: %s projection skipped: %s\n", escapeControl(p.Workspace), p.Provider, escapeControl(p.Unreadable))
			skippedProjections[projectionKey(p)] = true
			continue
		}
		// Preflight the projection's OWN view: validating the whole candidate
		// set would fail a sync over a local command belonging to a KB this
		// projection is not even bound to (D170).
		if err := provisioning.PreflightStdioMCP(manifests[projectionKey(p)], provisioning.ApplyOptions{Provider: configurator.Provider(p.Provider), BaseDir: p.BaseDir, Scope: p.Scope, ApprovedMCP: approvedMCP, MCPLauncher: mcpLauncher,
			// A descriptor's command may cite placeholders: the command checked is the resolved one.
			ExpandPlaceholders: true, SearchRoots: portability.SearchRoots, Paths: portability.Paths, PathRegistries: manifests[projectionKey(p)].PathRegistries}); err != nil {
			return nil, err
		}
		if err := prepareWorkspace(portability.Streams, p, workspaceProviders(lockFile, projections, p.Workspace), dryRun, workspaceOwnership(&lockFile, projections, manifests, p.Workspace), derivedLocalFiles(projections, p.Workspace)...); err != nil {
			if p.Derived {
				// Nobody asked for a derived binding on this machine (D1019):
				// one repository's clash is no reason to stop the others
				// (D1181), nor is an artifact name that cannot be projected, nor
				// a repository git cannot read (dubious ownership, a corrupt
				// index, a lock): whatever the error, the binding is skipped with
				// a warning (#1502). An explicit binding keeps the refusal.
				fmt.Fprintf(portability.Streams.err(), "warning: workspace %s: %s projection skipped: %v\n", p.Workspace, p.Provider, err)
				skippedProjections[projectionKey(p)] = true
				continue
			}
			return nil, err
		}
	}
	// A projection the lockfile still records but the configuration no longer
	// declares — a workspace that was unbound, or a provider that left
	// workspace scope — must have its files removed. Nothing else would ever
	// touch them: they are outside every remaining projection, so a later sync
	// would not see them and `doctor` would report them as residue forever.
	// This runs before the projections are applied, so the files are gone
	// before anything is written in their place.
	if !dryRun {
		orphans, err := pruneOrphanProjections(portability.Streams, &lockFile, projections, manifests, targetDir, portability.PruneDenied, portability.HeldDerived, portability.RemovalChanged)
		if err != nil {
			return nil, err
		}
		if len(orphans) > 0 {
			if err := provisioning.WriteLockFile(lockPath, lockFile); err != nil {
				return nil, fmt.Errorf("write lockfile after pruning %s: %w", strings.Join(orphans, ", "), err)
			}
		}
	}

	// Every projection is resolved in one run, against the union of what the
	// client sees (D1656): a requirement is satisfied by the global projection
	// and the ancestor workspaces too. Status resolves the same full set, so the
	// projection skipped above (a transient failure) still counts here: it only
	// is not applied, and must not flip the requirements of the others.
	resolved := resolveProjectionSet(projections, manifests, contract.ProjectOptions{Machine: provisioning.LocalMachine()})

	// plan builds what Apply of one projection takes from the lockfile as it is
	// now: the sharers of an instructions file dry-run it first (#2449).
	plan := func(p syncProjection) applyPlan {
		previous := lockFile.ForProjection(p.Key())
		manifest := manifests[projectionKey(p)]
		opts := provisioning.ApplyOptions{
			Provider:           configurator.Provider(p.Provider),
			BaseDir:            p.BaseDir,
			Scope:              p.Scope,
			DryRun:             dryRun,
			NoHeal:             noHeal,
			OpenCodeMajor:      openCodeMajorFor(p.Provider),
			ApprovedMCP:        approvedMCP,
			MCPLauncher:        mcpLauncher,
			MCPLauncherEnv:     mcpLauncherEnv,
			MCPTokenEnv:        portability.MCPTokenEnv,
			MCPTokenEnvs:       portability.MCPTokenEnvs,
			MCPReservedNames:   portability.MCPReservedNames,
			Lock:               previous,
			CoOwnedPaths:       lockFile.CoOwnedPaths(p.Key()),
			SkipLockWrite:      true,
			ExpandPlaceholders: true,
			SearchRoots:        portability.SearchRoots,
			Paths:              portability.Paths,
			// Read off the projection's manifest before the filter below,
			// which — like every Manifest copy — does not carry it (D262).
			Placeholders:   manifest.Placeholders,
			PathRegistries: manifest.PathRegistries,
			FeedbackMode:   manifest.FeedbackMode,
			KBOrder:        projectionKBOrder(p, kbOrder),
			Ancestors:      manifest.Ancestors,
			// The plugins that contribute to this manifest, built from
			// approved trees at this run (manifestPlugins).
			ActivePlugins: manifestPlugins(manifest),
		}
		// Every projection keeps the copies in the client directory, never in
		// its own base dir: a workspace is a repository (D100040).
		opts.BackupDir = filepath.Join(targetDir, provisioning.BackupDirName)
		opts.BackupScope = p.Workspace // empty is the global projection
		// What a derived projection leaves alone because git tracks the file
		// is not its to prune either: those lock entries are held out of the
		// diff Apply computes and carried forward unchanged.
		// A plugin that cannot be read this run retires nothing: its entries
		// leave the diff and are carried forward (splitHeldPlugins).
		lockForApply, held := splitHeldPlugins(previous, portability.HeldPlugins)
		// The same for a KB the server could not mount: its files, its lock
		// entries and its region of the block stay as they are.
		// A folder projection keeps the held KBs it carries; the global one
		// keeps them only for a provider that follows the server.
		var heldKBsHere map[string]bool
		if p.Scope != contract.ScopeGlobal {
			heldKBsHere = stringSet(portability.Fleet.spellings(p.heldCarried(portability.HeldFolders)))
		} else if portability.HeldFor[p.Provider] {
			heldKBsHere = portability.HeldKBs
		}
		if p.BundleOnly {
			// Its only KB-sourced entries are the transversal KBs' instructions:
			// a KB held for a failed mount must not stop the bundle and the
			// plugins of the provider, nor lose its region.
			heldKBsHere = stringSet(portability.HeldTransversal[p.Provider])
		}
		lockForApply, heldKBEntries := splitHeldKBs(lockForApply, portability.Fleet.inherited(heldKBsHere, lockForApply, manifest.Artifacts))
		for _, mf := range heldKBEntries {
			if mf.Kind == "instructions" {
				if p.Scope == contract.ScopeProject {
					opts.HeldBlockPaths = append(opts.HeldBlockPaths, mf.Path)
				}
				if kb, _ := strings.CutPrefix(mf.Source, "kb:"); !slices.Contains(opts.HeldKBs, kb) {
					opts.HeldKBs = append(opts.HeldKBs, kb)
				}
			}
		}
		opts.Lock = lockForApply
		if p.Derived && len(p.SkipKinds) > 0 {
			var rest []provisioning.ManagedFile
			for _, mf := range lockForApply.Managed {
				if slices.Contains(p.SkipKinds, mf.Kind) {
					held = append(held, mf)
				} else {
					rest = append(rest, mf)
				}
			}
			lockCopy := lockForApply
			lockCopy.Managed = rest
			opts.Lock = lockCopy
		}
		// A derived or local binding never edits a tracked file (D1019): the
		// instructions block goes to an untracked file, or nowhere.
		opts.InstructionsRel = p.InstructionsRel
		if p.InstructionsSkipped != "" {
			opts.HeldKBs = nil
			opts.NoInstructionsBlock = true
		}
		opts.LocalMode = p.InstructionsMode == clientconfig.InstructionsLocal
		opts.DropLocalBlock = p.InstructionsMode == clientconfig.InstructionsTracked || p.InstructionsMode == clientconfig.InstructionsNone
		if p.Derived {
			// Nobody ran a command: a now-tracked block is not removed.
			opts.KeepTrackedBlocks = true
			opts.HookSettingsRel = p.HookSettingsRel
		}
		opts.WithholdLocalPaths = withholdLocalPaths(p)
		opts.FolderOverride = folderOverride(p)
		opts.ReachKBs = p.reachKBs()
		if lineageInstructionsWithheld(p) {
			opts.WithholdKBs = p.lineageKBs()
		}
		// Apply only the artifacts the provider knows how to materialize in
		// this scope: unsupported kinds are neither drift nor pending, they
		// simply don't concern it.
		// The projection also derives a skill from each agent this client cannot
		// run as a subagent; status uses the same function, or drift is permanent.
		projected := resolved[projectionKey(p)].Manifest
		degraded, skipped := provisioning.ReportNotes(resolved[projectionKey(p)].Notes)
		// The client environment section names only the authorized ones: a
		// pending artifact is not announced (D1697).
		opts.Skipped = provisioning.AuthorizedSkipped(skipped, manifests[projectionKey(p)], opts)
		opts.Unplaced = provisioning.UnplacedArtifacts(manifests[projectionKey(p)], configurator.Provider(p.Provider), p.Scope)
		return applyPlan{previous, opts, projected, degraded, skipped, held, heldKBEntries}
	}
	warnInstructionsSkipped(portability.Streams.err(), projections, manifests)
	warnOverrideOmitted(portability.Streams.err(), projections)
	sharedParts := sharedInstructions(projections, skippedProjections, plan, portability.Streams.err())
	var appliedSoFar []string
	for _, p := range projections {
		if skippedProjections[projectionKey(p)] {
			continue
		}
		pl := plan(p)
		previous, opts, projected, degraded, skipped, held, heldKBEntries := pl.previous, pl.opts, pl.projected, pl.degraded, pl.skipped, pl.held, pl.heldKBEntries
		opts.InstructionsMerged = sharedParts[projectionKey(p)]
		applied, err := provisioning.Apply(projected, opts)
		if err != nil && portability.WriteDenied != nil && isWriteDenied(err) {
			// Nothing of this provider is recorded: its lock entry stays what
			// the last run wrote, so the next run retries it and judges
			// whatever the partial write left against that entry (D178). The
			// providers already applied are recorded by their checkpoint.
			d := newWriteDenial(p.Label(), p.BaseDir, err)
			fmt.Fprintf(portability.Streams.err(), "warning: %s not synced: %s\n", p.Label(), escapeControl(d.String()))
			*portability.WriteDenied = append(*portability.WriteDenied, d)
			continue
		}
		if err != nil {
			// Name what is already recorded, so a rerun is informed rather
			// than a guess about how far the previous one got.
			if len(appliedSoFar) > 0 {
				return nil, fmt.Errorf("apply %s: %w (already applied and recorded: %s)", p.Label(), err, strings.Join(appliedSoFar, ", "))
			}
			return nil, fmt.Errorf("apply %s: %w", p.Label(), err)
		}
		// Degraded/Skipped are filled here, the only path that prints the summary.
		applied.Degraded, applied.Skipped = degraded, skipped
		// D737: the tool scope is the stdio bridge in the global entry, so
		// nothing is written into a workspace for it. What a pre-D737 client
		// (D717) left in a repository is removed here, on every project
		// projection, until it is gone.
		if p.Scope == contract.ScopeProject && !(p.Derived && slices.Contains(p.SkipKinds, "mcp")) {
			lock, roots, err := provisioning.PruneServerEntry(p.BaseDir, configurator.Provider(p.Provider), applied.NewLock, dryRun)
			applied.PrunedRoots = append(applied.PrunedRoots, roots...)
			if err != nil {
				return nil, fmt.Errorf("apply %s: %w", p.Label(), err)
			}
			applied.NewLock = lock
		}
		applied.NewLock.Managed = append(applied.NewLock.Managed, held...)
		for _, mf := range heldKBEntries {
			// A held KB whose region is not in the block on disk has nothing
			// to keep: its instructions entry would claim a section that is
			// not there.
			if kb, _ := strings.CutPrefix(mf.Source, "kb:"); mf.Kind == "instructions" && slices.Contains(applied.HeldKBsWithoutSection, kb) {
				continue
			}
			if mf.Kind == "instructions" && p.Scope == contract.ScopeProject && applied.HeldSectionsPath != "" {
				mf.Path = applied.HeldSectionsPath
			}
			applied.NewLock.Managed = append(applied.NewLock.Managed, mf)
		}
		// Record the base dir only when it is not the lockfile's own
		// directory: every existing lockfile keeps its current meaning and no
		// migration runs (D141). SetProjection records it for a workspace.
		if p.BaseDir != targetDir {
			applied.NewLock.BaseDir = p.BaseDir
		}
		// An unknown live version preserves the recorded one rather than
		// blanking it (D142).
		applied.NewLock.ServerVersion = previous.ServerVersion
		// D320: an acknowledgement survives every sync; only connect sets it.
		applied.NewLock.SessionHookLimitAcked = previous.SessionHookLimitAcked
		if serverVersion != "" {
			applied.NewLock.ServerVersion = serverVersion
		}
		applied.NewLock.Worktree = p.Worktree
		// The plugin that declares the provider, so its removal can find the
		// section without reading the plugin's tree (#2136).
		if spec, ok := configurator.PluginOf(configurator.Provider(p.Provider)); ok {
			applied.NewLock.Plugin = spec.Origin
		}
		lockFile.SetProjection(p.Key(), applied.NewLock)
		results[projectionKey(p)] = applied

		// Checkpoint after every provider, not once at the end (D172). With a
		// single trailing write, a failure on provider N left providers
		// 1..N-1 with files on disk and NO lock entry: unmanaged files that
		// nothing prunes and doctor cannot see. This protects COMPLETED
		// providers; it does not make one Apply atomic, so the failed
		// provider's own partial files are still possible (D178).
		if !dryRun {
			if err := provisioning.WriteLockFile(lockPath, lockFile); err != nil {
				return nil, fmt.Errorf("write lockfile after %s: %w", p.Label(), err)
			}
			appliedSoFar = append(appliedSoFar, p.Label())
		}
	}
	sweepLeftHooks(portability.Streams, hookRecords, lockFile, targetDir, "", dryRun)
	// The block written before Apply came from the previous lock; rewrite it
	// once per workspace from the new one, so a pruned artifact leaves it and a
	// fresh binding's file-level lines are there after the first sync (#2372).
	// Identical output is not written again.
	if !dryRun {
		refreshWorkspaceExclusions(portability.Streams, projections, skippedProjections, &lockFile, manifests)
	}
	return results, nil
}

// resolveProjectionSet resolves what each projection receives: the source
// manifest after what a derived binding leaves out (D1019), then the one
// resolver (degradation and `requires`). Sync and status both call it, or a
// requirement would flip in one and not in the other and drift would be
// permanent.
func resolveProjectionSet(ps []syncProjection, manifests map[string]contract.Manifest, opts contract.ProjectOptions) map[string]contract.ProjectionResult {
	inputs := make([]contract.ProjectionInput, 0, len(ps))
	for _, p := range ps {
		m := manifests[projectionKey(p)]
		if p.InstructionsSkipped != "" {
			m = withoutInstructions(m)
		}
		if p.Derived {
			m = withoutKinds(m, p.SkipKinds)
		}
		inputs = append(inputs, contract.ProjectionInput{Key: projectionKey(p), Provider: configurator.Provider(p.Provider), Scope: p.Scope, Workspace: p.Workspace, Manifest: m})
	}
	return contract.ResolveProjections(inputs, opts)
}

// ensureBootstrapForProviders ensures the cartographer-bootstrap hook (D60,
// provisioning.EnsureBootstrapHook) is materialized and registered for every
// provider in providers, merging its ManagedFile entries into the v2 lockfile and
// persisting it (unless dryRun). Called by both `connect` and `sync`, independent
// of whether the server manifest could be fetched — the bootstrap hook is purely
// local, and it's exactly what lets a session self-heal via `cartographer sync`
// once the server becomes reachable, so it must be ensured even when connect's own
// manifest fetch is deferred (server down at connect time).
//
// A provider whose client directory the write guard refuses (a symlinked
// $HOME/.codex, D148) does not stop the others: it is returned as a warning
// naming the refused path, left out of the lockfile so the next run retries it,
// and the loop goes on. Any other error stays fatal.
func ensureBootstrapForProviders(providers []string, targetDir string, dryRun bool) ([]string, error) {
	warnings, _, err := ensureBootstrapRefusals(providers, targetDir, dryRun)
	return warnings, err
}

// ensureBootstrapDenials is ensureBootstrapForProviders for `sync`: a provider
// whose hook cannot be written for lack of permission is returned as a denial
// instead of failing the others (#2242).
func ensureBootstrapDenials(providers []string, targetDir string, dryRun bool, changed map[string]string) ([]string, []writeDenial, error) {
	var denied []writeDenial
	warnings, _, err := ensureBootstrap(providers, targetDir, dryRun, &denied, changed)
	return warnings, denied, err
}

// ensureBootstrapRefusals is ensureBootstrapForProviders that also names, per
// provider, the hooks the guard refused (#1693), for the connect summary.
func ensureBootstrapRefusals(providers []string, targetDir string, dryRun bool) ([]string, map[string][]string, error) {
	return ensureBootstrap(providers, targetDir, dryRun, nil, map[string]string{})
}

func ensureBootstrap(providers []string, targetDir string, dryRun bool, denied *[]writeDenial, changed map[string]string) ([]string, map[string][]string, error) {
	lockPath := lockFilePath(targetDir)
	lockFile, err := provisioning.ReadLockFile(lockPath)
	if err != nil {
		return nil, nil, readLockError(lockPath, err)
	}

	var warnings []string
	refused := map[string][]string{}
	for _, p := range providers {
		lock := lockFile.ForProvider(p)
		if dryRun {
			for _, n := range provisioning.SyntheticHookDryRunNotes(targetDir, configurator.Provider(p)) {
				if !slices.Contains(warnings, n) {
					warnings = append(warnings, n)
				}
			}
		}
		newLock, err := provisioning.EnsureBootstrapHook(targetDir, configurator.Provider(p), lock, dryRun)
		if provisioning.IsRefusal(err) {
			warnings = append(warnings, fmt.Sprintf("%s: bootstrap hook not installed: %v", p, err))
			refused[p] = append(refused[p], hookPart(err, partBootstrapHook))
			if configurator.ConfigChanged(err) {
				changed[p] = configurator.UnusableConfigPath(err)
			}
			continue
		}
		if err != nil && denied != nil && isWriteDenied(err) {
			d := newWriteDenial(p, targetDir, err)
			warnings = append(warnings, fmt.Sprintf("%s: bootstrap hook not installed: %s", p, d))
			*denied = append(*denied, d)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("ensure bootstrap hook (%s): %w", p, err)
		}
		withFindings, note, findingsRoots, err := provisioning.EnsureWriteFindingsHookNote(targetDir, configurator.Provider(p), newLock, true, dryRun)
		// A root the write-findings removal took out is announced like any other.
		printPrunedRoots(os.Stdout, p, findingsRoots, dryRun)
		if note != "" {
			warnings = append(warnings, note)
		}
		if provisioning.IsRefusal(err) {
			warnings = append(warnings, fmt.Sprintf("%s: write-findings hook not installed: %v", p, err))
			refused[p] = append(refused[p], hookPart(err, partFindingsHook))
			if configurator.ConfigChanged(err) {
				changed[p] = configurator.UnusableConfigPath(err)
			}
		} else if err != nil && denied != nil && isWriteDenied(err) {
			d := newWriteDenial(p, targetDir, err)
			warnings = append(warnings, fmt.Sprintf("%s: write-findings hook not installed: %s", p, d))
			*denied = append(*denied, d)
		} else if err != nil {
			return nil, nil, fmt.Errorf("ensure write-findings hook (%s): %w", p, err)
		} else {
			newLock = withFindings
		}
		lockFile.SetProvider(p, newLock)
	}

	if !dryRun {
		if err := provisioning.WriteLockFile(lockPath, lockFile); err != nil {
			return nil, nil, fmt.Errorf("write lockfile: %w", err)
		}
	}
	return warnings, refused, nil
}

// printPrunedRoots says which provisioning roots a prune removed (or, in a dry
// run, would remove): one line per root, the path relative to the base directory.
// A root never leaves a user's home or repository without one; every place that
// prints pruned files calls it.
func printPrunedRoots(w io.Writer, label string, roots []string, dryRun bool) {
	verb := "removed"
	if dryRun {
		verb = "would remove"
	}
	for _, r := range roots {
		fmt.Fprintf(w, "[%s] %s empty directory %s\n", label, verb, escapeControl(filepath.ToSlash(r)))
	}
}

// printUnknownRoots says which recorded roots a dry run could not predict (an
// unreadable directory): never a silent gap in the list.
func printUnknownRoots(w io.Writer, label string, roots []string) {
	for _, r := range roots {
		fmt.Fprintf(w, "[%s] cannot tell whether empty directory %s would be removed (it could not be read)\n", label, escapeControl(filepath.ToSlash(r)))
	}
}

// printResolverNotes prints what the resolver decided for one projection, one
// line each. sync and status both print through it, so the two outputs cannot
// drift (AC-secrets-run-20); the verbs are the caller's (a dry run says "would").
func printResolverNotes(wr io.Writer, label string, degraded []provisioning.DegradedNote, skipped []provisioning.SkippedNote, degradedVerb, skippedVerb string) {
	for _, d := range degraded {
		fmt.Fprintf(wr, "[%s] %s: %s -> %s\n", label, degradedVerb, safeField(d.Artifact), safeField(d.As))
	}
	for _, sk := range skipped {
		fmt.Fprintf(wr, "[%s] %s: %s %s\n", label, skippedVerb, safeField(sk.Artifact), safeField(sk.Reason))
	}
}

// printApplySummary prints a one-line-per-file summary of a materialization pass.
// dir is the base-dir the artifacts were materialized into — used to print the
// resolved settings.json path in printHookRegistered (D57).
//
// dryRun is not cosmetic: Apply fills AppliedResult with what it *would* write
// when it changes nothing, so reporting those lines in the past tense describes
// a pass that never happened — precisely when the reader asked to see the plan
// before committing to it (D147).
//
// printEditedCopies says where the edits of a rewritten artifact went. The
// copies of a restored artifact are on its "restored" line, except on a dry
// run, where nothing was written yet.
// An artifact in refused was not written or removed (#3039): only where its
// copy is, when one was made, is said.
func printEditedCopies(wr io.Writer, label string, copies []provisioning.EditedCopy, restored, refused map[string]bool) {
	for _, c := range copies {
		key := c.Kind + "/" + c.Name
		name := escapeControl(key)
		subject, object, unrecorded := "your edits to "+name, "them", ""
		if c.Unrecorded {
			subject, object, unrecorded = name, "it", " (what was installed is not recorded)"
		}
		switch {
		case refused[key]:
			if !c.Planned && c.Dir != "" {
				fmt.Fprintf(wr, "[%s] kept a copy of %s in %s%s\n", label, subject, escapeControl(c.Dir), notCopied(c))
			}
		case c.Reason == "remove" && c.Planned:
			fmt.Fprintf(wr, "[%s] would keep a copy of %s before removing %s%s\n", label, subject, object, unrecorded)
		case c.Reason == "remove":
			fmt.Fprintf(wr, "[%s] kept a copy of %s in %s before removing %s%s\n", label, subject, escapeControl(c.Dir), object, unrecorded)
		case c.Planned && c.Files > 0:
			fmt.Fprintf(wr, "[%s] would keep a copy of your edits to %s%s\n", label, name, notCopied(c))
		case c.Planned:
			fmt.Fprintf(wr, "[%s] would replace %s without a copy%s\n", label, name, notCopied(c))
		case restored[key]:
		case c.Dir != "":
			fmt.Fprintf(wr, "[%s] kept a copy of your edits to %s in %s before replacing them%s\n", label, name, escapeControl(c.Dir), notCopied(c))
		default:
			fmt.Fprintf(wr, "[%s] replaced %s without a copy%s\n", label, name, notCopied(c))
		}
	}
}

// notCopied names the files of an artifact its copy left out, "" when none.
func notCopied(c provisioning.EditedCopy) string {
	if len(c.Skipped) == 0 {
		return ""
	}
	return "; not copied: " + escapeControl(strings.Join(c.Skipped, ", "))
}

// notReceived is explicit, not variadic: a caller that has the reasons of the
// descriptors a client does not receive must pass them, and one that has none
// says nil, so they cannot be dropped by omission.
func printApplySummary(wr io.Writer, dir string, results map[string]provisioning.AppliedResult, dryRun bool, notReceived map[string][]mcpNotReceived) {
	pending := pendingApprovalsApplied(results)
	// "wrote" / "would write", chosen once so every line of the pass agrees.
	verb := func(done, planned string) string {
		if dryRun {
			return planned
		}
		return done
	}
	printLeftOutCells(wr)
	// An MCP descriptor a bound client does not receive says why (mcpreach.go).
	printMCPNotReceived(wr, notReceived, dryRun, reportedMCPOf(pending))
	for _, key := range sortedKeys(results) {
		r := results[key]
		p := projectionLabel(key)
		provider, workspace := splitProjectionKey(key)
		projDir := dir
		hookScope := contract.ScopeGlobal
		if workspace != "" {
			projDir = workspace
			hookScope = contract.ScopeProject
		}
		// One line per file written, not per artifact: the instructions block is
		// one physical write shared by every mounted KB, so reporting it once per
		// KB printed three identical lines for one file, which reads like a loop
		// (D154). Only the instructions kind is collapsed — elsewhere two
		// artifacts never share a path, and a blanket dedup would hide a real bug.
		reportedInstructions := map[string]bool{}
		for _, w := range r.Written {
			if w.Kind == "instructions" {
				if reportedInstructions[w.Path] {
					continue
				}
				reportedInstructions[w.Path] = true
			}
			fmt.Fprintf(wr, "[%s] %s %s\n", p, verb("wrote", "would write"), escapeControl(w.Path))
			// The registration line reports a side effect on a shared file
			// that a dry run does not perform either.
			if !dryRun && hookRegistrationManagedFile(provider, w) {
				printHookRegistered(wr, p, provider, projDir, w, r.HookSettings, hookScope)
			}
		}
		reportedPruned := map[string]bool{}
		for _, pr := range r.Pruned {
			cleanPath := filepath.ToSlash(pr.Path)
			if pr.Kind == "instructions" && reportedPruned[cleanPath] {
				continue
			}
			// A section that left the block is "pruned" in the lock's terms, but
			// when the same pass rewrote the file the block is still there: the
			// line would say the file went away right after saying it was
			// written (#2199).
			if pr.Kind == "instructions" && reportedInstructions[pr.Path] {
				continue
			}
			reportedPruned[cleanPath] = true
			fmt.Fprintf(wr, "[%s] %s %s\n", p, verb("pruned", "would prune"), escapeControl(cleanPath))
		}
		printPrunedRoots(wr, p, r.PrunedRoots, dryRun)
		printUnknownRoots(wr, p, r.UnknownRoots)
		// A heal means a local change was discarded (D139): say so on its own
		// line instead of folding it into the ordinary writes above.
		healedArtifacts := map[string]bool{}
		for _, h := range r.Healed {
			key := h.Kind + "/" + h.Name
			if healedArtifacts[key] {
				continue
			}
			healedArtifacts[key] = true
			kept := ""
			if i := slices.IndexFunc(r.EditedCopies, func(c provisioning.EditedCopy) bool {
				return !c.Planned && c.Reason != "remove" && c.Kind == h.Kind && c.Name == h.Name
			}); i >= 0 {
				c := r.EditedCopies[i]
				if c.Dir != "" {
					kept = "; a copy of them is in " + escapeControl(c.Dir)
				}
				kept += notCopied(c)
			}
			fmt.Fprintf(wr, "[%s] %s %s from the server (local changes discarded)%s\n", p, verb("restored", "would restore"), escapeControl(key), kept)
		}
		refusedArtifacts := map[string]bool{}
		for _, a := range slices.Concat(r.Refused, r.RefusedRemovals) {
			refusedArtifacts[a.Kind+"/"+a.Name] = true
		}
		printEditedCopies(wr, p, r.EditedCopies, healedArtifacts, refusedArtifacts)
		for _, h := range r.Deduplicated {
			fmt.Fprintf(wr, "[%s] %s hook/%s (it was registered more than once)\n", p, verb("re-registered", "would re-register"), escapeControl(h.Name))
		}
		reregisteredArtifacts := map[string]bool{}
		for _, h := range r.Reregistered {
			key := h.Kind + "/" + h.Name
			if reregisteredArtifacts[key] {
				continue
			}
			reregisteredArtifacts[key] = true
			fmt.Fprintf(wr, "[%s] %s %s (its registration was missing)\n", p, verb("re-registered", "would re-register"), escapeControl(key))
		}
		movedArtifacts := map[string]bool{}
		for _, h := range r.Relocated {
			key := h.Kind + "/" + h.Name
			if movedArtifacts[key] {
				continue
			}
			movedArtifacts[key] = true
			fmt.Fprintf(wr, "[%s] %s %s to its current location\n", p, verb("moved", "would move"), escapeControl(key))
		}
		for _, d := range r.Divergent {
			fmt.Fprintf(wr, "[%s] diverged locally (%s): %s/%s at %s — `cartographer sync` restores it\n", p, escapeControl(d.Reason), escapeControl(d.Kind), escapeControl(d.Name), escapeControl(d.Path))
		}
		// A descriptor skipped for an unresolved placeholder is no unsupported
		// kind: it says which keys, and that it waits for them.
		for _, sk := range r.MCPSkipped {
			keys := make([]string, len(sk.Keys))
			for i, k := range sk.Keys {
				keys[i] = safeField(k)
			}
			fmt.Fprintf(wr, "[%s] %s: %s/%s [%s] — unresolved placeholder(s) %s; the entry is skipped until they resolve (cartographer paths list)%s\n", p, verb("skipped", "would skip"), escapeControl(sk.Artifact.Kind), escapeControl(sk.Artifact.Name), escapeControl(sk.Artifact.Source), strings.Join(keys, ", "), skippedKeysAdvice(sk.Keys))
		}
		for _, ua := range r.Unsupported {
			fmt.Fprintf(wr, "[%s] unsupported: %s/%s [%s] (not installed for this provider: its kind has no destination there, or a warning says why it was skipped)\n", p, escapeControl(ua.Kind), escapeControl(ua.Name), escapeControl(ua.Source))
		}
		// What the resolver decided for this client (D1656): an agent installed as
		// a skill, an artifact left out for a requirement, and the capabilities
		// the install leans on that nobody probed. A dry run has not installed
		// anything yet, so it says "would".
		printResolverNotes(wr, p, r.Degraded, r.Skipped, verb("degraded", "would degrade"), verb("skipped", "would skip"))
		if n := len(r.Unverified); n > 0 {
			ids := make([]string, n)
			for i, id := range r.Unverified {
				ids[i] = safeField(string(id))
			}
			fmt.Fprintf(wr, "[%s] unverified: %d capabilities (%s)\n", p, n, strings.Join(ids, ", "))
		}
		// A refusal is not one warning among others: the artifact is not
		// installed, and only the operator can clear the condition (D148).
		for _, rf := range append(slices.Clone(r.Refused), r.RefusedRemovals...) {
			// A refusal for the artifact's own content is no symlink one, whether or
			// not its warning was kept (dropPullDuplicates).
			if containsArtifact(r.RefusedInvalid, rf) || containsArtifact(r.RefusedChanged, rf) || !refusedForSymlink(rf, r.Warnings) {
				continue // the warning below names its own cause
			}
			fmt.Fprintf(wr, "[%s] %s: %s/%s [%s] — its destination is a symlink, so the write would land outside the client (list the link under providers.<provider>.allow_symlinks to follow it)\n",
				p, verb("refused", "would refuse"), escapeControl(rf.Kind), escapeControl(rf.Name), escapeControl(rf.Source))
		}
		for _, w := range r.Warnings {
			fmt.Fprintf(wr, "[%s] warning: %s\n", p, escapeControl(w))
		}
	}
	// An MCP descriptor, a hook, an executable file and a skill or agent that
	// runs or allows something unasked wait for an approval (D906, D1141): the rest of what a KB ships is installed. Once per
	// artifact, naming the providers that hold it.
	printPendingApprovalsApplied(wr, pending)
	// One line for every placeholder no provider could resolve (D262), not
	// one per provider and per occurrence: the same key missing for three
	// clients is one problem with one fix.
	var ignored []string
	if cfg, err := clientconfig.Load(dir); err == nil {
		ignored = cfg.IgnoredPaths
	}
	unresolved, fresh, decls := unresolvedAcross(results, ignored)
	if w := provisioning.UnresolvedPlaceholdersWarningMCP(unresolved, fresh, mcpOnlyAcross(results, unresolved), decls); w != "" {
		fmt.Fprintf(wr, "warning: %s\n", escapeText(w))
	}
	// Two KBs declaring one key differently (D263): the same conflict for
	// every provider bound to both, so each is printed once.
	for _, w := range registryWarningsAcross(results) {
		fmt.Fprintf(wr, "warning: %s\n", escapeControl(w))
	}
	if len(pending) > 0 {
		fmt.Fprintln(wr, "Pending artifacts require an approval: cartographer approve <kind> <name> --kb <kb> (or cartographer approve --pending for all but the MCP descriptors and what needs a per-item review; without a terminal add --yes), then cartographer sync")
	}
}

// refusedFileReason is the reason and the remedy a skill or hook refused for a
// file path is reported with, by sync and by status alike (#2540). A path with
// a control character is out of reach of the artifact tools (they refuse it,
// reads and deletes included): only git in the KB's repository can fix it.
func refusedFileReason(badPath string, err error) (reason, remedy string) {
	reason = escapeControl(strings.TrimPrefix(err.Error(), provisioning.ErrInvalidArtifactFile.Error()+": "))
	if hasControlRune(badPath) {
		return reason, "remove or rename that file with git in the KB's repository (the artifact tools refuse that path)"
	}
	return reason, "delete that file in the KB with artifact_delete, or rename it with git in the KB's repository"
}

// refusedForSymlink reports whether a refusal is the symlink one: the warning
// the refusal recorded ("<kind>/<name> not installed: <cause>", or "not
// removed") names it. Another cause (a rules file with foreign frontmatter) is
// printed by that warning alone; a refusal with no such warning keeps the
// symlink wording it has always had.
func refusedForSymlink(rf contract.Artifact, warnings []string) bool {
	prefix := rf.Kind + "/" + rf.Name + " not "
	for _, w := range warnings {
		if strings.HasPrefix(w, prefix) {
			// A link in the backup folder is not one at the destination.
			return strings.Contains(w, "symlink") && !strings.Contains(w, provisioning.ErrBackupFailed.Error())
		}
	}
	return true
}

// unresolvedAcross unions the unresolved placeholders of every applied
// projection, leaving out the ones the operator marked absent on this machine
// (D282). The reasons agree for one key across providers (same `paths:`, same
// search roots), so which one is kept does not matter. fresh holds the keys
// that projection had not already recorded as unresolved at its previous sync:
// only those are worth a line of detail. decls holds the paths.yaml
// declarations the new locks record for those keys.
func unresolvedAcross(results map[string]provisioning.AppliedResult, ignored []string) (unresolved map[string]string, fresh map[string]bool, decls map[string]contract.PathDecl) {
	unresolved, fresh, decls = map[string]string{}, map[string]bool{}, map[string]contract.PathDecl{}
	for _, r := range results {
		prior := map[string]bool{}
		for _, id := range r.PriorUnresolved {
			prior[id] = true
		}
		for id, reason := range r.NewLock.UnresolvedPlaceholders {
			if containsString(ignored, id) {
				continue
			}
			unresolved[id] = reason
			if d, ok := r.NewLock.PlaceholderDecls[id]; ok && d.Description != "" {
				decls[id] = d
			}
			if !prior[id] {
				fresh[id] = true
			}
		}
	}
	return unresolved, fresh, decls
}

// skippedKeysAdvice ends the line of a skipped MCP descriptor with the command
// of each key it waits for; past three keys `paths list`, already named on the
// line, has them.
func skippedKeysAdvice(ids []string) string {
	if len(ids) == 0 || len(ids) > 3 {
		return ""
	}
	var cmds []string
	rename := ""
	for _, id := range ids {
		if cmd, ok := okf.PathsSetCommand(id); ok {
			cmds = append(cmds, cmd)
		} else if _, key, _ := okf.SplitPlaceholderID(id); !okf.ValidPlaceholderKey(key) {
			// `paths set` refuses it: only the KB can fix it.
			rename += "; rename the key " + okf.ShownPlaceholderID(id) + " in the KB that cites it"
		} else {
			cmds = append(cmds, "cartographer paths set with the key "+okf.ShownPlaceholderID(id))
		}
	}
	if len(cmds) == 0 {
		return rename + ", then cartographer sync"
	}
	return "; run " + strings.Join(cmds, " and ") + ", then cartographer sync" + rename
}

// mcpOnlyAcross is the set of unresolved keys that, for every projection that
// lacks them, only skipped MCP descriptors cite.
func mcpOnlyAcross(results map[string]provisioning.AppliedResult, unresolved map[string]string) map[string]bool {
	out := map[string]bool{}
	for id := range unresolved {
		only := true
		for _, r := range results {
			if _, miss := r.NewLock.UnresolvedPlaceholders[id]; miss && !containsString(r.MCPOnlyUnresolved, id) {
				only = false
				break
			}
		}
		if only {
			out[id] = true
		}
	}
	return out
}

// registryWarningsAcross is the sorted, de-duplicated union of every
// projection's paths.yaml conflict warnings (D263).
func registryWarningsAcross(results map[string]provisioning.AppliedResult) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range results {
		for _, w := range r.RegistryWarnings {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	sort.Strings(out)
	return out
}

// hookRegistrationManagedFile reports whether w is the ManagedFile whose
// presence in AppliedResult.Written signals "this Apply (re)ran the hook's
// provider-native registration step" — the trigger differs by provider because
// claude/codex patch an existing shared file (settings.json/config.toml) as a
// side effect of materializing hook.json, so hook.json itself is the (always
// present) trigger for them; opencode instead generates its own dedicated
// registration artifact (the plugin wrapper, D59) as a separate ManagedFile,
// which is the trigger there — and is absent when the hook's event has no
// OpenCode equivalent (see registerOpenCodePlugin), correctly suppressing the
// message in that case.
func hookRegistrationManagedFile(provider string, w provisioning.ManagedFile) bool {
	if w.Kind != "hook" {
		return false
	}
	p := configurator.Provider(provider)
	if plugin := provisioning.HookPluginRelPath(p, w.Name, contract.ScopeGlobal); plugin != "" {
		return filepath.Base(w.Path) == filepath.Base(plugin)
	}
	if provisioning.HookRegistrationFile(p) != "" {
		return filepath.Base(w.Path) == "hook.json"
	}
	return false
}

// printHookRegistered prints the one-line confirmation that a materialized
// hook was also registered in the provider's own file: settings.json (D57),
// config.toml (D58), or its own generated plugin file (D59 — the plugin *is*
// the registration, so its own path is printed instead of a separate shared
// file).
func printHookRegistered(wr io.Writer, label, provider, dir string, w provisioning.ManagedFile, settingsRel string, scope contract.Scope) {
	registeredIn, _ := hookRegistrationTargetScoped(configurator.Provider(provider), w.Name, w.Path, settingsRel, scope)
	if registeredIn == "" {
		return
	}
	fmt.Fprintf(wr, "[%s] hook %q registered in %s\n", label, w.Name, filepath.Join(dir, registeredIn))
}

// hookRegistrationTargetScoped is the one resolution of where a hook is registered,
// relative to the scope's base directory, shared by what sync prints and what
// status predicts (#1300): the generated plugin (plugin true: the file is the
// registration itself, managedPath), else the untracked settings file of a
// derived Claude Code binding (settingsRel, #1275), else the provider's own
// file. Empty when the provider has no registration of its own.
func hookRegistrationTargetScoped(p configurator.Provider, hook, managedPath, settingsRel string, scope contract.Scope) (rel string, plugin bool) {
	switch {
	case provisioning.HookPluginRelPath(p, hook, scope) != "":
		// The generated plugin *is* the registration (D59): its own path.
		return managedPath, true
	case settingsRel != "":
		return settingsRel, false
	default:
		return provisioning.HookRegistrationFileScoped(p, scope), false
	}
}

// sortedKeys returns the keys of a map[string]provisioning.AppliedResult sorted,
// so command output is deterministic across runs.
func sortedKeys(m map[string]provisioning.AppliedResult) []string {
	return slices.Sorted(maps.Keys(m))
}

// resolveTargetProviders resolves connect's positional target and --agents CSV:
//   - no target or "all" → every detected agent;
//   - one explicit positional provider → that provider, regardless of detection;
//   - --agents → the selected validated provider subset.
//
// A positional target and --agents are deliberately mutually exclusive so a
// command cannot quietly ignore one of two conflicting selections.
func resolveTargetProviders(target, csv string) ([]string, error) {
	if csv != "" {
		if target != "" {
			return nil, fmt.Errorf("--agents cannot be used with positional provider %q", target)
		}
		return resolveProviderCSV(csv)
	}
	if target == "" || target == "all" {
		var out []string
		for _, a := range agents.Detect() {
			if a.Installed {
				out = append(out, string(a.Provider))
			}
		}
		return out, nil
	}
	return resolveProvider(target)
}

// splitProviderCSV splits a --agents value into its names, validating none:
// setup checks them after the plugins step, which may register a provider.
func splitProviderCSV(csv string) ([]string, error) {
	var names []string
	for _, part := range strings.Split(csv, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, fmt.Errorf("invalid --agents value %q (want comma-separated %s)", csv, providerNamesJoined())
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// resolveProviderCSV validates a non-empty comma-separated provider list while
// preserving its order. Repeating a provider is harmless but redundant, so it
// is represented only once in the resulting operation.
func resolveProviderCSV(csv string) ([]string, error) {
	var providers []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(csv, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, fmt.Errorf("invalid --agents value %q (want comma-separated %s)", csv, providerNamesJoined())
		}
		provider, err := resolveProvider(name)
		if err != nil {
			return nil, err
		}
		if !seen[provider[0]] {
			providers = append(providers, provider[0])
			seen[provider[0]] = true
		}
	}
	return providers, nil
}

func resolveProvider(target string) ([]string, error) {
	if _, ok := configurator.Lookup(configurator.Provider(target)); ok {
		return []string{target}, nil
	}
	return nil, fmt.Errorf("unknown provider %q (want %s)", target, providerNamesJoined())
}

// providerNamesJoined renders the supported provider identifiers for a usage
// message, from the registry rather than a hand-kept list (D137/D141: adding a
// provider must not leave stale help text behind).
func providerNamesJoined() string {
	names := make([]string, 0, len(configurator.ProviderList()))
	for _, p := range configurator.ProviderList() {
		names = append(names, string(p))
	}
	return strings.Join(names, "|")
}

// splitPositional extracts a single leading positional argument (one not starting
// with "-") from args, returning it (or def if none) and the remaining arguments to
// hand to flag.FlagSet.Parse. flag.Parse stops at the first non-flag token, so a
// positional target given before the flags (as in `connect claude --server-url …`)
// must be pulled out first.
func splitPositional(args []string, def string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return def, args
}

// parseFlagsAnywhere parses args with fs and returns the positional arguments in
// the order written, wherever they appear among the flags (`connect claude --kb x`,
// `connect --kb x claude`, `connect --kb x claude --no-input`): flag.Parse stops at
// the first non-flag token, so the loop takes it out and parses on. After a literal
// "--" everything left is positional. Binding them to names, and rejecting the
// extras, is bindPositionals (#1266).
func parseFlagsAnywhere(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		fs.Parse(args)
		rest := fs.Args()
		if len(rest) == 0 {
			return pos
		}
		// Parse stopped at a literal "--" (it consumed it): the remainder is
		// positional, even when it starts with a bare word (`connect -- claude --kb x`).
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...)
		}
		if strings.HasPrefix(rest[0], "-") && rest[0] != "-" {
			return append(pos, rest...)
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// bindPositionals assigns pos to dst in order; a positional with no destination is
// a usage error naming it (exit 2), never silently ignored (#1266).
func bindPositionals(cmd string, pos []string, dst ...*string) int {
	for i, v := range pos {
		if i >= len(dst) {
			fmt.Fprintf(os.Stderr, "Error: %s: unexpected argument %q\n", cmd, v)
			return 2
		}
		*dst[i] = v
	}
	return 0
}

// bindTargetPositional is bindPositionals for connect, reconnect and disconnect,
// whose one positional is the server (or a provider name): a second word that
// looks like a provider name is the user listing agents, so the error names the
// flag that does it (#2242).
func bindTargetPositional(cmd string, pos []string, dst *string) int {
	if len(pos) > 1 && looksLikeAgentNames(pos) {
		fmt.Fprintf(os.Stderr, "Error: %s: unexpected argument %q: to pick several agents use --agents %s\n", cmd, pos[1], strings.Join(pos, ","))
		return 2
	}
	return bindPositionals(cmd, pos, dst)
}

// looksLikeAgentNames reports whether every word is a bare provider-style name
// (no URL, path or host), which is what a list of agents looks like.
func looksLikeAgentNames(words []string) bool {
	for _, w := range words {
		if w == "" || strings.ContainsAny(w, "/:.\\") {
			return false
		}
	}
	return true
}

// noExtraArgs parses a command that takes flags only: a positional is a usage
// error naming it (exit 2), not something to drop in silence (#1266).
func noExtraArgs(fs *flag.FlagSet, args []string) int {
	return bindPositionals(fs.Name(), parseFlagsAnywhere(fs, args))
}

// versionIsComparable rejects the two cases where a version difference means
// nothing: an unknown version (a lockfile from before D142, or a sync that
// could not reach /health) and a local "dev" build, which changes with every
// `go build`. Same rule the advisory client/server skew line already applies
// in `status`.
func versionIsComparable(v string) bool { return v != "" && v != "dev" }

// serverChangeVersions returns the server versions this client's provider
// state was materialized against (D142) when they are not the version
// answering now — sorted, or nil when there is nothing to say. It is the one
// place that decides whether a server change is worth a word; the two callers
// below only phrase it.
//
// Once per invocation, not once per provider: several providers recording
// different versions is one fact about the server, not three, so the versions
// come back as one deduplicated set rather than one answer per provider.
func serverChangeVersions(dir string, providers []string, liveVersion string) []string {
	if !versionIsComparable(liveVersion) {
		return nil
	}
	lockFile, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return nil
	}
	var recorded []string
	seen := map[string]bool{}
	for _, p := range providers {
		v := lockFile.ForProvider(p).ServerVersion
		if !versionIsComparable(v) || v == liveVersion || seen[v] {
			continue
		}
		seen[v] = true
		recorded = append(recorded, v)
	}
	if len(recorded) == 0 {
		return nil
	}
	sort.Strings(recorded)
	return recorded
}

// serverChangeNotice is the wording for `status` and `doctor`: both only
// observe, so naming the repairing command is the single actionable thing they
// can offer (D143). Returns "" when there is nothing to say.
//
// `sync` does not use it — it repairs as it reports, so it has its own wording
// below (D220). The two must not collapse back into one.
func serverChangeNotice(dir string, providers []string, liveVersion string) string {
	recorded := serverChangeVersions(dir, providers, liveVersion)
	if len(recorded) == 0 {
		return ""
	}
	return fmt.Sprintf("the server changed since this client was configured (was %s, now %s) — run `cartographer reconnect` to rebuild the client configuration",
		strings.Join(recorded, ", "), liveVersion)
}

// syncServerChangeNotice is the wording for `sync`, printed before the sync
// runs — or "" when there is nothing to say. It states the fact and what this
// run does about it, and carries no imperative: the run under way already
// re-applies the current manifest, so telling the reader to reconnect ahead of
// output they have not seen reads as a prerequisite it is not (D220). It
// reports; it never escalates: the ordinary sync runs either way, and
// `reconnect` stays the user's explicit call for the residue an incremental
// sync structurally cannot see.
func syncServerChangeNotice(dir string, providers []string, liveVersion string) string {
	recorded := serverChangeVersions(dir, providers, liveVersion)
	if len(recorded) == 0 {
		return ""
	}
	return fmt.Sprintf("the server changed since this client was configured (was %s, now %s); this sync re-applies the current manifest — `cartographer reconnect` is needed only for files an older version wrote under names no longer in the managed set",
		strings.Join(recorded, ", "), liveVersion)
}

// maxPrintedField caps one KB-derived field in a summary line.
const maxPrintedField = 200

// safeField is escapeControl (one sanitiser: internal/termsafe) with a field over
// maxPrintedField runes cut with an ellipsis.
func safeField(s string) string { return client.EscapeCap(s, maxPrintedField) }

// syncPullArgs always asks the server for the bundled cartographer-cli skill
// (D1700): a current client filters it per provider (withoutCLISkill), so only
// a provider whose MCPMode is cli keeps it, and asking unconditionally means
// such a provider registered by this very run gets it without a lag. A client
// older than the filter never sends the flag, so it never receives the skill.
//
// askDescendants adds `descendants: true`, which only a binding with subtree
// sends for its own KBs; a server that predates it refuses the call
// (pullTargetAsking retries without it).
func syncPullArgs(askDescendants bool) map[string]any {
	args := map[string]any{"include_cli_skill": true}
	if askDescendants {
		args["descendants"] = true
	}
	return args
}

// droppedEntryMessage says that ReadLockFile ignored a lockfile entry whose
// path leaves the client directory (#1824) or is not where that artifact is
// installed; sync and doctor share the wording.
func droppedEntryMessage(d provisioning.DroppedEntry) string {
	where := escapeControl(d.Provider)
	if d.Workspace != "" {
		where += " (workspace " + escapeControl(d.Workspace) + ")"
	}
	if d.Misplaced {
		return fmt.Sprintf("lockfile entry %s/%s of %s ignored: path %s is not where Cartographer puts that %s; the file is left alone",
			escapeControl(d.Kind), escapeControl(d.Name), where, escapeControl(d.Path), escapeControl(d.Kind))
	}
	return fmt.Sprintf("lockfile entry %s/%s of %s ignored: path %s (or its base dir) is not inside the client directory",
		escapeControl(d.Kind), escapeControl(d.Name), where, escapeControl(d.Path))
}

// warnDroppedEntries prints the lockfile entries ReadLockFile ignores. It must
// run before anything in the command writes the lockfile: a write omits them,
// so every later read has nothing left to say (#3037). A lockfile that cannot
// be read is reported by whoever needs it.
func warnDroppedEntries(w io.Writer, dir string) {
	lf, err := provisioning.ReadLockFile(lockFilePath(dir))
	if err != nil {
		return
	}
	for _, d := range lf.Dropped {
		fmt.Fprintf(w, "warning: %s\n", droppedEntryMessage(d))
	}
}

// mergeFeedbackMode combines the modes two KBs' sync_pull reported: off wins,
// then custom, else github ("").
func mergeFeedbackMode(a, b string) string {
	rank := func(m string) int {
		switch m {
		case contract.FeedbackOff:
			return 2
		case contract.FeedbackCustom:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// applyPlan is what Apply of one projection is given.
type applyPlan struct {
	previous      provisioning.Lock
	opts          provisioning.ApplyOptions
	projected     contract.Manifest
	degraded      []provisioning.DegradedNote
	skipped       []provisioning.SkippedNote
	held          []provisioning.ManagedFile
	heldKBEntries []provisioning.ManagedFile
}

// sharedInstructions is, per projection key, the merged instructions block of
// the projections of this run whose file is one physical file (a followed
// CLAUDE.md link to AGENTS.md, codex and opencode on AGENTS.md) (#2449). It is
// computed once, before anything is written. Each sharer's own block is a dry
// Apply; a sharer whose dry Apply fails leaves its whole file out (each writer
// then renders its own block, never a merge missing a sharer's sections) with
// one warning naming the file on stderr (#2452), and a link the allow set does
// not list is no sharing: its writer is refused as before.
func sharedInstructions(projections []syncProjection, skipped map[string]bool, plan func(syncProjection) applyPlan, stderr io.Writer) map[string]*provisioning.InstructionsParts {
	type member struct {
		key string
		pl  applyPlan
	}
	groups := map[string][]member{}
	var order []string
	for _, q := range projections {
		if skipped[projectionKey(q)] {
			continue
		}
		pl := plan(q)
		real := provisioning.InstructionsRealPath(pl.opts)
		if real == "" || safewrite.CheckPath(pl.opts.BaseDir, filepath.Join(pl.opts.BaseDir, provisioning.InstructionsDestRel(pl.opts))) != nil {
			continue
		}
		if _, ok := groups[real]; !ok {
			order = append(order, real)
		}
		groups[real] = append(groups[real], member{projectionKey(q), pl})
	}
	out := map[string]*provisioning.InstructionsParts{}
	for _, real := range order {
		ms := groups[real]
		if len(ms) < 2 {
			continue
		}
		var parts []provisioning.InstructionsParts
		failed := false
		for _, m := range ms {
			o := m.pl.opts
			o.DryRun, o.SkipLockWrite = true, true
			applied, err := provisioning.Apply(m.pl.projected, o)
			if err != nil {
				failed = true
				fmt.Fprintf(stderr, "warning: %s is shared by %d clients but the block of %s could not be computed (%v): each writes its own block this sync, so they overwrite each other\n",
					real, len(ms), o.Provider, err)
				break
			}
			if applied.InstructionsParts != nil {
				parts = append(parts, *applied.InstructionsParts)
			}
		}
		if failed || len(parts) == 0 {
			continue
		}
		merged := provisioning.MergeInstructionsParts(parts)
		if provisioning.OverridesDiffer(parts) {
			var who []string
			for _, p := range parts {
				who = append(who, string(p.Provider))
			}
			sort.Strings(who)
			fmt.Fprintf(stderr, "warning: %s is shared by providers with different exclude settings (%s); the override line is left out of it\n", real, strings.Join(who, ", "))
		}
		for _, m := range ms {
			out[m.key] = &merged
		}
	}
	return out
}
