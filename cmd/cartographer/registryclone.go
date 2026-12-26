package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

const (
	// registryMarkKey, in a clone's local git config, names the registry KB
	// that created or adopted the folder.
	registryMarkKey = "cartographer.registry"
	// registryUnpushedKey marks a scaffold whose push failed: the next call
	// pushes it instead of creating it again.
	registryUnpushedKey = "cartographer.registryunpushed"
	// The commit of a kept scaffold and its author: only a folder still at that
	// commit, with nothing changed, may be dropped.
	registryScaffoldKey    = "cartographer.registryscaffold"
	registryAuthorNameKey  = "cartographer.registryauthorname"
	registryAuthorEmailKey = "cartographer.registryauthoremail"
)

var (
	errRemoteNotAllowed = errors.New("the remote is not under any prefix of registry.remotes in the server's configuration")
	errRemoteNotKB      = errors.New("the remote holds content that is not a KB: it is not scaffolded")
	errScaffoldChanged  = errors.New("the remote has other commits and the folder under data holds changes beyond its unpushed scaffold: it is kept, move it aside by hand")
	errRemoteMismatch   = errors.New("remote_mismatch: the folder under data has another origin than the entry's remote")
)

// cloneRegistryKB puts the registry KB name at <data>/<name>: it clones
// spec.Remote, and publishes the scaffold of `kb create` on it first when the
// remote is empty or holds only a forge's initial commit (D906 is amended for
// registry KBs only). spec.BranchOverride is the entry's branch. scaffolded
// reports that this call published the scaffold, adopted the forge's files it
// kept. A folder already there is taken only when its origin is the entry's
// remote. On success the folder carries the registry's mark.
//
// A new folder is built under registryScratch and renamed into place with its
// keys set: a server stopped at any point leaves no folder that a later call
// would take for a finished one, or refuse.
func cloneRegistryKB(spec config.KBSpec, name string, cfg *config.Config) (dest string, scaffolded bool, adopted []string, err error) {
	// Before any git process: kbregistry.Read has asked already.
	remotes, err := kbregistry.ParseRemotes(cfg.Registry.Remotes)
	if err != nil {
		return "", false, nil, err
	}
	if !remotes.Allows(spec.Remote) {
		return "", false, nil, errRemoteNotAllowed
	}
	env := gitEnvForKB(name, cfg.CredentialsPath())
	dest = filepath.Join(cfg.Data, name)
	existed := isGitRepoDir(dest)
	if !existed {
		// Without .git it has no origin to match: only an empty folder may be
		// replaced by the clone.
		if err := checkRegistryVacant(dest); err != nil {
			return "", false, nil, err
		}
	}
	if existed {
		if err := checkRegistryOrigin(dest, spec.Remote); err != nil {
			return "", false, nil, err
		}
		if gitx.ConfigTrue(dest, registryUnpushedKey) {
			return pushRegistryScaffold(spec, name, cfg, env)
		}
	}
	if existed {
		// A folder this call did not clone is never removed.
		if !isKBDir(dest) {
			return "", false, nil, errors.New("the folder under data is not a KB: it is not scaffolded")
		}
		if err := markRegistryKB(dest, cfg); err != nil {
			return "", false, nil, err
		}
		return dest, false, nil, nil
	}
	scratch := registryScratch(cfg, name)
	built, err := cloneRegistryScratch(spec, name, scratch, env)
	if err != nil {
		return "", false, nil, err
	}
	defer os.RemoveAll(scratch)
	if isKBDir(built) {
		return placeRegistryKB(built, dest, cfg, false, nil)
	}
	empty, err := scaffoldableClone(built, env)
	if rerr := os.RemoveAll(built); rerr != nil {
		return "", false, nil, rerr
	}
	if err != nil {
		return "", false, nil, err
	}
	if !empty {
		if spec.BranchOverride != "" {
			return "", false, nil, errors.New(noOrphanRefusal)
		}
		return "", false, nil, errRemoteNotKB
	}

	res, err := scaffoldKBOnRemote(scaffoldOptions{
		dataDir: scratch, name: name, remote: spec.Remote, branch: spec.BranchOverride,
		noOrphan: true, env: env,
		w:      registryLog{name: name, remote: spec.Remote, scratch: scratch, data: cfg.Data},
		author: func(string) (string, string, bool) { return registryAuthor(cfg, name) },
	})
	if err != nil {
		if _, ok, _ := gitx.RemoteURLIfConfigured(built, "origin"); ok {
			// Only the push failed (D156).
			if lostRegistryRace(built, env) {
				return cloneWinner(spec, name, cfg, env, err)
			}
			if merr := keepRegistryScaffold(built, cfg, name); merr != nil {
				return "", false, nil, errors.Join(err, merr)
			}
			_, _, _, merr := placeRegistryKB(built, dest, cfg, false, nil)
			return "", false, nil, errors.Join(err, merr)
		}
		// Nothing was pushed: whatever is left is a partial scaffold.
		if rerr := os.RemoveAll(built); rerr != nil {
			return "", false, nil, errors.Join(err, rerr)
		}
		// Another server may have published between the clone and the push.
		return cloneWinner(spec, name, cfg, env, err)
	}
	logRegistryScaffold(name, spec.Remote)
	if len(res.adopted) > 0 {
		replaced := ""
		if res.replacedReadme {
			replaced = "; replaced README.md"
		}
		log.Printf("registry: KB %q adopted the forge's initial commit on %s: %s%s", name, res.originBranch, strings.Join(res.adopted, ", "), replaced)
	}
	return placeRegistryKB(built, dest, cfg, true, res.adopted)
}

