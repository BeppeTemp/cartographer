package mcpserver

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/skillbundle"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// The operating guide (D1097): what `initialize` and `server/discover` tell a
// connection that has no managed instructions block, so a client with no
// Cartographer client side can still work. It is read from disk at each
// handshake (an artifact_write or a pull shows up at the next one), for the
// connection's own KBs and the caller's own visibility.

// GuideKB gathers one KB's guide input for the caller of ctx: its name, the
// archives the caller may see (the filter atlas_overview applies) and the
// curated instructions.md. ok is false when the caller has no access to the KB,
// so a guide never names a KB the caller cannot read. Nothing here fails a
// handshake: an unreadable or symlinked file yields no curated section.
// Reusable with one KB and a request context.
func GuideKB(ctx context.Context, k *kb.KB, name string) (g contract.GuideKB, ok bool) {
	// The set of a routed view already holds only readable KBs and the metadata
	// gate asks the same of a per-KB endpoint: this is the belt that keeps a
	// stale set from leaking a name.
	if !auth.PrincipalFromContext(ctx).Policy.HasKBAccess(name, false) {
		return g, false
	}
	g.Name = name
	all := guideArchiveNames(k.Root)
	for _, a := range all {
		kind := "map"
		if meta, err := k.ReadArchiveMeta(a); err == nil {
			if v, found := meta.Get("kind"); found {
				kind, _ = v.(string)
			}
		}
		if VisibleCollection(ctx, k, a, kind) {
			g.Archives = append(g.Archives, a)
		}
	}
	g.ArchivesHidden = len(all) > 0 && len(g.Archives) == 0
	// instructions.md is the KB's own directions to whoever works in it, so it
	// reaches any caller with access to the KB (artifact_read keeps its whole-KB
	// rule for the file itself). A symlink is refused: a file outside the KB
	// must not reach a handshake.
	if rejectArtifactSymlinks(k.Root, "instructions.md") == nil {
		g.Curated, g.SkipPreamble = contract.KBCuratedInstructions(k.Root)
	}
	g.Secrets = guideSecretsCase(ctx, k, name)
	g.Inherited = inheritedGuides(ctx, k)
	g.Under, g.Holds = hierarchyOf(ctx, k)
	return g, true
}

// guideSecretsCase picks the secrets sentence of the caller on a KB that
// declares secrets (sops.Declared reads only the clear metadata, never
// decrypts). secret_list needs the whole-KB read, so only a case that holds it
// names the tool.
func guideSecretsCase(ctx context.Context, k *kb.KB, name string) contract.SecretsCase {
	if !sops.Declared(k.Root) {
		return contract.SecretsNone
	}
	pol := auth.PrincipalFromContext(ctx).Policy
	whole := pol.AllowsWholeKB(name, false)
	switch {
	case pol.AllowsSecrets(name):
		return contract.SecretsAuthority
	case pol.WithholdsSecrets(name):
		if whole {
			return contract.SecretsRestrictedWhole
		}
		return contract.SecretsRestrictedScoped
	case whole && pol.HasKBAccess(name, false):
		return contract.SecretsReadOnlyWhole
	}
	return contract.SecretsNone
}

// procedureLines are the served procedures whose body the bundle holds, for the
// guide's list (#1316). The one copy of the line source: connectionGuide
// (initialize) and renderKBGuide (kb_guide) both call it. No bundle, no list.
func procedureLines(bundle fs.FS) []contract.ProcedureLine {
	if bundle == nil {
		return nil
	}
	var lines []contract.ProcedureLine
	for _, p := range skillbundle.Procedures() {
		if _, err := p.Body(bundle); err != nil {
			continue
		}
		lines = append(lines, contract.ProcedureLine{Short: p.Short, UseWhen: p.UseWhen})
	}
	return lines
}

