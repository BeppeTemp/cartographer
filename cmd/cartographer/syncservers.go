package main

// The pull side of a sync over several servers. A qualified KB name
// (<server>/<kb>) is an opaque KB name on this side of the wire: a server is
// only ever asked for, and only ever signs for, the bare name. It contains a
// "/", so it must never become a path component; nothing the client writes is
// named after a KB, and TestQualifiedKBNameNeverBecomesPathSeparator pins it.

import (
	"crypto/ed25519"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// serverKB is where a KB lives: its server and its name there.
type serverKB struct{ Server, KB string }

// activeServers are the servers a sync follows: the first only, for now.
func activeServers(cfg *clientconfig.Config) []string {
	names := cfg.ServerNames()
	return names[:min(1, len(names))]
}

// serverView is cfg seen as the server called name. The first server's view is
// cfg itself, so that what a caller stores on it is what gets saved.
func serverView(cfg *clientconfig.Config, name string) (*clientconfig.Config, error) {
	if names := cfg.ServerNames(); len(names) == 0 || name == "" || name == names[0] {
		return cfg, nil
	}
	return cfg.ForServer(name)
}

// kbHome maps the merged KB names of perServer (server name to the bare names
// it serves) to where each lives, and returns those names.
func kbHome(perServer map[string][]string) (names []string, home map[string]serverKB) {
	names, qualified := clientconfig.KBNames(perServer)
	home = make(map[string]serverKB, len(names))
	for _, server := range slices.Sorted(maps.Keys(perServer)) {
		for _, kb := range perServer[server] {
			name := clientconfig.QualifiedName(server, kb)
			if _, ok := qualified[name]; !ok {
				name = kb
			}
			home[name] = serverKB{Server: server, KB: kb}
		}
	}
	return names, home
}

// serverFactsResult is what one server answered to a sync.
type serverFactsResult struct {
	facts     serverFacts
	healthErr error
	// kbs are the KBs to follow; entryKBs those that get a per-KB entry.
	kbs, entryKBs []string
	held          []heldKB
	routedPath    string
}

// syncOneServerFacts asks view's server what it mounts, prints what a sync says
// about the answer, and updates view's in-memory cache of it. It writes no
// file. It sets view.HeldKBs, which the caller clears when the run ends.
func syncOneServerFacts(out, errw io.Writer, view *clientconfig.Config, dir string, targets []string, dryRun bool) serverFactsResult {
	previousKnownKBs := view.KnownKBs
	facts, healthErr := enumerateKBs(view.ServerURL, view.Auth, view.Token, view.InsecureHTTPAllowed())
	res := serverFactsResult{facts: facts, healthErr: healthErr, kbs: facts.Names}
	if healthErr != nil {
		fmt.Fprint(errw, slowSyncWarning(healthErr))
		return res
	}
	// The server that answers now may not be the one this client's state
	// was materialized against (D142): say so once, then sync normally.
	// The sync wording, not the status/doctor one: this run is the repair
	// (D220).
	if notice := syncServerChangeNotice(dir, targets, facts.Version); notice != "" {
		fmt.Fprintln(out, notice)
	}
	if facts.Listed {
		res.entryKBs = res.kbs
	}
	// A server with auth that lists no KB to this caller has not answered
	// which KBs the token reads (the token is unset or not accepted as an
	// identity): the KBs this client follows stay as they were, instead of
	// leaving for want of an answer.
	if kbListAnswer(facts, healthErr) == kbAnswerAnonymous && view.Auth && len(previousKnownKBs) > 0 {
		fmt.Fprintln(errw, "warning: the server did not list its KBs (is the token set and valid?): the KBs this client follows are left as they were")
		res.kbs = append([]string(nil), previousKnownKBs...)
		res.entryKBs = res.kbs
	}
	// A KB the server was told to serve and could not mount now is held, not
	// removed: it is not pulled (view.KnownKBs below is the live list), its
	// lock entries and region of the block stay, its per-KB entry is kept,
	// and it stays in known_kbs so the next sync still knows it.
	if facts.health != nil {
		// A transversal KB is held too when the server lists it in
		// skipped_kbs, even if the last sync did not know it: the failed
		// pull would otherwise stop the whole bundle-only projection of
		// its provider. heldKBs is the one function that decides it.
		res.held = heldKBs(previousKnownKBs, res.kbs, facts.health.SkippedKBs, declaredTransversal(view, targets))
		// Runtime only: Config.TransversalKBs leaves the held ones out of
		// the pull set, the projection and the derivation candidates.
		view.HeldKBs = heldNames(res.held)
	}
	if names := heldNames(res.held); len(names) > 0 && res.entryKBs != nil {
		res.entryKBs = withRetainedKBs(res.entryKBs, names)
	}
	// A listed, empty answer (an identified token that reads no KB) is the
	// answer a provider that follows the server follows to none: it says so,
	// for the KBs that actually leave (a KB held for a failed mount does not).
	if kbListAnswer(facts, healthErr) == kbAnswerEmpty {
		leaving := slices.ContainsFunc(previousKnownKBs, func(kb string) bool { return !slices.Contains(heldNames(res.held), kb) })
		if leaving && len(followingProviders(view, targets)) > 0 {
			prefix := ""
			if dryRun {
				prefix = "[dry-run] would remove: "
			}
			fmt.Fprintf(out, "%sthe server lists no KB for this token: every KB this client follows leaves\n", prefix)
		}
	}
	// D187: the live topology wins over the persisted one, and is persisted
	// with the rest of the server-owned cache.
	res.routedPath = facts.RoutedPath
	view.ServerRoutedPath = res.routedPath
	view.ServerMountMode = ""
	if res.routedPath != "" {
		view.ServerMountMode = "routed"
	}
	// Refresh the in-memory cache so the manifest pull resolves default
	// bindings against what the server mounts now. Persisting it comes later:
	// until the manifest is in hand, nothing on disk changes.
	view.KnownKBs = res.kbs
	return res
}

// pullServers is fetchCandidatesAsking over several servers: each is probed on
// /health and pulled with its own client and token, by bare name, and the
// answers are merged under the names kbHome gives them. kbNames are merged
// names (none means every KB of every server). Any server that does not answer
// is an error.
func pullServers(cfg *clientconfig.Config, servers, kbNames []string, askDescendants map[string]bool) (candidateSet, []kbPullFailure, error) {
	out := newCandidateSet(cfg)
	views := map[string]*clientconfig.Config{}
	healths := map[string]*client.Health{}
	perServer := map[string][]string{}
	for _, s := range servers {
		view, err := serverView(cfg, s)
		if err != nil {
			return out, nil, err
		}
		health, err := serverClient(view).Health(probeTimeout)
		if err != nil {
			return out, nil, fmt.Errorf("[%s] health: %w", s, err)
		}
		if health.KBs == nil {
			return out, nil, fmt.Errorf("[%s] the server does not name its KBs (is its token set and valid?): several servers cannot be merged", s)
		}
		views[s], healths[s], perServer[s] = view, health, []string{}
		for _, kb := range *health.KBs {
			perServer[s] = append(perServer[s], kb.Name)
		}
	}
	names, home := kbHome(perServer)
	if len(kbNames) == 0 {
		kbNames = names
	}

	var failed []kbPullFailure
	wanted := map[string][]string{}
	ask := map[string]map[string]bool{}
	for _, name := range kbNames {
		server, kb, err := cfg.Resolve(name, perServer)
		switch {
		case err != nil:
			failed = append(failed, kbPullFailure{KB: name, Err: err})
		case views[server] == nil:
			failed = append(failed, kbPullFailure{KB: name, Err: staleSelectionError(escapeControl(name))})
		default:
			wanted[server] = append(wanted[server], kb)
			if ask[server] == nil {
				ask[server] = map[string]bool{}
			}
			ask[server][kb] = askDescendants[name]
		}
	}

	for _, s := range servers {
		if len(wanted[s]) == 0 {
			continue
		}
		cs, serverFailed, err := pullCandidatesAsking(views[s], healths[s], wanted[s], ask[s])
		if err != nil {
			return out, failed, fmt.Errorf("[%s] %w", s, err)
		}
		// The merged name of a KB of this server. A name it does not list (an
		// ancestor the caller cannot read) is qualified when another does.
		display := func(kb string) string {
			qualified := clientconfig.QualifiedName(s, kb)
			if _, ok := home[qualified]; ok {
				return qualified
			}
			if _, bare := home[kb]; slices.Contains(perServer[s], kb) || (!bare && !servedElsewhere(home, kb)) {
				return kb
			}
			home[qualified] = serverKB{Server: s, KB: kb}
			return qualified
		}
		mergeCandidates(&out, cs, display)
		for _, f := range serverFailed {
			failed = append(failed, kbPullFailure{KB: display(f.KB), Err: fmt.Errorf("[%s] %w", s, f.Err)})
		}
	}
	out.Qualified = map[string]serverKB{}
	for name, h := range home {
		if name != h.KB {
			out.Qualified[name] = h
		}
	}
	return out, failed, nil
}

// servedElsewhere reports whether home holds kb under a qualified name.
func servedElsewhere(home map[string]serverKB, kb string) bool {
	for name, h := range home {
		if h.KB == kb && name != kb {
			return true
		}
	}
	return false
}

// mergeCandidates adds one server's answer to dst, renaming every KB by
// display. The artifacts' sources follow their KB's name; their signatures
// cover the bare one, which verifiedManifest restores to check them.
func mergeCandidates(dst *candidateSet, src candidateSet, display func(string) string) {
	all := func(names []string) []string {
		if names == nil {
			return nil
		}
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = display(n)
		}
		return out
	}
	restamp := func(arts []contract.Artifact) []contract.Artifact {
		out := slices.Clone(arts)
		for i, a := range out {
			if kb, ok := strings.CutPrefix(a.Source, "kb:"); ok {
				out[i].Source = "kb:" + display(kb)
			}
		}
		return out
	}
	for kb, v := range src.Named {
		dst.Named[display(kb)] = restamp(v)
	}
	for kb, v := range src.Projected {
		dst.Projected[display(kb)] = restamp(v)
	}
	for kb, v := range src.Placeholders {
		dst.Placeholders[display(kb)] = v
	}
	for kb, v := range src.PathRegistries {
		dst.PathRegistries[display(kb)] = v
	}
	for kb, v := range src.Issues {
		dst.Issues[display(kb)] = v
	}
	for kb, v := range src.FeedbackModes {
		dst.FeedbackModes[display(kb)] = v
	}
	for kb, v := range src.Relations {
		v.Resolved, v.Closure, v.Partial = all(v.Resolved), all(v.Closure), all(v.Partial)
		dst.Relations[display(kb)] = v
	}
	for kb, v := range src.Chains {
		chain := provisioning.Chain{Self: display(v.Self), Parents: map[string][]string{}}
		for child, parents := range v.Parents {
			chain.Parents[display(child)] = all(parents)
		}
		dst.Chains[display(kb)] = chain
	}
	for kb, v := range src.Descendants {
		if dst.Descendants == nil {
			dst.Descendants = map[string]contract.Descendants{}
		}
		v.Names = all(v.Names)
		dst.Descendants[display(kb)] = v
	}
	for kb, v := range src.DescendantsUnavailable {
		if dst.DescendantsUnavailable == nil {
			dst.DescendantsUnavailable = map[string]bool{}
		}
		dst.DescendantsUnavailable[display(kb)] = v
	}
	for kb, v := range src.RelationsUnavailable {
		if dst.RelationsUnavailable == nil {
			dst.RelationsUnavailable = map[string]bool{}
		}
		dst.RelationsUnavailable[display(kb)] = v
	}
	dst.DescendantsRefused = dst.DescendantsRefused || src.DescendantsRefused
}