// registryAuthor is the author of the KB's scaffold. fallback reports that
// git.identities has none.
func registryAuthor(cfg *config.Config, name string) (author, email string, fallback bool) {
	if n, e, ok := cfg.IdentityFor(name); ok {
		return n, e, false
	}
	n, e := kb.ServerIdentity()
	return n, e, true
}

// keepRegistryScaffold records what a scaffold whose push failed holds.
func keepRegistryScaffold(dir string, cfg *config.Config, name string) error {
	head, err := gitx.HeadSHA(dir)
	if err != nil {
		return err
	}
	author, email, _ := registryAuthor(cfg, name)
	for _, kv := range [][2]string{
		{registryScaffoldKey, head},
		{registryAuthorNameKey, author},
		{registryAuthorEmailKey, email},
		{registryUnpushedKey, "true"},
	} {
		if err := gitx.SetLocalConfig(dir, kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// untouchedScaffold reports that the kept folder holds the scaffold and nothing
// else: a server may have mounted it and written to it since.
func untouchedScaffold(dir string) bool {
	head, err := gitx.HeadSHA(dir)
	if err != nil || head != gitx.ConfigValue(dir, registryScaffoldKey) {
		return false
	}
	status, err := gitx.Status(dir)
	return err == nil && strings.TrimSpace(status) == ""
}

// scaffoldPublished reports that a fetched branch of origin holds the kept
// scaffold: it was pushed, by hand or by a sync, or in part. The scaffold is the
// recorded commit, or the HEAD of a folder that still is a KB: the guidance of a
// refused push says to re-author the commit, which changes its id.
func scaffoldPublished(dir string) bool {
	commits := []string{gitx.ConfigValue(dir, registryScaffoldKey)}
	if isKBDir(dir) {
		commits = append(commits, "HEAD")
	}
	branches, err := gitx.RemoteTrackingBranches(dir, "origin")
	if err != nil {
		return false
	}
	for _, b := range branches {
		for _, c := range commits {
			if ok, err := gitx.IsAncestor(dir, c, "origin/"+b); c != "" && err == nil && ok {
				return true
			}
		}
	}
	return false
}

// isKBDir reports whether dir has the file kb.Open asks for, without the writes
// kb.Open makes. The folder comes from a remote the registry named, so data/ and
// its index.md must be the repository's own, never links.
func isKBDir(dir string) bool {
	data, err := os.Lstat(filepath.Join(dir, "data"))
	if err != nil || !data.IsDir() {
		return false
	}
	index, err := os.Lstat(filepath.Join(dir, "data", "index.md"))
	return err == nil && index.Mode().IsRegular()
}

func markRegistryKB(dir string, cfg *config.Config) error {
	return gitx.SetLocalConfig(dir, registryMarkKey, cfg.Registry.KB)
}

// registryScratch is where the folder of the KB name is built. The dot keeps it
// out of KB discovery; what a stopped server left there is removed by the next
// call.
func registryScratch(cfg *config.Config, name string) string {
	return filepath.Join(cfg.Data, "."+name+".registry")
}

// cloneRegistryScratch clones the remote into an emptied scratch.
func cloneRegistryScratch(spec config.KBSpec, name, scratch string, env []string) (string, error) {
	if err := os.RemoveAll(scratch); err != nil {
		return "", err
	}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return "", err
	}
	built, err := ensureClonedKBOn(spec.Remote, name, scratch, spec.BranchOverride, env...)
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(scratch))
	}
	return built, nil
}

