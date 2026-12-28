package provisioning

import (
	"errors"
	"fmt"
	"os"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// refuse records a symlink refusal against one artifact and reports whether the
// caller should skip it and carry on. Anything else is a real error and stays
// fatal to the pass. One symlinked skill directory must not abort a whole sync —
// same treatment Apply already gives an unsupported kind. The artifact is left
// out of Written; a refused write of a new artifact is not recorded in the
// lockfile, while Apply's refuseArtifact keeps the previous entry of a refused
// update, so the next sync retries and reports again either way.
func refuse(result *AppliedResult, a contract.Artifact, err error) bool {
	if !IsRefusal(err) {
		return false
	}
	result.Refused = append(result.Refused, a)
	if errors.Is(err, ErrInvalidArtifactFile) {
		result.RefusedInvalid = append(result.RefusedInvalid, a)
	}
	noteRefusalCause(result, a, err)
	changed := configurator.ConfigChanged(err)
	// A hook is one too: registering a Codex hook reads config.toml.
	if changed || (a.Kind == "mcp" || a.Kind == "hook") && errors.Is(err, configurator.ErrUnusableConfig) {
		result.RefusedChanged = append(result.RefusedChanged, a)
		if changed {
			result.ChangedFile = configurator.UnusableConfigPath(err)
		} else {
			result.InvalidFile = configurator.UnusableConfigPath(err)
		}
	}
	result.Warnings = append(result.Warnings, fmt.Sprintf("%s/%s not installed: %v", a.Kind, a.Name, err))
	return true
}

// noteRefusalCause records a in RefusedCopy or RefusedLink. The copy comes
// first: a link in the folder of the copies is not one at the destination.
func noteRefusalCause(result *AppliedResult, a contract.Artifact, err error) {
	switch {
	case errors.Is(err, ErrBackupFailed):
		result.RefusedCopy = append(result.RefusedCopy, a)
	case errors.Is(err, ErrSymlinkDestination):
		result.RefusedLink = append(result.RefusedLink, a)
	}
}

// ErrSymlinkDestination is the refusal internal/safewrite returns for a
// destination — the file itself or any directory component under the client base
// dir — that is a symlink or anything else that is not a plain file or a plain
// directory. It is the same error value, so errors.Is matches on either name
// (D148).
var ErrSymlinkDestination = safewrite.ErrSymlinkDestination

// The guard itself lives in internal/safewrite, which the configurator and
// blocktext packages also need and cannot take from here (this package imports
// them). These are the names the rest of the package has always used.

func isUnsafeDestination(path string) bool { return safewrite.IsUnsafe(path) }

func ensureSafeDir(baseDir, relDir string) error { return safewrite.EnsureSafeDir(baseDir, relDir) }

func writeFileNoFollow(path string, data []byte, perm os.FileMode) error {
	return safewrite.WriteFileNoFollow(path, data, perm)
}

// writeFileAtomicNoFollow is safewrite.WriteFileAtomicNoFollow: the writer of the
// files the user shares with Cartographer (the instructions block's file, the
// lockfile, a client's JSON config). A file of Cartographer's own, written whole,
// keeps writeFileNoFollow.
func writeFileAtomicNoFollow(baseDir, path string, data []byte, perm os.FileMode) error {
	return safewrite.WriteFileAtomicNoFollow(baseDir, path, data, perm)
}

// mkdirAllNoFollow makes dir and records, in the created-files ledger, every
// directory it made itself (a component that existed, or that another process
// made first, is not recorded): a prune removes an empty level only when it is
// listed (D2409 amended). clinehooks.go (base: Documents) and repohygiene.go
// (.git/info) call safewrite directly and record nothing. A failure to record is ignored on purpose: the
// directory stays unknown to the ledger, which is the safe direction (never
// removed). Dry runs never reach it: every caller is behind !DryRun.
func mkdirAllNoFollow(baseDir, dir string, perm os.FileMode) error {
	created, err := safewrite.MkdirAllNoFollowCreated(baseDir, dir, perm)
	if len(created) > 0 {
		_ = configurator.NoteCreatedDirs(baseDir, created)
	}
	return err
}

// refusePrune is refuse for the removal side: a managed file that could not be
// pruned because it, or its registration, sits behind a symlink. It is left out
// of the pruned list and kept in the lockfile by the caller, so the next sync
// retries and reports again; one artifact is reported once however many of its
// files were refused.
func refusePrune(result *AppliedResult, mf ManagedFile, err error) {
	if configurator.ConfigChanged(err) {
		result.ChangedFile = configurator.UnusableConfigPath(err)
	}
	for _, a := range result.RefusedRemovals {
		if a.Kind == mf.Kind && a.Name == mf.Name {
			return
		}
	}
	result.RefusedRemovals = append(result.RefusedRemovals, contract.Artifact{Kind: mf.Kind, Name: mf.Name, Source: mf.Source})
	result.Warnings = append(result.Warnings, fmt.Sprintf("%s/%s not removed: %v", mf.Kind, mf.Name, err))
}
