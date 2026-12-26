package main

import (
	"errors"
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

// registryMarkKey, in a clone's local git config, names the registry KB that
// created or adopted the folder.
const registryMarkKey = "cartographer.registry"

var (
	errRemoteNotAllowed = errors.New("the remote is not under any prefix of registry.remotes in the server's configuration")
	errRemoteNotKB      = errors.New("the remote holds content that is not a KB: it is not scaffolded")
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
// keys set: a server stopped at any point, or a refused push, leaves no folder
// that a later call would take for a finished one, or refuse. The next call
// makes the scaffold again. Nothing but an empty directory at <data>/<name> is
// ever removed.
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
		// A folder this call did not clone is never removed.
		if err := checkRegistryOrigin(dest, spec.Remote); err != nil {
			return "", false, nil, err
		}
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
		noOrphan: true, nothingKept: true, env: env,
		w:      registryLog{name: name, remote: spec.Remote, scratch: scratch, data: cfg.Data},
		author: func(string) (string, string, bool) { return registryAuthor(cfg, name) },
	})
	if err != nil {
		// Another server may have published between the clone and the push.
		// A push refused for another reason fails this call, also when it
		// left the default branch on the remote. The scratch is removed on
		// return.
		_, attached, _ := gitx.RemoteURLIfConfigured(built, "origin")
		if !attached || lostRegistryRace(built, env) {
			return cloneWinner(spec, name, cfg, env, err)
		}
		return "", false, nil, err
	}
	logRegistryScaffold(name, spec.Remote)
	if len(res.adopted) > 0 {
		replaced := ""
		if res.replacedReadme {
			replaced = "; replaced README.md"
		}
		log.Printf("registry: KB %q adopted the forge's initial commit on %s: %s%s", name, res.originBranch, escapeControl(strings.Join(res.adopted, ", ")), replaced)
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

func logRegistryScaffold(name, remote string) {
	log.Printf("registry: scaffolded KB %q on %s", name, gitx.RedactRemoteURL(remote))
}

// registryLog is the diagnostics writer of the server: one redacted log line
// per line written. A path under scratch is shown where the folder ends up,
// under data: the identity warning of `kb create` names it.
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