// placeRegistryKB marks the folder built in the scratch and renames it to dest.
func placeRegistryKB(built, dest string, cfg *config.Config, scaffolded bool, adopted []string) (string, bool, []string, error) {
	if err := markRegistryKB(built, cfg); err != nil {
		return "", false, nil, err
	}
	// dest may exist as an empty directory.
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return "", false, nil, err
	}
	if err := os.Rename(built, dest); err != nil {
		return "", false, nil, err
	}
	return dest, scaffolded, adopted, nil
}

func checkRegistryOrigin(dest, remote string) error {
	origin, err := gitx.RemoteURL(dest, "origin")
	if err != nil {
		return errRemoteMismatch
	}
	have, herr := kbregistry.RemoteKey(strings.TrimSpace(origin))
	want, werr := kbregistry.RemoteKey(remote)
	if herr != nil || werr != nil || have != want {
		return errRemoteMismatch
	}
	return nil
}

// checkRegistryVacant accepts a dest that is absent or an empty directory: a
// file, a link or a folder holding anything was not made by the registry.
func checkRegistryVacant(dest string) error {
	info, err := os.Lstat(dest)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errRemoteMismatch
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errRemoteMismatch
	}
	return nil
}

// scaffoldableClone reports whether the fresh clone at dest, which is not a KB,
// is of an empty remote or of a forge's initial commit on its only branch, as
// adoptForgeCommit asks.
func scaffoldableClone(dest string, env []string) (bool, error) {
	refs, err := gitx.LsRemote(dest, "origin", env...)
	if err != nil || !refs.HasRefs {
		return err == nil, err
	}
	if len(refs.Branches) != 1 {
		return false, nil
	}
	ref := "HEAD"
	if gitx.HeadUnborn(dest) {
		// Unborn also when the remote's HEAD names a branch it lacks.
		ref = "origin/" + refs.Branches[0]
	}
	_, ok, err := gitx.ForgeInitialized(dest, ref)
	return ok, err
}

// lostRegistryRace reports that the remote's branch now holds commits the
// refused scaffold does not build on: another server published first. A
// refusal by a forge's rule leaves the branch absent or behind the scaffold.
func lostRegistryRace(dest string, env []string) bool {
	branch, err := gitx.Branch(dest)
	if err != nil || gitx.Fetch(dest, "origin", env...) != nil || !gitx.RemoteBranchExists(dest, "origin", branch) {
		return false
	}
	behind, err := gitx.IsAncestor(dest, "origin/"+branch, "HEAD")
	return err == nil && !behind
}

// cloneWinner clones the remote to <data>/<name>, which is vacant: it removes
// nothing there. When the remote is not a KB, no folder is made and cause is
// returned.
func cloneWinner(spec config.KBSpec, name string, cfg *config.Config, env []string, cause error) (string, bool, []string, error) {
	dest := filepath.Join(cfg.Data, name)
	scratch := registryScratch(cfg, name)
	built, err := cloneRegistryScratch(spec, name, scratch, env)
	if err != nil {
		return "", false, nil, errors.Join(cause, err)
	}
	defer os.RemoveAll(scratch)
	if !isKBDir(built) {
		return "", false, nil, cause
	}
	return placeRegistryKB(built, dest, cfg, false, nil)
}