// verifiedManifest is provisioning.VerifiedManifest for a manifest that may
// hold artifacts of qualified KBs. Such an artifact is verified under its bare
// name, with the pins of knowledge_bases.<server>/<kb> if there are any and
// the bare KB's otherwise, and is stamped with the qualified name and rehashed
// afterwards. Only a name in qualified is treated so: that map is built here,
// never taken from a server.
func verifiedManifest(m contract.Manifest, pins map[string][]ed25519.PublicKey, qualified map[string]serverKB) (contract.Manifest, error) {
	if len(qualified) == 0 {
		return provisioning.VerifiedManifest(m, pins)
	}
	out := m
	out.Artifacts, out.Skipped = nil, nil
	for _, a := range m.Artifacts {
		name := strings.TrimPrefix(a.Source, "kb:")
		home, isQualified := qualified[name]
		isQualified = isQualified && name != a.Source
		own := pins
		if isQualified {
			a.Source = "kb:" + home.KB
			if p := pins[name]; len(p) > 0 {
				own = map[string][]ed25519.PublicKey{home.KB: p}
			}
		}
		one := m
		one.Artifacts = []contract.Artifact{a}
		verified, err := provisioning.VerifiedManifest(one, own)
		if err != nil {
			if isQualified {
				err = fmt.Errorf("[%s] %w", home.Server, err)
			}
			return contract.Manifest{}, err
		}
		if isQualified {
			for i := range verified.Artifacts {
				v := &verified.Artifacts[i]
				v.Source = "kb:" + name
				v.ContentHash = provisioning.ContentHashFiles(v.Files)
				if v.ApprovalHash != "" {
					v.ApprovalHash = contract.ApprovalHashFiles(v.Kind, v.Files)
				}
			}
		}
		out.Artifacts = append(out.Artifacts, verified.Artifacts...)
		out.Skipped = append(out.Skipped, verified.Skipped...)
	}
	return out, nil
}
