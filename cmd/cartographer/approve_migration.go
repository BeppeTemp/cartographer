package main

import (
	"fmt"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// migratePreApprovalInstalls is the one-time migration of D1166: a hook, skill
// or agent that a client installed before D1141 asked for approvals, and that
// the KB still serves with the same content hash, is approved as
// `cartographer approve` would, because that file already runs identically. It
// runs on the first sync of a client configuration that has never run it: the
// marker (cfg.ApprovalsMigrated, kept in the state file) is set by the same
// call and never cleared, so a later `approve revoke` is not undone. An artifact
// whose hash differs from its lock entry, or that is not in the lock, is left
// needs_approval. cfg is modified in memory; the caller saves it. It reports
// whether cfg changed.
//
// complete says that every KB was pulled: with a failed pull a KB's artifacts
// are missing from the manifests, so the migration waits for a whole run
// instead of spending its single chance.
func migratePreApprovalInstalls(w io.Writer, cfg *clientconfig.Config, lockFile provisioning.LockFile, manifests map[string]contract.Manifest, projections []syncProjection, complete bool) bool {
	return migratePreApprovals(w, "approved", cfg, lockFile, manifests, projections, complete)
}

// previewPreApprovalInstalls is the dry run of migratePreApprovalInstalls
// (#1176): it prints `would approve …` for what the real sync would approve and
// returns the approval hashes that sync would apply with, so the dry run reports
// needs_approval only for the rest. cfg, its marker included, is left untouched.
func previewPreApprovalInstalls(w io.Writer, cfg *clientconfig.Config, lockFile provisioning.LockFile, manifests map[string]contract.Manifest, projections []syncProjection, complete bool) map[string]string {
	scratch := *cfg // the servers and their caches tell which names are one KB
	scratch.MCPApprovals = map[string]map[string]clientconfig.MCPApproval{}
	for source, entries := range cfg.MCPApprovals {
		scratch.MCPApprovals[source] = maps.Clone(entries)
	}
	migratePreApprovals(w, "would approve", &scratch, lockFile, manifests, projections, complete)
	return scratch.ApprovedMCPHashes()
}

func migratePreApprovals(w io.Writer, verb string, cfg *clientconfig.Config, lockFile provisioning.LockFile, manifests map[string]contract.Manifest, projections []syncProjection, complete bool) bool {
	if cfg.ApprovalsMigrated || !complete {
		return false
	}
	cfg.ApprovalsMigrated = true
	opts := provisioning.ApplyOptions{ApprovedMCP: cfg.ApprovedMCPHashes()}
	done := map[string]bool{}
	for _, p := range projections {
		lock := lockFile.ForProjection(p.Key())
		for _, a := range manifests[projectionKey(p)].Artifacts {
			key := a.Source + "\x00" + provisioning.ApprovalName(a)
			if done[key] || !provisioning.InstalledBeforeApprovals(a, lock, opts) {
				continue
			}
			source, _ := approvalSource(a)
			if err := cfg.ApproveMCP(source, provisioning.ApprovalName(a), a.ContentHash, time.Now()); err != nil {
				continue
			}
			done[key] = true
			fmt.Fprintf(w, "%s %s/%s [kb:%s]: installed before approvals existed, unchanged\n", verb, escapeControl(a.Kind), escapeControl(a.Name), escapeControl(source))
		}
	}
	return true
}

// approvalSource is the KB name an approval of a is stored under, and false for
// an artifact that is not a KB's (a plugin or the bundle has no approval entry).
func approvalSource(a contract.Artifact) (string, bool) {
	return strings.CutPrefix(a.Source, "kb:")
}

// recordedApprovalHash is the approval hash an approval of a records: recomputed
// from the files in hand under the current scheme, never the value the server
// sent. "" when a has no files or covers nothing, which leaves the approval on
// its content hash alone.
func recordedApprovalHash(a contract.Artifact) string {
	a, _ = a.Origin()
	return contract.ApprovalHashFiles(a.Kind, a.Files)
}

// approvedFilesOf is the per-file list an approval of a records (digests, never
// content): the approval items of a skill, agent or hook, recomputed from the
// files in hand. nil for any other kind and when the list is empty or longer than
// an artifact may be.
func approvedFilesOf(a contract.Artifact) []clientconfig.ApprovedFile {
	a, _ = a.Origin()
	if a.Kind != "skill" && a.Kind != "agent" && a.Kind != "hook" {
		return nil
	}
	items := contract.ApprovalItems(a.Kind, a.Files)
	if len(items) > contract.ArtifactMaxFiles {
		return nil
	}
	var out []clientconfig.ApprovedFile
	for _, it := range items {
		out = append(out, clientconfig.ApprovedFile{Path: it.Path, Part: it.Part, Exec: it.Exec, SHA256: it.SHA256})
	}
	return out
}

// fillApprovalHashes is the lazy migration to the approval hash (D2772):
// an approval stored with no approval hash, or under a scheme other than the
// current one, that still stands on the artifact the manifests serve (its content
// hash is equal, or the hash recomputed under its own scheme is) gets the current
// hash, recomputed from the artifact's own files. It changes nothing else of the
// entry, so no prompt follows. An artifact without files fills nothing whatever
// ApprovalHash it claims, and a run that did not pull every KB fills nothing for
// any: its manifests are incomplete. cfg is modified in memory (an unreadable
// machine file holds no approval here, and Save refuses to replace it); the
// caller saves it and skips this on a dry run. It reports whether cfg changed.
func fillApprovalHashes(cfg *clientconfig.Config, manifests map[string]contract.Manifest, complete bool) bool {
	if !complete || len(cfg.MCPApprovals) == 0 {
		return false
	}
	// filled is, per approval key, the hash every manifest copy of the artifact
	// recomputes; "" marks a key whose copies disagree or cannot be hashed.
	filled := map[string]string{}
	filledFiles := map[string][]clientconfig.ApprovedFile{}
	for _, m := range manifests {
		for _, a := range m.Artifacts {
			source, ok := approvalSource(a)
			if !ok {
				continue
			}
			o, _ := a.Origin()
			stored, entry, has := cfg.ApprovalFor(source, provisioning.ApprovalName(a))
			if !has || strings.HasPrefix(entry.ApprovalHash, contract.ApprovalSchemeCurrent+":") {
				continue
			}
			key := stored + "\x00" + provisioning.ApprovalName(a)
			hash := ""
			if provisioning.StoredApprovalStands(o, entry.ContentHash, entry.ApprovalHash) {
				hash = recordedApprovalHash(o)
				filledFiles[key] = approvedFilesOf(o)
			}
			if prev, seen := filled[key]; seen && prev != hash {
				hash = ""
			}
			filled[key] = hash
		}
	}
	changed := false
	for key, hash := range filled {
		source, name, _ := strings.Cut(key, "\x00")
		entry := cfg.MCPApprovals[source][name]
		if hash == "" || entry.ApprovalHash == hash {
			continue
		}
		entry.ApprovalHash = hash
		entry.Files = filledFiles[key] // the list of what the hash covers, digests only
		cfg.MCPApprovals[source][name] = entry
		changed = true
	}
	return changed
}
