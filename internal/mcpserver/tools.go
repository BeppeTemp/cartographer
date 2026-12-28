package mcpserver

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// Deps holds the optional dependencies for tool registration.
type Deps struct {
	SQLIndex       *sqlindex.Index    // nil → in-memory index
	BundleFS       fs.FS              // nil → no bundled skills
	ArtifactSigner ed25519.PrivateKey // nil → KB artifacts remain unsigned
	// SignerFor returns the artifact key of another mounted KB, by mount name: a
	// projected ancestor's artifacts are signed by the ancestor, never by the KB
	// that is pulled. Nil or a nil key: the projection stays unsigned.
	SignerFor func(name string) ed25519.PrivateKey
	// RoutedMount says this server's KBs are reachable through the single
	// routed endpoint (D187). It reaches the generated instructions block, the
	// part the model actually reads, so the imprinting names the bare tools and
	// the `kb` value to pass — a wrong name there is worse than the duplication
	// routing removes.
	RoutedMount bool
	// KBByName resolves another KB mounted on the same server, for the one tool
	// that touches two of them (concept_transfer, D760). Nil — single-KB stdio —
	// makes that tool answer that it needs a server mounting both KBs.
	KBByName func(name string) (*kb.KB, bool)
	// CallKB runs a tool of another mounted KB through that KB's own Server, as
	// if the caller had called it there (authorization, hooks, audit, lock,
	// write gate, commit and push are the target's). It is how a write in one
	// KB reaches another after the first released its lock (crossrewrite.go).
	// Nil (single-KB stdio, bare tests) means there is no other KB.
	CallKB func(ctx context.Context, name, tool string, args json.RawMessage) ToolResult
	// Presets are the presets of the plugins pinned in the server config, for
	// preset_list; none (the default) lists nothing.
	Presets []PresetEntry
	// PluginTools are the tools of the plugins' server scripts to serve on this
	// KB, already filtered to the KBs of each plugin's pin; none (the default)
	// serves none.
	PluginTools []PluginTool
}