// guideArchiveNames lists the KB's archives, none when data/ is a symlink: a
// listing of a directory outside the KB must not reach a handshake.
func guideArchiveNames(root string) []string {
	if fi, err := os.Lstat(filepath.Join(root, "data")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	return contract.KBArchiveNames(root)
}

// connectionGuide renders the guide of the connection this Server answers, or
// "" when it has no KB (tests) or the caller reads none of them.
func (s *Server) connectionGuide(ctx context.Context) string {
	type entry struct {
		name string
		k    *kb.KB
	}
	var entries []entry
	routed := len(s.connKBs) > 0 && s.connKB != nil
	if routed {
		for _, n := range s.connKBs {
			if k := s.connKB(n); k != nil {
				entries = append(entries, entry{n, k})
			}
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	} else if s.kbRef != nil {
		name := s.PolicyKB()
		if name == "" {
			name = kbName(s.kbRef)
		}
		entries = append(entries, entry{name, s.kbRef})
	}
	var kbs []contract.GuideKB
	var names []string
	var served []*kb.KB
	under := map[*kb.KB][]string{}
	if routed {
		// The set the connection serves, as a routed call carries it: an
		// ancestor outside it is named, never pointed to.
		ctx = withRoutedSet(ctx, s.connKBs)
	}
	// Only the first contract.MaxGuideKBs readable KBs are gathered (their maps
	// and instructions.md are read); the others are counted through the access
	// check alone, so a start with 300 KBs gathers 50, not 300. The reverse
	// `contains` map is built once for the request (one scan of the mounts), not
	// once per guided KB.
	ctx = withContainedByIndex(ctx)
	more := 0
	// The KBs the session only reaches read-only are not gathered (no map, no
	// instructions.md read), not counted in MaxGuideKBs nor in More: they are
	// named on one line. They still count in names, so CrossLinks and the
	// writable check read the same KBs as before.
	var reach []string
	if routed {
		reach = guideReach(ctx, s.connKBs, func(n string) bool { return s.connKB(n) != nil })
	}
	var reached []string
	for _, e := range entries {
		if containsString(reach, e.name) {
			reached = append(reached, e.name)
			names = append(names, e.name)
			continue
		}
		if len(kbs) >= contract.MaxGuideKBs {
			if auth.PrincipalFromContext(ctx).Policy.HasKBAccess(e.name, false) {
				more++
				names = append(names, e.name)
			}
			continue
		}
		if g, ok := GuideKB(ctx, e.k, e.name); ok {
			kbs = append(kbs, g)
			names = append(names, e.name)
			served = append(served, e.k)
			under[e.k] = g.Under
		}
	}
	if len(kbs) == 0 {
		return ""
	}
	s.mu.Lock()
	readOnly := s.readOnlySession || s.readMinSession || s.tokenReadOnly || s.kbsReadOnly
	s.mu.Unlock()
	if !readOnly && !writesAnyKB(ctx, names) {
		readOnly = true
	}
	return contract.RenderGuide(kbs, contract.GuideOptions{Routed: routed, ReadOnly: readOnly, CrossLinks: len(names) >= 2, More: more, Relations: anyDeclaresRelations(ctx, served, under), Reach: reached, Operator: addressesOperator(ctx), Procedures: procedureLines(s.guideBundle), Feedback: string(s.feedbackDestination().Mode())})
}

// entryInstructions is what a provisioned connection receives first
// (D1724, amending D1097). A client that hides MCP tools behind a
// code mode or a tool search shows the model this text and little else of the
// server, so it names the reading path in client-neutral words: the tools only,
// never a call syntax (OpenCode prefixes its own, Pi uses the first line as the
// server summary). A non-provisioned connection gets the full guide, which
// carries the same reading advice; the Atlas sentence (#1945) is here only,
// the guide's own budget (TestRenderGuide_Budget) has no room for a second
// copy. A test pins the byte budget.
const entryInstructions = "Cartographer knowledge base: consult it before answering on history, decisions or architecture. " +
	"Start with `search`, then `concept_read` on a hit; `graph_context` gathers linked pages and `atlas_overview` orients. Across KBs, `search` with `wide: true`, then any `lineage.left_out` KBs. " +
	// #1945: an agent asked to show the KB answers with the Atlas link.
	"The Atlas is the browser view of the KB: its URL is `ui_url` in `kb_status`, when the server serves it."

// handshakeInstructions is the `instructions` of one handshake: the entry
// paragraph and, when the session has one, the read-only sentence for a
// provisioned connection; the guide for everyone else.
func (s *Server) handshakeInstructions(ctx context.Context) string {
	var out string
	if isProvisioned(ctx) {
		out = entryInstructions
		if session := s.sessionInstructions(); session != "" {
			out += "\n\n" + session
		}
	} else {
		out = s.connectionGuide(ctx)
	}
	// A strict subset read-only (#1409): the names ride the request, so the
	// sentence is added here, per handshake, never in the memoised server.
	if ro := routedReadOnly(ctx); len(ro) > 0 && !s.kbsReadOnly {
		sentence := readOnlyKBsSentence(ro, routedReach(ctx))
		if out == "" {
			return sentence
		}
		return out + "\n\n" + sentence
	}
	return out
}

// inheritedGuides are the ancestors of k as the caller receives them: a readable
// one is named, a projected one brings its curated rules. A chain that cannot be
// read yields none: nothing here fails a handshake, and an ancestor the caller
// cannot read and that does not project is not in the chain, so the guide is
// byte-identical to its absence.
func inheritedGuides(ctx context.Context, k *kb.KB) []contract.InheritedGuide {
	chain, err := chainFor(ctx, k)
	if err != nil {
		return nil
	}
	var out []contract.InheritedGuide
	served := routedSetFrom(ctx)
	for _, e := range chain.Ancestors {
		if isolatedOutside(ctx, e.Name) {
			continue
		}
		g := contract.InheritedGuide{Name: e.Name, Served: containsString(served, e.Name)}
		if e.Mode == kb.ModeProjected {
			ak, ok := k.Mounts().Lookup(e.Name)
			if !ok || rejectArtifactSymlinks(ak.Root, "instructions.md") != nil {
				continue
			}
			body, d := contract.KBInstructionsFile(ak.Root)
			g.Projected, g.Curated, g.Locked = true, body, d.Locked
		}
		out = append(out, g)
	}
	return out
}
