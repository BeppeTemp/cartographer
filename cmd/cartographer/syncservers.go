package main

// The pull side of a sync over several servers. A qualified KB name
// (<server>/<kb>) is an opaque KB name on this side of the wire: a server is
// only ever asked for, and only ever signs for, the bare name. It contains a
// "/", so it must never become a path component; nothing the client writes is
// named after a KB, and TestQualifiedKBNameNeverBecomesPathSeparator pins it.

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// serverKB is where a KB lives: its server and its name there.
type serverKB struct {
	Server, KB string
	// Entry is the MCP entry that reaches it, set by a pull.
	Entry string
}

// activeServers are the servers a sync follows: every one of the list.
func activeServers(cfg *clientconfig.Config) []string { return cfg.ServerNames() }

// serverView is cfg seen as the server called name. The first server's view is
// cfg itself, so that what a caller stores on it is what gets saved.
func serverView(cfg *clientconfig.Config, name string) (*clientconfig.Config, error) {
	if names := cfg.ServerNames(); len(names) == 0 || name == "" || name == names[0] {
		return cfg, nil
	}
	return cfg.ForServer(name)
}

// kbHome maps the merged KB names of perServer (server name to the bare names
// it serves) to where each lives, and returns those names. ancestors count for
// the naming only (clientconfig.KBNames).
func kbHome(perServer, ancestors map[string][]string) (names []string, home map[string]serverKB) {
	names, qualified := clientconfig.KBNames(perServer, ancestors)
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
func syncOneServerFacts(out, errw io.Writer, view *clientconfig.Config, dir string, targets []string, dryRun, noticeChange bool) serverFactsResult {
	previousKnownKBs := view.KnownKBs
	var facts serverFacts
	var healthErr error
	if view.TokenServer() == "" {
		facts, healthErr = enumerateKBs(view.ServerURL, view.Auth, view.Token, view.InsecureHTTPAllowed())
	} else {
		// A later server: its own variable and token file.
		facts, healthErr = factsFrom(serverClient(view))
	}
	res := serverFactsResult{facts: facts, healthErr: healthErr, kbs: facts.Names}
	if healthErr != nil {
		fmt.Fprint(errw, slowSyncWarning(healthErr))
		return res
	}
	// The server that answers now may not be the one this client's state
	// was materialized against (D142): say so once, then sync normally.
	// The sync wording, not the status/doctor one: this run is the repair
	// (D220).
	if notice := syncServerChangeNotice(dir, targets, facts.Version); noticeChange && notice != "" {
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
		transversal := declaredTransversal(view, targets)
		for _, name := range transversal {
			if server, kb, ok := clientconfig.SplitQualified(name); ok && server == view.ServerName {
				transversal = append(transversal, kb)
			}
		}
		res.held = heldKBs(previousKnownKBs, res.kbs, facts.health.SkippedKBs, transversal)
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
// names (none means every KB of every server). The KBs of a server that does not
// answer, or does not name its KBs, fail with its error. A KB held under a
// qualified name still counts for the naming, so the others stay qualified.
func pullServers(cfg *clientconfig.Config, servers, kbNames []string, askDescendants map[string]bool) (candidateSet, []kbPullFailure, error) {
	out := newCandidateSet(cfg)
	views := map[string]*clientconfig.Config{}
	healths := map[string]*client.Health{}
	perServer := map[string][]string{}
	down := map[string]error{}
	// perKB are the servers with one MCP entry per KB.
	perKB := map[string]bool{}
	for _, s := range servers {
		view, err := serverView(cfg, s)
		if err != nil {
			return out, nil, err
		}
		var health *client.Health
		if err = cfg.HeldServers[s]; err == nil {
			health, err = serverClient(view).Health(probeTimeout)
		}
		if err == nil {
			err = usableKBList(health)
		}
		if err != nil {
			// Held: its cached names still take part in the naming, and
			// whatever asks for one of its KBs gets a failure.
			cached, cerr := cfg.ForServer(s)
			if cerr != nil {
				return out, nil, cerr
			}
			perServer[s], down[s] = cached.KnownKBs, fmt.Errorf("[%s] health: %w", s, err)
			continue
		}
		views[s], healths[s], perServer[s] = view, health, []string{}
		for _, kb := range *health.KBs {
			perServer[s] = append(perServer[s], kb.Name)
		}
		mounted := len(perServer[s])
		for _, kb := range health.SkippedKBs {
			if slices.Contains(cfg.KnownOf(s), kb.Name) {
				mounted++
				perServer[s] = appendUnique(perServer[s], kb.Name)
			}
		}
		perKB[s] = !health.Routed() && mounted > 1
	}
	held := map[string]bool{}
	for _, name := range cfg.HeldKBs {
		held[name] = true
		if s, kb, ok := clientconfig.SplitQualified(name); ok && views[s] != nil && !slices.Contains(perServer[s], kb) {
			perServer[s] = append(perServer[s], kb)
		}
	}
	ancestors := cachedAncestors(cfg)
	names, home := kbHome(perServer, ancestors)
	if len(kbNames) == 0 {
		kbNames = slices.DeleteFunc(names, func(n string) bool { return held[n] })
	}

	var failed []kbPullFailure
	// asked is the name each <server>/<kb> was asked for under: its answer is
	// filed under exactly that, whatever the collisions are by now.
	asked := map[string]string{}
	wanted := map[string][]string{}
	ask := map[string]map[string]bool{}
	for _, name := range kbNames {
		server, kb, err := cfg.Resolve(name, perServer)
		switch {
		case err != nil:
			failed = append(failed, kbPullFailure{KB: name, Err: err})
		case down[server] != nil:
			failed = append(failed, kbPullFailure{KB: name, Err: down[server]})
		case views[server] == nil:
			failed = append(failed, kbPullFailure{KB: name, Err: staleSelectionError(escapeControl(name))})
		default:
			asked[clientconfig.QualifiedName(server, kb)] = name
			wanted[server] = append(wanted[server], kb)
			if ask[server] == nil {
				ask[server] = map[string]bool{}
			}
			ask[server][kb] = askDescendants[name]
		}
	}

	type answer struct {
		cs     candidateSet
		failed []kbPullFailure
		err    error
	}
	answers := map[string]answer{}
	// mentioned are the KBs each answer names, ancestors the server does not
	// list included: all are known before any is named.
	mentioned := map[string]map[string]bool{}
	for _, s := range servers {
		if len(wanted[s]) == 0 {
			continue
		}
		var a answer
		a.cs, a.failed, a.err = pullCandidatesAsking(views[s], healths[s], wanted[s], ask[s])
		answers[s], mentioned[s] = a, map[string]bool{}
		scratch := newCandidateSet(cfg)
		mergeCandidates(&scratch, a.cs, func(kb string) string { mentioned[s][kb] = true; return kb })
	}
	for _, s := range servers {
		a, ok := answers[s]
		if !ok {
			continue
		}
		for kb := range mentioned[s] {
			if !slices.Contains(perServer[s], kb) && configurator.ValidServerName(kb) {
				cfg.NoteHandedDown(s, []string{kb})
			}
		}
		// A KB another one's answer carried is its ancestor, listed or not.
		for of, arts := range a.cs.Projected {
			for _, art := range arts {
				if kb, ok := strings.CutPrefix(art.Source, "kb:"); ok && kb != of && configurator.ValidServerName(kb) {
					cfg.NoteHandedDown(s, []string{kb})
				}
			}
		}
		// A pull that failed says nothing of what it would have handed down.
		if a.err != nil || len(a.failed) > 0 {
			cfg.NoteHandedDown(s, ancestors[s])
		}
		// The merged name of a KB of this server. One it does not list (an
		// ancestor) is this server's, qualified when another names it too.
		display := func(kb string) string {
			qualified := clientconfig.QualifiedName(s, kb)
			if name, ok := asked[qualified]; ok {
				home[name] = serverKB{Server: s, KB: kb}
				return name
			}
			// A name a server makes up with a "/" is nobody else's.
			if strings.Contains(kb, "/") {
				return qualified
			}
			if _, ok := home[qualified]; ok {
				return qualified
			}
			if slices.Contains(perServer[s], kb) {
				return kb
			}
			h, bare := home[kb]
			elsewhere := bare && h.Server != s || servedElsewhere(home, kb)
			for other, names := range mentioned {
				elsewhere = elsewhere || other != s && names[kb]
			}
			// A held server hands it down too, by what it did last.
			for other := range down {
				elsewhere = elsewhere || slices.Contains(ancestors[other], kb)
			}
			if elsewhere {
				home[qualified] = serverKB{Server: s, KB: kb}
				return qualified
			}
			home[kb] = serverKB{Server: s, KB: kb}
			return kb
		}
		if a.err != nil {
			// What no one KB can be blamed for costs this server's KBs only.
			for _, kb := range wanted[s] {
				failed = append(failed, kbPullFailure{KB: display(kb), Err: fmt.Errorf("[%s] %w", s, a.err)})
			}
			continue
		}
		mergeCandidates(&out, a.cs, display)
		for _, f := range a.failed {
			failed = append(failed, kbPullFailure{KB: display(f.KB), Err: fmt.Errorf("[%s] %w", s, f.Err)})
		}
	}
	// A requested name with no answer is a failure, never an empty KB.
	for _, name := range kbNames {
		if _, ok := out.Named[name]; !ok && !slices.ContainsFunc(failed, func(f kbPullFailure) bool { return f.KB == name }) {
			failed = append(failed, kbPullFailure{KB: name, Err: staleSelectionError(escapeControl(name))})
		}
	}
	for name, h := range home {
		h.Entry = h.Server
		if perKB[h.Server] {
			h.Entry += "-" + h.KB
			if !slices.Contains(perServer[h.Server], h.KB) {
				h.Entry = "" // no entry reaches a KB its server does not list
			}
		}
		home[name] = h
	}
	out.Qualified = home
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
				// A KB's instructions section is named after the KB.
				if a.Kind == "instructions" && a.Name == kb {
					out[i].Name = display(kb)
				}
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

// verifiedManifest is provisioning.VerifiedManifest for a manifest of several
// servers. homes says where each KB lives. An artifact is verified under its
// bare name, with the pins of knowledge_bases.<server>/<kb> if there are any and
// the bare KB's otherwise; one of a qualified KB is then stamped with the
// qualified name and rehashed, and so is an instructions section, which names
// the MCP entry that reaches its KB instead of "cartographer". homes is built
// here, never taken from a server.
func verifiedManifest(m contract.Manifest, pins map[string][]ed25519.PublicKey, stored map[string][]string, homes map[string]serverKB) (contract.Manifest, error) {
	// lookup is the merged KB name of a, its home, and whether it needs more
	// than the plain verification.
	lookup := func(a contract.Artifact) (name string, home serverKB, treated bool) {
		name, ok := strings.CutPrefix(a.Source, "kb:")
		home, known := homes[name]
		treated = ok && known && (name != home.KB || len(pins[clientconfig.QualifiedName(home.Server, home.KB)]) > 0 ||
			a.Kind == "instructions" && home.Entry != "")
		return name, home, treated
	}
	if !slices.ContainsFunc(m.Artifacts, func(a contract.Artifact) bool { _, _, treated := lookup(a); return treated }) {
		return provisioning.VerifiedManifest(m, pins)
	}
	out := m
	out.Artifacts, out.Skipped = nil, nil
	for _, a := range m.Artifacts {
		name, home, isTreated := lookup(a)
		isQualified := isTreated && name != home.KB
		own := pins
		if isTreated {
			a.Source = "kb:" + home.KB
			if a.Kind == "instructions" && a.Name == name {
				a.Name = home.KB
			}
			if p := pins[clientconfig.QualifiedName(home.Server, home.KB)]; len(p) > 0 {
				own = map[string][]ed25519.PublicKey{home.KB: p}
			}
		}
		one := m
		one.Artifacts = []contract.Artifact{a}
		verified, err := provisioning.VerifiedManifest(one, own)
		if err != nil {
			if isTreated {
				// The check ran under the bare name. --unpin-key takes the
				// qualified one only for a pin stored under it: PinsFor
				// also copies a bare pin there, so only stored tells.
				var unsigned *provisioning.UnsignedPinError
				q := clientconfig.QualifiedName(home.Server, home.KB)
				if len(stored[q]) > 0 && errors.As(err, &unsigned) {
					unsigned.Unpin = q
				}
				err = fmt.Errorf("[%s] %w", home.Server, err)
			}
			return contract.Manifest{}, err
		}
		if isTreated {
			for i := range verified.Artifacts {
				v := &verified.Artifacts[i]
				renamed := v.Kind == "instructions" && home.Entry != "" && nameEntry(v, home.KB, home.Entry)
				if !isQualified && !renamed {
					continue
				}
				v.Source = "kb:" + name
				if v.Kind == "instructions" && v.Name == home.KB {
					v.Name = name
				}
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

// nameEntry puts entry where a KB's section names the MCP server "cartographer",
// and reports whether it changed a file.
func nameEntry(a *contract.Artifact, kb, entry string) (changed bool) {
	const sentence = "The %q KB is served via MCP by the %q server."
	old, named := fmt.Appendf(nil, sentence, kb, "cartographer"), fmt.Appendf(nil, sentence, kb, entry)
	a.Files = slices.Clone(a.Files)
	for i, f := range a.Files {
		if bytes.Contains(f.Content, old) && !bytes.Equal(old, named) {
			a.Files[i].Content, changed = bytes.ReplaceAll(f.Content, old, named), true
		}
	}
	return changed
}

// holdError is why a server that answered is held all the same.
type holdError string

func (e holdError) Error() string { return string(e) }

// usableKBList refuses an answer naming no KB, or one that could pass for another
// server's (a KB name has the alphabet of a server name).
func usableKBList(h *client.Health) error {
	if h.KBs == nil {
		return errUnlisted
	}
	var names []string
	for _, kb := range *h.KBs {
		names = append(names, kb.Name)
	}
	for _, kb := range h.SkippedKBs {
		names = append(names, kb.Name)
	}
	for _, n := range names {
		if !configurator.ValidServerName(n) {
			return holdError(fmt.Sprintf("lists a KB whose name is not a plain name (%q)", n))
		}
	}
	return nil
}

// errUnlisted is a /health answer without kbs: nothing to merge.
var errUnlisted = errors.New("the server does not name its KBs (is its token set and valid?)")

// heldUnreachable is the reason of a KB held because its server did not answer.
const heldUnreachable = "unreachable"

// fleetServer is one server of a sync that follows several.
type fleetServer struct {
	view   *clientconfig.Config
	answer serverFactsResult
	// previous and retained are bare names: what the last sync knew, and the
	// KBs whose stale entry could not be removed.
	previous, retained []string
	// cached is the view as it was loaded; why is what the sync said of it
	// when it holds it.
	cached clientconfig.Config
	why    string
}

// hold leaves the server's cache as it was: its KBs are kept, not synced.
func (s *fleetServer) hold(why error) {
	s.answer.healthErr, s.answer.held = why, nil
	v, c := s.view, s.cached
	v.KnownKBs, v.ServerRoutedPath, v.ServerMountMode, v.HeldKBs = s.previous, c.ServerRoutedPath, c.ServerMountMode, nil
}

// entryNames are the MCP entries the server's KBs make.
func (s *fleetServer) entryNames() []string {
	routed, kbs := s.answer.routedPath, s.answer.entryKBs
	if s.answer.healthErr != nil {
		routed, kbs = s.view.ServerRoutedPath, s.previous
	}
	return entryNamesOf(s.view.ServerName, routed, kbs)
}

func entryNamesOf(server, routed string, kbs []string) []string {
	if routed != "" || len(kbs) < 2 {
		return []string{server}
	}
	var names []string
	for _, kb := range kbs {
		names = append(names, server+"-"+kb)
	}
	return names
}

type serverFleet struct {
	cfg       *clientconfig.Config
	servers   []*fleetServer
	home      map[string]serverKB
	perServer map[string][]string
	// previous is the merged names of the last sync.
	previous []string
	// owner is the server that writes each MCP entry name.
	owner map[string]string
	// lock is the lock as this sync found it.
	lock provisioning.LockFile
}

// linePrefixer puts prefix in front of every line written to w.
type linePrefixer struct {
	w      io.Writer
	prefix string
}

func (p linePrefixer) Write(b []byte) (int, error) {
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if line == "" {
			continue
		}
		if _, err := io.WriteString(p.w, p.prefix+line); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// syncFleetFacts asks every server, and merges the answers: cfg gets the merged
// names as its KnownKBs and HeldKBs, and the result is what one server holding
// all of them would have answered. A server that does not answer is held; none
// answering is an error.
func syncFleetFacts(out, errw io.Writer, cfg *clientconfig.Config, dir string, targets []string, dryRun bool) (*serverFleet, serverFactsResult, error) {
	f := &serverFleet{cfg: cfg, perServer: map[string][]string{}}
	// An unreadable lock stops the sync later on.
	f.lock, _ = provisioning.ReadLockFile(lockFilePath(dir))
	var merged serverFactsResult
	var firstErr error
	previous := map[string][]string{}
	ancestors := cachedAncestors(cfg)
	for i, name := range activeServers(cfg) {
		view, err := cfg.ForServer(name)
		if err != nil {
			return nil, merged, err
		}
		// A cache written when this server was the only one is not trusted to
		// hold plain names.
		view.KnownKBs = slices.DeleteFunc(slices.Clone(view.KnownKBs), func(kb string) bool { return strings.Contains(kb, "/") })
		view.Ancestors = slices.DeleteFunc(slices.Clone(view.Ancestors), func(kb string) bool { return strings.Contains(kb, "/") })
		s := &fleetServer{view: view, previous: view.KnownKBs, cached: *view}
		previous[name] = s.previous
		tag := "[" + name + "] "
		s.answer = syncOneServerFacts(linePrefixer{out, tag}, linePrefixer{errw, tag}, view, dir, targets, dryRun, i == 0)
		if s.answer.healthErr == nil {
			if !s.answer.facts.Listed {
				s.hold(errUnlisted)
			} else if h := s.answer.facts.health; h != nil {
				if err := usableKBList(h); err != nil {
					s.hold(err)
				}
			}
		}
		f.servers = append(f.servers, s)
	}
	// Two servers never write one MCP entry: what each had at the last sync
	// stays its own, then names are their servers', then the new entries are
	// taken in list order; who finds one taken is held.
	f.owner = map[string]string{}
	claim := func(server string, entries []string) {
		for _, e := range entries {
			if f.owner[e] == "" {
				f.owner[e] = server
			}
		}
	}
	for _, s := range f.servers {
		if len(s.previous) > 0 {
			claim(s.view.ServerName, entryNamesOf(s.view.ServerName, s.cached.ServerRoutedPath, s.previous))
		}
	}
	for _, s := range f.servers {
		claim(s.view.ServerName, []string{s.view.ServerName})
	}
	cfg.HeldServers = map[string]error{}
	for _, s := range f.servers {
		name := s.view.ServerName
		for _, e := range s.entryNames() {
			if other := f.owner[e]; s.answer.healthErr == nil && other != "" && other != name {
				s.hold(holdError(fmt.Sprintf("its per-KB entry %q has the name of an entry of %s", e, other)))
			}
		}
		claim(name, s.entryNames())
		if err := s.answer.healthErr; err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("[%s] %w", name, err)
			}
			if errors.As(err, new(holdError)) {
				cfg.HeldServers[name] = err
			}
			for _, kb := range s.previous {
				s.answer.held = append(s.answer.held, heldKB{Name: kb, Reason: heldUnreachable})
			}
			s.answer.kbs, s.answer.entryKBs, s.answer.routedPath = nil, s.previous, s.view.ServerRoutedPath
		}
		f.perServer[name] = withRetainedKBs(s.answer.kbs, heldNames(s.answer.held))
	}
	if len(f.unreachable()) == len(f.servers) {
		// f is returned too: `status` shows each server's own cause.
		return f, merged, fmt.Errorf("no server answered: %w (no configuration was modified)", firstErr)
	}
	for _, s := range f.servers {
		if err := s.answer.healthErr; err != nil {
			why := "unreachable"
			if held := holdError(""); errors.As(err, &held) {
				why = string(held)
			} else if errors.Is(err, errUnlisted) {
				why = "did not list its KBs"
			}
			s.why = why
			fmt.Fprintf(out, "[%s] %s: its KBs are held as they were\n", escapeControl(s.view.ServerName), why)
		}
	}
	f.previous, _ = kbHome(previous, ancestors)
	_, f.home = kbHome(f.perServer, ancestors)

	var views []*clientconfig.Config
	listed, answered := true, false
	for _, s := range f.servers {
		name := s.view.ServerName
		for _, kb := range s.answer.kbs {
			merged.kbs = append(merged.kbs, f.merged(name, kb))
		}
		for _, h := range s.answer.held {
			merged.held = append(merged.held, heldKB{Name: f.merged(name, h.Name), Reason: h.Reason})
		}
		views = append(views, s.view)
		if s.answer.healthErr != nil {
			continue
		}
		listed = listed && s.answer.facts.Listed
		if !answered {
			// The tool and version facts are the first answering server's.
			merged.facts, merged.routedPath, answered = s.answer.facts, s.answer.routedPath, true
		}
	}
	merged.facts.Listed = listed
	slices.Sort(merged.kbs)
	merged.kbs = slices.Compact(merged.kbs)
	cfg.MergeServers(views, merged.kbs, f.perServer)
	cfg.HeldKBs = heldNames(merged.held)
	return f, merged, nil
}

// merged is the merged name of the KB kb of server.
func (f *serverFleet) merged(server, kb string) string {
	if q := clientconfig.QualifiedName(server, kb); f.home[q].KB != "" {
		return q
	}
	return kb
}

// spellings adds to names the other spelling of each: a lock entry carries the
// name its KB had when it was written, and a held KB keeps its files whether or
// not a collision has started or ended since.
func (f *serverFleet) spellings(names []string) []string {
	if f == nil {
		return names
	}
	out := slices.Clone(names)
	for _, s := range f.servers {
		server := s.view.ServerName
		for _, h := range s.answer.held {
			bare := h.Name
			if _, kb, ok := clientconfig.SplitQualified(h.Name); ok {
				bare = kb
			}
			qualified, known := clientconfig.QualifiedName(server, bare), slices.Contains(s.previous, bare)
			if slices.Contains(names, f.merged(server, bare)) || slices.Contains(names, qualified) || known && slices.Contains(names, bare) {
				// The bare name is this server's only if it knew the KB.
				if known {
					out = appendUnique(out, bare)
				}
				out = appendUnique(out, qualified)
			}
		}
	}
	return out
}

// inherited adds to held the KBs lock has and arts does not that a server which
// is down had handed down, when held has a KB of that server: nothing else
// says where an ancestor comes from. For a down server with no list of them
// (one server's state file, or an older one) a name no answering server has, or
// that a down one knew, stays. A bare name is not a listing server's when lock
// has <server>/<name> too: it was written for another server's KB. An ancestor
// that handed down nothing leaves no such entry, and another server's older bare
// entries then stay until this one answers: lock and caches read as they do when
// the bare entries are this ancestor's, which must stay.
func (f *serverFleet) inherited(held map[string]bool, lock provisioning.Lock, arts []contract.Artifact) map[string]bool {
	if f == nil || len(held) == 0 || len(f.unreachable()) == 0 {
		return held
	}
	out := maps.Clone(held)
	unlisted := slices.ContainsFunc(f.servers, func(s *fleetServer) bool { return s.answer.healthErr != nil && s.view.Ancestors == nil })
	for _, mf := range lock.Managed {
		name, ok := strings.CutPrefix(mf.Source, "kb:")
		if !ok || slices.ContainsFunc(arts, func(a contract.Artifact) bool { return a.Source == mf.Source }) {
			continue
		}
		// up, known and down: who has the name, among the servers that answered,
		// the down ones with a list and the down ones without.
		up, known, down := false, false, false
		for _, s := range f.servers {
			server := s.view.ServerName
			is := func(kb string) bool { return name == kb || name == clientconfig.QualifiedName(server, kb) }
			switch {
			case s.answer.healthErr == nil:
				up = up || slices.ContainsFunc(s.previous, is) || slices.ContainsFunc(s.answer.kbs, is)
				continue
			case s.view.Ancestors == nil:
				down = down || slices.ContainsFunc(s.previous, is)
				continue
			}
			known = known || slices.ContainsFunc(s.previous, is)
			if !slices.ContainsFunc(s.previous, func(kb string) bool { return held[kb] || held[clientconfig.QualifiedName(server, kb)] }) {
				continue
			}
			if slices.ContainsFunc(s.view.Ancestors, func(kb string) bool {
				qualified := clientconfig.QualifiedName(server, kb)
				return name == qualified || name == kb && !slices.ContainsFunc(lock.Managed, func(o provisioning.ManagedFile) bool { return o.Source == "kb:"+qualified })
			}) {
				out[name] = true
			}
		}
		if unlisted && (down || !up && !known) {
			out[name] = true
		}
	}
	return out
}

// lockHeld is held, merged names, with every spelling its lock entries may have.
func (f *serverFleet) lockHeld(held []heldKB) []heldKB {
	out := slices.Clone(held)
	for _, name := range f.spellings(heldNames(held)) {
		if !slices.Contains(heldNames(held), name) {
			out = append(out, heldKB{Name: name, Reason: heldUnreachable})
		}
	}
	return out
}

func (f *serverFleet) unreachable() []string {
	var names []string
	for _, s := range f.servers {
		if s.answer.healthErr != nil {
			names = append(names, s.view.ServerName)
		}
	}
	return names
}

// whys is why each held server is held.
func (f *serverFleet) whys() map[string]string {
	out := map[string]string{}
	for _, s := range f.servers {
		out[s.view.ServerName] = s.why
	}
	return out
}

// ofServer narrows merged names to the bare names of server's KBs.
func (f *serverFleet) ofServer(server string, names []string) []string {
	var out []string
	for _, n := range names {
		if s, kb, err := f.cfg.Resolve(n, f.perServer); err == nil && s == server {
			out = append(out, kb)
		}
	}
	return out
}

// entries are the MCP entries of every server, under its own name. The entries
// of an unreachable one come from its cache, so that a config rewritten whole
// keeps them. The bridge entry is the first server's only.
func (f *serverFleet) entries(targets []string) (map[string][]mcpEntry, error) {
	out := map[string][]mcpEntry{}
	for i, s := range f.servers {
		name := s.view.ServerName
		bound := func(p string) ([]string, bool) {
			kbs, explicit := f.cfg.BoundKBs(p)
			if !explicit {
				return s.answer.entryKBs, false
			}
			return f.ofServer(name, kbs), true
		}
		var readOnly []string
		for _, kb := range s.answer.entryKBs {
			if f.cfg.KBAccess(f.merged(name, kb)) == clientconfig.KBAccessRead {
				readOnly = append(readOnly, kb)
			}
		}
		byProvider, err := entriesByProviderForBinding(s.view, targets, name, s.view.ServerURL, s.answer.entryKBs, s.answer.routedPath, bound, readOnly)
		if err != nil {
			return nil, fmt.Errorf("[%s] %w", name, err)
		}
		auth := &entryAuth{auth: s.view.Auth, tokenEnv: s.view.TokenEnv()}
		for p, list := range byProvider {
			if _, ok := out[p]; !ok {
				out[p] = nil
			}
			for _, e := range list {
				if e.Bridge && i > 0 {
					continue
				}
				if o := f.owner[e.Name]; o != "" && o != name {
					continue // another server's entry: see syncFleetFacts
				}
				e.own = auth
				if e.Bridge {
					e.passEnv = serverTokenEnvs(f.cfg)
				}
				out[p] = append(out[p], e)
			}
		}
	}
	return out, nil
}

// removeEntries is removeMCPEntries per answering server, over what that server
// served at the last sync. Refusals come back joined, as from one call.
func (f *serverFleet) removeEntries(providers []string, dir string, claudeDirs []string, dryRun bool, reemit map[string][]mcpEntry) (map[string][]string, error) {
	removed := map[string][]string{}
	var refused []error
	// One block, one unit: the removal owns every listed server's names, or the others' tables move out as foreign.
	blockNames := []string{}
	for _, s := range f.servers {
		blockNames = append(blockNames, managedEntryNames(s.view.ServerName, s.previous)...)
	}
	for _, s := range f.servers {
		if s.answer.healthErr != nil {
			continue
		}
		names, _, err := removeMCPEntries(s.view.ServerName, s.previous, providers, dir, claudeDirs, s.view.Auth, s.view.TokenEnv(), dryRun, reemit, blockNames...)
		if provisioning.IsRefusal(err) {
			s.retained = refusedEntryKBs(err, s.view.ServerName, s.previous)
			refused = append(refused, err)
		} else if err != nil {
			return nil, err
		}
		for p, n := range names {
			removed[p] = append(removed[p], n...)
		}
	}
	return removed, errors.Join(refused...)
}

func (f *serverFleet) tokenWarnings(warnings []string) []string {
	for _, s := range f.servers[1:] {
		if w := literalTokenWarningFor(s.view); w != "" {
			warnings = appendUnique(warnings, w)
		}
	}
	return warnings
}

// keepCaches records each answering server's cache for the save. limited is a
// --client run, which keeps what the last sync knew (D2342). partial says some
// provider was left out, so its KBs were not all pulled.
func (f *serverFleet) keepCaches(limited, partial bool) {
	for _, s := range f.servers {
		if s.answer.healthErr != nil {
			continue
		}
		known := withRetainedKBs(withRetainedKBs(s.answer.kbs, s.retained), heldNames(s.answer.held))
		if rec := kbChangeRecord(s.previous, known, time.Now()); rec != nil && !limited {
			s.view.KBChange = rec
		}
		if limited {
			known = withRetainedKBs(known, s.previous)
		}
		s.view.KnownKBs = known
		// A KB not pulled (left out, or held) keeps the ancestors it had, and a
		// list nobody had stays unknown until a whole pull.
		ancestors, had := f.cfg.HandedDown(s.view.ServerName), s.view.Ancestors
		switch {
		case !limited && !partial && len(s.answer.held) == 0:
			ancestors = append([]string{}, ancestors...)
		case had != nil:
			ancestors = append([]string{}, withRetainedKBs(ancestors, had)...)
		default:
			ancestors = nil
		}
		s.view.Ancestors = ancestors
		f.cfg.KeepServerCache(s.view)
	}
}

// holdAmbiguous leaves out the providers that wait for a server nothing is
// known of (pending): they keep their previous state.
func (f *serverFleet) holdAmbiguous(targets []string, projections []syncProjection, failed []providerFailure) ([]syncProjection, []providerFailure) {
	for _, p := range targets {
		if slices.ContainsFunc(failed, func(pf providerFailure) bool { return pf.Provider == p }) {
			continue
		}
		if wait := f.pending(p); wait != nil {
			failed = append(failed, providerFailure{Provider: p, Err: wait})
			projections = slices.DeleteFunc(slices.Clone(projections), func(pr syncProjection) bool { return pr.Provider == p })
		}
	}
	return projections, failed
}

// holdBare leaves out the providers whose own bindings name, with no server, a
// KB that several serve now or that moved to another: they keep their previous
// state, and nothing is rebound. A qualified name, all and a follower never
// wait. served is what each server serves.
func holdBare(cfg *clientconfig.Config, served map[string][]string, targets []string, projections []syncProjection, failed []providerFailure) ([]syncProjection, []providerFailure) {
	for _, p := range targets {
		if slices.ContainsFunc(failed, func(pf providerFailure) bool { return pf.Provider == p }) {
			continue
		}
		if why := bareProblem(cfg, served, p); why != nil {
			failed = append(failed, providerFailure{Provider: p, Err: why})
			projections = slices.DeleteFunc(slices.Clone(projections), func(pr syncProjection) bool { return pr.Provider == p })
		}
	}
	return projections, failed
}

// bareProblem is why provider p is held by holdBare, with the commands that
// end it.
func bareProblem(cfg *clientconfig.Config, served map[string][]string, p string) error {
	bindings := slices.Clone(cfg.Workspaces[p])
	// The list of a provider in workspace scope installs no KB.
	if cfg.WorkspaceScope(p) != clientconfig.ScopeWorkspace {
		b := cfg.Clients[p]
		bindings = append([]clientconfig.WorkspaceBinding{{KBs: b.KBs, NoLineage: b.NoLineage, Exclude: b.Exclude}}, bindings...)
	}
	for _, b := range bindings {
		for _, kb := range b.KBs {
			if strings.Contains(kb, "/") {
				continue
			}
			if moved := new(clientconfig.MovedError); errors.As(cfg.Moved(kb, served), &moved) {
				return fmt.Errorf("%w: to take it from %s (for every provider), run `%s`", moved, moved.Now, rebindCommand(p, b, b.KBs))
			}
			var servers, spellings, commands []string
			for _, s := range cfg.ServerNames() {
				if slices.Contains(served[s], kb) {
					q := clientconfig.QualifiedName(s, kb)
					servers, spellings = append(servers, s), append(spellings, q)
				}
			}
			if len(servers) < 2 {
				continue
			}
			for _, q := range spellings {
				kbs := slices.Clone(b.KBs)
				bound := slices.Contains(kbs, q)
				kbs[slices.Index(kbs, kb)] = q
				kbs = uniqueNames(kbs) // q may be bound already: named once
				if b.Path == "" {
					kbs = []string{q} // bind adds to the list
				}
				command := "`" + rebindCommand(p, b, kbs) + "`"
				if b.Path == "" {
					unbind := "`cartographer client unbind " + p + " " + kb + "`"
					if bound {
						command = unbind // nothing left to bind
					} else {
						command = unbind + " and then " + command
					}
				}
				commands = append(commands, command)
			}
			return fmt.Errorf("KB %q is now served by %s: bind %s: run %s", kb, strings.Join(servers, " and "), strings.Join(spellings, " or "), strings.Join(commands, ", or "))
		}
	}
	return nil
}

// uniqueNames is names without repeats, in the order given.
func uniqueNames(names []string) []string {
	return appendUnique(nil, names...)
}

// rebindCommand binds kbs for provider, to its list or to b's folder, keeping
// the options of b, which a bind replaces.
func rebindCommand(provider string, b clientconfig.WorkspaceBinding, kbs []string) string {
	if b.Path != "" {
		b.KBs = kbs
		cmd := bindCommand(provider, b.Path, b)
		if b.Worktrees {
			cmd += " --worktrees"
		}
		return cmd
	}
	cmd := "cartographer client bind " + provider + " " + strings.Join(kbs, ",")
	if b.NoLineage {
		cmd += " --no-lineage"
	}
	if len(b.Exclude) > 0 {
		cmd += " --exclude " + strings.Join(b.Exclude, ",")
	}
	return cmd
}

// pending is why provider p waits: a bare name as typed that its lock entries (a
// folder's own, for a folder) do not show it already has, while a server never
// heard from, or one skipping it, may be the one meant. A KB with artifacts:
// false leaves nothing in the lock, so it waits too. The list of a provider in
// workspace scope installs no KB, so it waits for none.
func (f *serverFleet) pending(p string) error {
	bindings := slices.Clone(f.cfg.Workspaces[p])
	if f.cfg.WorkspaceScope(p) != clientconfig.ScopeWorkspace {
		bindings = append([]clientconfig.WorkspaceBinding{{KBs: f.cfg.Clients[p].KBs}}, bindings...)
	}
	for _, b := range bindings {
		for _, kb := range b.KBs {
			var unheard, skipping, spellings []string
			for _, s := range f.servers {
				waits := true
				switch {
				case s.answer.facts.health != nil && slices.ContainsFunc(s.answer.facts.health.SkippedKBs, func(k client.SkippedKB) bool { return k.Name == kb }):
					skipping = append(skipping, s.view.ServerName)
				case s.answer.healthErr != nil && len(s.previous) == 0:
					unheard = append(unheard, s.view.ServerName)
				default:
					waits = false
				}
				if waits || slices.Contains(s.answer.kbs, kb) {
					spellings = append(spellings, clientconfig.QualifiedName(s.view.ServerName, kb))
				}
			}
			// The lock keys a folder by its clean path (effectiveWorkspaces).
			has := slices.ContainsFunc(f.lock.Projections(), func(pr provisioning.Projection) bool {
				return pr.Provider == p && (b.Path == "" || pr.Workspace == filepath.Clean(b.Path)) && slices.ContainsFunc(f.lock.ForProjection(pr).Managed, func(mf provisioning.ManagedFile) bool {
					src, ok := strings.CutPrefix(mf.Source, "kb:")
					return ok && f.cfg.RunName(src) == f.cfg.RunName(kb)
				})
			})
			var why []string
			if len(unheard) > 0 {
				why = append(why, strings.Join(unheard, " and ")+" has not answered yet")
			}
			if len(skipping) > 0 {
				why = append(why, strings.Join(skipping, " and ")+" lists it but could not mount it")
			}
			if len(why) > 0 && !has && !strings.Contains(kb, "/") {
				// A bind of a list adds to it: the bare name goes first.
				unbind := ""
				if b.Path == "" {
					unbind = " (to bind one now, first run `cartographer client unbind " + p + " " + kb + "`)"
				}
				return fmt.Errorf("KB %q is bound without its server, and %s: bind %s, or run sync again when it does%s", kb, strings.Join(why, " and "), strings.Join(spellings, " or "), unbind)
			}
		}
	}
	return nil
}

// cachedKBs is the KB names every server's cache holds.
func cachedKBs(cfg *clientconfig.Config) map[string][]string {
	perServer := map[string][]string{}
	for _, s := range cfg.ServerNames() {
		if view, err := cfg.ForServer(s); err == nil {
			perServer[s] = view.KnownKBs
		}
	}
	return perServer
}

// cachedAncestors is the ancestors every server's cache holds.
func cachedAncestors(cfg *clientconfig.Config) map[string][]string {
	perServer := map[string][]string{}
	for _, s := range cfg.ServerNames() {
		perServer[s] = cfg.AncestorsOf(s)
	}
	return perServer
}

// mergedKnownKBs is the merged names of the KBs every server's cache holds.
func mergedKnownKBs(cfg *clientconfig.Config) []string {
	if len(cfg.ServerNames()) < 2 {
		return cfg.KnownKBs
	}
	names, _ := kbHome(cachedKBs(cfg), cachedAncestors(cfg))
	return names
}

// withMergedKnown is a copy of cfg that knows the KBs of every server, for a
// command that only reads them; cfg itself with one server.
func withMergedKnown(cfg *clientconfig.Config) *clientconfig.Config {
	if len(cfg.ServerNames()) < 2 {
		return cfg
	}
	c := *cfg
	c.MergeServers(nil, mergedKnownKBs(cfg), cachedKBs(cfg))
	return &c
}

// serverTokenEnvs are every server's token variable, nil with one server.
func serverTokenEnvs(cfg *clientconfig.Config) (out []string) {
	for _, s := range cfg.ServerNames() {
		if view, err := cfg.ForServer(s); err == nil && len(cfg.ServerNames()) > 1 && view.TokenEnv() != "" {
			out = append(out, view.TokenEnv())
		}
	}
	return out
}

// refuseSeveralServers stops a command that edits one server on a list of several.
func refuseSeveralServers(cfg *clientconfig.Config, command, dir string) error {
	if len(cfg.ServerNames()) < 2 {
		return nil
	}
	return severalServersError(command, dir)
}

func severalServersError(command, dir string) error {
	return fmt.Errorf("the client file lists several servers: %s does not edit that list yet; change servers: in %s and run cartographer sync", command, clientconfig.Path(dir))
}