// pushRegistryScaffold finishes a scaffold kept after a refused push: the
// branch it is on, then the entry's branch when that is another one. An
// untouched, unpublished scaffold whose author git.identities no longer names
// is made again, so that a corrected identity reaches the forge. A folder with
// anything beyond the scaffold is never removed.
func pushRegistryScaffold(spec config.KBSpec, name string, cfg *config.Config, env []string) (string, bool, []string, error) {
	dest := filepath.Join(cfg.Data, name)
	current, err := gitx.Branch(dest)
	if err != nil {
		return "", false, nil, err
	}
	author, email, _ := registryAuthor(cfg, name)
	stale := author != gitx.ConfigValue(dest, registryAuthorNameKey) || email != gitx.ConfigValue(dest, registryAuthorEmailKey)
	if stale && untouchedScaffold(dest) && gitx.Fetch(dest, "origin", env...) == nil && !scaffoldPublished(dest) {
		if err := os.RemoveAll(dest); err != nil {
			return "", false, nil, err
		}
		return cloneRegistryKB(spec, name, cfg)
	}
	if err := gitx.PushSetUpstream(dest, "origin", current, env...); err != nil {
		if lostRegistryRace(dest, env) {
			if scaffoldPublished(dest) {
				// Others have built on it: it is a KB's clone like any other.
				if err := gitx.SetLocalConfig(dest, registryUnpushedKey, "false"); err != nil {
					return "", false, nil, err
				}
				if err := markRegistryKB(dest, cfg); err != nil {
					return "", false, nil, err
				}
				return dest, false, nil, nil
			}
			if !untouchedScaffold(dest) {
				return "", false, nil, errors.Join(errScaffoldChanged, err)
			}
			if rerr := os.RemoveAll(dest); rerr != nil {
				return "", false, nil, errors.Join(err, rerr)
			}
			return cloneWinner(spec, name, cfg, env, err)
		}
		writePushRefusalHintsForRegistry(name, spec.Remote, dest, err)
		return "", false, nil, err
	}
	if want := spec.BranchOverride; want != "" && want != current {
		if err := pushKBBranch(dest, want, env...); err != nil {
			writePushRefusalHintsForRegistry(name, spec.Remote, dest, err)
			return "", false, nil, err
		}
	}
	if err := gitx.SetRemoteHeadAuto(dest, "origin", current, env...); err != nil {
		log.Printf("registry: KB %q: origin/HEAD not set: %v", name, err)
	}
	if err := gitx.SetLocalConfig(dest, registryUnpushedKey, "false"); err != nil {
		return "", false, nil, err
	}
	if err := markRegistryKB(dest, cfg); err != nil {
		return "", false, nil, err
	}
	logRegistryScaffold(name, spec.Remote)
	return dest, true, nil, nil
}

// writePushRefusalHintsForRegistry logs the hints of `kb create` for a retried
// push. They name the author of the kept commit, the one the forge was sent.
func writePushRefusalHintsForRegistry(name, remote, dest string, cause error) {
	author, email := gitx.ConfigValue(dest, registryAuthorNameKey), gitx.ConfigValue(dest, registryAuthorEmailKey)
	_, serverEmail := kb.ServerIdentity()
	w := registryLog{name: name, remote: remote}
	fmt.Fprintln(w, "Error:", cause)
	writePushRefusalHintsFor(w, cause, remote, author, email, email == serverEmail)
}

func logRegistryScaffold(name, remote string) {
	log.Printf("registry: scaffolded KB %q on %s", name, gitx.RedactRemoteURL(remote))
}

// registryLog is the diagnostics writer of the server: one redacted log line
// per line written. A path under scratch is shown where the folder ends up,
// under data: the hints of `kb create` name it.
type registryLog struct{ name, remote, scratch, data string }

var _ io.Writer = registryLog{}

func (l registryLog) Write(p []byte) (int, error) {
	for _, line := range strings.Split(string(p), "\n") {
		if strings.TrimSpace(line) != "" {
			if l.scratch != "" {
				line = strings.ReplaceAll(line, l.scratch, l.data)
			}
			log.Printf("registry: KB %q: %s", l.name, gitx.RedactRemoteText(line, l.remote))
		}
	}
	return len(p), nil
}