// RegisterKBTools registers all KB tools on the server, including search,
// navigation and bundled skills, according to the provided Deps.
//
//   - search / reindex: if deps.SQLIndex is set, keyword search runs
//     against SQLite FTS5, falling back to the in-memory index on failure;
//     otherwise it runs against the in-memory keyword index. Keyword search is
//     the only mode (D135).
//   - no write tool touches an index: every search reconciles both indexes
//     with the files first (D245), so a write — or any other change to a
//     concept file — is reflected by the next search.
//   - skill_list: if deps.BundleFS is set, uses the bundle-aware variant and also
//     registers skill_install, sync_check and sync_pull; otherwise uses
//     the installed-only variant.
//
// Builds the keyword index at registration time.
func RegisterKBTools(s *Server, k *kb.KB, deps Deps) {
	if s.PolicyKB() != "" {
		k.AuthName = s.PolicyKB()
	}
	s.kbRef = k
	s.guideBundle = deps.BundleFS
	s.kbArtifacts = artifactSource{signer: deps.ArtifactSigner}
	installPolicy(s, k)
	// A session a restart left, or one that expired meanwhile: dropped, or its
	// timer re-armed (importstore.go).
	sweepImports(k)
	register := func(t Tool) {
		t.ResourceClass = resourceClassForTool(t.Name)
		if t.ResourceClass == "" {
			panic("mcpserver: tool without resource class: " + t.Name)
		}
		if t.ReadOnly {
			t = readSyncWrap(k, t)
		}
		if t.ResourceClass == resourceCollection {
			t = visibilityMemoWrap(k, t)
		}
		s.RegisterTool(t)
	}

	// D76/WP4: route conflicts detected by the async push worker (see
	// pushworker.go) through the same conflict-registry/degraded handling
	// used for synchronous pushes in gitWrap. No-op when SyncOutDebounce==0
	// (the worker is never started in that case).
	k.OnPushConflict = func(rce *gitx.RebaseConflictError) {
		n, _, _ := handleConflictError(k, rce)
		fmt.Fprintf(os.Stderr,
			"cartographer: git conflict during async push: registered %d concept(s) as degraded\n", n)
	}

	// The search indexes follow the files by validation (D245): the first
	// reconciliation fills the live index (and brings SQLite in line), and
	// every search, pull and reindex after it applies only the delta.
	rec := newSearchReconciler(k, deps.SQLIndex)
	misses := newSearchMissLog(k)
	reads := newReadAccessLog(k)
	s.reads = reads
	setSearchState(&kbSearchState{k: k, rec: rec, deps: deps, misses: misses, reads: reads})
	// The miss re-check (D319) must come after newSearchReconciler, which it
	// closes over, and must use the in-memory index only: FTS5 may be absent
	// or failing, and the live index is always there. No auth filter — this is
	// the server checking its own telemetry, not a user query.
	misses.SetCheckPrepare(func() {
		if _, err := rec.reconcile(); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: search-miss re-check: %v\n", err)
		}
	})
	misses.SetChecker(func(query string) bool {
		return len(rec.live.searchFiltered(query, "", 1, nil, k.Language())) > 0
	})
	s.uiSearch = func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
		defer s.beginCall()() // the UI API calls it past RegisterTool (WaitCalls)
		return handleSearch(ctx, k, rec, nil, nil, deps, args)
	}
	if _, err := rec.reconcile(); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: build search index: %v\n", err)
	}
	k.SetHooks(func() {
		k.OnSyncIn = func() {
			stats, err := rec.reconcile()
			if err != nil {
				fmt.Fprintf(os.Stderr, "cartographer: reconcile after git sync: %v\n", err)
				return
			}
			if stats.Indexed > 0 || stats.Updated > 0 || stats.Removed > 0 {
				fmt.Fprintf(os.Stderr, "cartographer: reconciled index after git sync: indexed=%d updated=%d removed=%d\n", stats.Indexed, stats.Updated, stats.Removed)
			}
		}
	})

	register(toolAtlasOverview(k))
	register(toolIndexGet(k))
	register(toolConceptRead(k, reads))
	register(toolConceptHistory(k))
	register(toolLogTail(k))
	register(toolChangesSince(k))
	sim := &similarFinder{k: k, rec: rec, deps: deps}
	facts := &factFinder{k: k, rec: rec, deps: deps}
	register(gitWrap(k, toolConceptWrite(k, sim, facts)))
	register(gitWrap(k, toolConceptPatch(k, facts)))
	register(gitWrap(k, toolIndexPatch(k)))
	register(gitWrap(k, toolMapCreate(k)))
	register(gitWrap(k, toolMapUpdate(k)))
	register(gitWrap(k, toolMapDelete(k)))
	register(gitWrap(k, toolConceptExpand(k)))
	register(gitWrap(k, toolLogAppend(k)))
	register(gitWrap(k, toolSnapshot(k)))
	register(toolValidate(k))
	register(toolMapList(k))
	register(toolConceptList(k))
	register(toolGraphNeighbors(k))
	register(toolGraphContext(k, rec, deps))
	register(toolLinkSuggest(k, rec, deps))
	register(toolGraphPath(k))
	register(toolGraphEdges(k))
	register(toolSearch(k, rec, misses, reads, deps))
	register(toolReindex(k, rec, deps))
	register(toolLint(k))
	register(kbRepairTool(s, k))
	register(gitWrap(k, toolRepairRevert(k)))
	register(toolCommitGate(k))
	register(toolGateCheck(k))
	register(gitWrap(k, toolSupersede(k)))
	register(withCrossRewrite(deps, k, gitWrap(k, toolConceptMove(k, rec))))
	register(gitWrap(k, toolCrossLinkRewrite(k)))
	// Takes both KBs' git locks and commits each itself (D760): not gitWrap.
	register(withCrossRewrite(deps, k, toolConceptTransfer(k, deps)))
	register(withCrossRewrite(deps, k, gitWrap(k, toolConceptArchive(k))))
	register(gitWrap(k, toolConceptBatch(k, facts)))
	// The stage actions use local state only (importstore.go): no KB lock; its
	// commit action runs through gitWrap inside the tool.
	register(toolImportSession(k, facts))
	register(gitWrap(k, toolConceptDelete(k)))
	register(gitWrap(k, toolConflictResolve(k)))
	cc := &conformanceCache{}
	s.conformance = cc
	register(toolKBStatus(k, misses, reads, s.version, s.knownLatestVersion, s.feedbackDestination, s.atlasKBURL, s.registryStatus, cc, pluginsOnKB(deps.PluginTools)))
	register(toolKBReview(k, cc))
	register(toolWorkList(k, cc))
	register(toolDashboardList(k))
	register(toolDashboardGet(k, cc))
	// Not in gatedTool: a dashboard is no concept, so it cannot add a finding the write gate judges.
	register(gitWrap(k, toolDashboardPatch(k, cc)))
	register(gitWrap(k, toolDashboardDelete(k)))
	// Core on every connection (D1100): a host that gives the model only tools
	// reaches the guide and the procedures here, bundle or not.
	register(toolKBGuide(k, deps, s.feedbackDestination, s.isRegistryGuide))
	register(toolContradictionReport(k))
	register(gitWrap(k, toolSourceRegister(k)))
	register(toolSourceList(k))
	register(gitWrap(k, toolIngestSetup(k)))
	register(toolConflictsList(k))
	register(toolSyncStatus(k))
	register(toolGitConflictResolve(k))
	register(toolServiceGet(k))
	register(toolServiceList(k))
	// Secret resolution requires rw scope but is still a read-side operation;
	// wrap explicitly so a synchronised KB is fresh before decryption.
	register(readSyncWrap(k, toolSecretResolve(k)))
	register(readSyncWrap(k, toolSecretList(k)))
	register(gitWrap(k, toolSecretSet(k)))
	register(gitWrap(k, toolSecretsInit(k)))
	register(toolArtifactRead(k))
	register(toolArtifactList(k))
	register(toolTemplateList(k))
	register(toolPresetList(deps.Presets))
	// In memory, never git: no gitWrap (D2891).
	register(toolLease(newLeaseTable()))
	register(gitWrap(k, toolConceptNew(k, sim, facts)))
	register(gitWrap(k, toolConceptMerge(k)))
	register(gitWrap(k, toolConceptCollapse(k)))
	register(toolAssetRead(k))
	register(toolAssetList(k))
	register(gitWrap(k, toolAssetWrite(k)))
	register(gitWrap(k, toolAssetDelete(k)))
	register(gitWrap(k, toolArtifactWrite(k)))
	register(gitWrap(k, toolArtifactDelete(k)))
	// Takes both KBs' git locks and commits each itself (D782): not gitWrap.
	register(toolArtifactMove(k, deps))

	if deps.BundleFS != nil {
		register(toolSkillListWithBundle(k, deps.BundleFS))
		register(gitWrap(k, toolSkillInstall(k, deps.BundleFS)))
		register(toolSyncCheck(k, deps.BundleFS, deps.RoutedMount, deps.ArtifactSigner, deps.SignerFor))
		register(toolSyncPull(k, deps.BundleFS, deps.RoutedMount, deps.ArtifactSigner, deps.SignerFor, s.feedbackDestination))
	} else {
		register(toolSkillList(k))
	}
	// After the core tools: a plugin tool never replaces one (the start refuses
	// a name equal to a core tool) and is not part of the static table.
	RegisterPluginTools(s, k, deps.PluginTools)
}
