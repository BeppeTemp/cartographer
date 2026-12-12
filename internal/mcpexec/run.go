package mcpexec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// RunRefusedStatus is the exit status of a run that was refused before
// anything started: the script never ran, and its own statuses (0 to 124,
// 126 and up) stay distinguishable from it.
const RunRefusedStatus = 125

// RunRefusal is a refusal of PrepareRun: its text is the line `cartographer
// run` prints on stderr, and the status is RunRefusedStatus. It never holds a
// secret value or a byte of the script.
type RunRefusal struct{ Msg string }

func (e *RunRefusal) Error() string { return "cartographer run: " + e.Msg }

// Status is the exit status of the refused run.
func (e *RunRefusal) Status() int { return RunRefusedStatus }

func refuse(format string, a ...any) error {
	return &RunRefusal{Msg: fmt.Sprintf(format, a...)}
}

// RunDeps is what PrepareRun needs beyond a Deps. The fields that reach into
// the provisioning package are functions: this package imports contract only.
type RunDeps struct {
	Deps
	// Manifest returns the artifacts the client merged for kb, each with its
	// files in memory (a.Files), as sync_pull delivers them.
	Manifest func(ctx context.Context, kb string) ([]contract.Artifact, error)
	// ApprovalStands reports whether the stored approval of the artifact
	// covers it (provisioning.ApprovalStands over the client's approvals). It
	// is the only judge of authorization: the content hash is compared
	// nowhere else in this file.
	ApprovalStands func(a contract.Artifact) bool
	// GOOS is the platform, runtime.GOOS when empty; a seam for a test.
	GOOS string
	// ClientDir is the client's own directory (clientconfig.TargetDir when
	// empty): the root safewrite walks from, and the parent of the private
	// directory a run is materialized in.
	ClientDir string
}

// Prepared is a skill script that was found, authorized and written. No
// process was started.
type Prepared struct {
	KB, Skill, Script string
	// ApprovalName is the key of the approval the run stands on (skill/<name>).
	ApprovalName string
	// Dir is the private directory (mode 0700) holding the whole skill, and
	// ScriptPath the script inside it.
	Dir, ScriptPath string
	// Files are the bytes that were hashed, authorized and written.
	Files []contract.ArtifactFile
	// Cleanup removes Dir; it is idempotent and the caller runs it on every
	// exit path.
	Cleanup func()
}

// PrepareRun resolves ref (<kb>/<skill>/<script>), refuses it unless the skill
// is a KB's own, approved skill and the script is a declared command of it,
// and writes the approved bytes into a fresh private directory. Every check
// comes before the first secret call; a refusal is a *RunRefusal and leaves no
// directory behind.
func PrepareRun(ctx context.Context, d RunDeps, ref string) (*Prepared, error) {
	goos := d.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "windows" {
		return nil, refuse("cartographer run is not supported on windows yet")
	}
	kb, skill, script, err := splitRunRef(ref)
	if err != nil {
		return nil, err
	}
	if d.Manifest == nil || d.ApprovalStands == nil {
		return nil, refuse("this client cannot read the manifest or the approvals")
	}
	arts, err := d.Manifest(ctx, kb)
	if err != nil {
		return nil, refuse("cannot read the manifest of KB %s: %s", client.Escape(kb), client.Escape(err.Error()))
	}
	a, ok := findRunSkill(arts, kb, skill)
	if !ok {
		return nil, refuse("no skill %s in KB %s (a skill of an ancestor KB, a bundled skill or one derived from an agent is not run)", client.Escape(skill), client.Escape(kb))
	}
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil {
		return nil, refuse("skill %s: %s", client.Escape(skill), client.Escape(err.Error()))
	}
	if err := checkRunFiles(files); err != nil {
		return nil, refuse("skill %s: %s", client.Escape(skill), client.Escape(err.Error()))
	}
	// Case-sensitive: a spelling that only differs in case is another file on
	// a case-sensitive disk and the same one on a folding disk.
	var file *contract.ArtifactFile
	for i := range files {
		if files[i].Path == script {
			file = &files[i]
		}
	}
	if file == nil {
		return nil, refuse("skill %s has no file %s", client.Escape(skill), client.Escape(script))
	}
	if !file.Executable {
		return nil, refuse("%s of skill %s has no execute bit: only a file the skill declares executable is run", client.Escape(script), client.Escape(skill))
	}

	// The bytes executed are the bytes approved: hash exactly the files that
	// will be written, never the hash the manifest carried.
	judged := a
	judged.Files = files
	judged.ContentHash = contract.HashArtifactFiles(files)
	judged.ApprovalHash = contract.ApprovalHashFiles(judged.Kind, files)
	if !d.ApprovalStands(judged) {
		return nil, refuse("skill %s is not approved, or the skill changed since you approved it; run cartographer sync, then %s", client.Escape(skill), approveSkillCommand(kb, skill))
	}

	dir, cleanup, err := materialize(d.ClientDir, files)
	if err != nil {
		return nil, refuse("cannot prepare the private directory: %s", client.Escape(err.Error()))
	}
	return &Prepared{
		KB: kb, Skill: skill, Script: script,
		ApprovalName: "skill/" + skill,
		Dir:          dir,
		ScriptPath:   filepath.Join(dir, filepath.FromSlash(script)),
		Files:        files,
		Cleanup:      cleanup,
	}, nil
}

// splitRunRef cuts <kb>/<skill>/<script> and checks the script path: relative,
// canonical, no `..`, no hidden segment. Matching a manifest file comes later.
func splitRunRef(ref string) (kb, skill, script string, err error) {
	parts := strings.SplitN(ref, "/", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", refuse("the argument is <kb>/<skill>/<script>")
	}
	kb, skill, script = parts[0], parts[1], parts[2]
	if strings.IndexFunc(kb+skill, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }) >= 0 {
		return "", "", "", refuse("the KB or skill name holds a character a name cannot")
	}
	if !contract.ValidArtifactFilePath(script) {
		return "", "", "", refuse("the script path %s must be relative to the skill, canonical and without `..`", client.Escape(script))
	}
	for _, seg := range strings.Split(script, "/") {
		if strings.HasPrefix(seg, ".") {
			return "", "", "", refuse("the script path %s has a hidden segment", client.Escape(script))
		}
	}
	return kb, skill, script, nil
}

// findRunSkill picks the skill of kb itself: source exactly kb:<kb>, not the
// bundle, not a skill the client derived from an agent.
func findRunSkill(arts []contract.Artifact, kb, skill string) (contract.Artifact, bool) {
	for _, a := range arts {
		if _, derived := a.Origin(); derived {
			continue
		}
		if a.Kind == "skill" && a.Name == skill && a.Source == "kb:"+kb && !a.BuiltIn {
			return a, true
		}
	}
	return contract.Artifact{}, false
}

// checkRunFiles is provisioning.CheckArtifactFilePaths: this package imports
// contract only, so the two rules (a valid path, no two names that differ only
// in case) are restated here.
func checkRunFiles(files []contract.ArtifactFile) error {
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		if !contract.ValidArtifactFilePath(f.Path) {
			return fmt.Errorf("invalid file path %q", f.Path)
		}
		k := strings.ToLower(f.Path)
		if seen[k] {
			return fmt.Errorf("duplicate file path %q", f.Path)
		}
		seen[k] = true
	}
	return nil
}

// materialize writes every file, with its recorded mode, into a fresh 0700
// directory under the client's own directory, never under the caller's TMPDIR
// (a variable the caller controls). The walk to the parent starts at the client
// directory and refuses a link; the files are written with the new directory
// as the safewrite root. The returned cleanup removes it and is idempotent.
func materialize(clientDir string, files []contract.ArtifactFile) (string, func(), error) {
	if clientDir == "" {
		home, err := clientconfig.TargetDir()
		if err != nil {
			return "", nil, err
		}
		clientDir = home
	}
	parent := filepath.Join(clientDir, ".cartographer", "run")
	if err := safewrite.MkdirAllNoFollow(clientDir, parent, 0o700); err != nil {
		return "", nil, err
	}
	// MkdirTemp makes a new directory with an unguessable name, mode 0700: it
	// cannot be a link someone planted.
	dir, err := os.MkdirTemp(parent, "run-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := safewrite.MkdirAllNoFollow(dir, filepath.Dir(p), 0o700); err != nil {
			cleanup()
			return "", nil, err
		}
		perm := os.FileMode(0o600)
		if f.Executable {
			perm = 0o700
		}
		if err := safewrite.WriteFile(dir, p, f.Content, perm); err != nil {
			cleanup()
			return "", nil, err
		}
		if f.Executable {
			// perm is cut by the umask at creation: the exec bit is the point.
			if err := os.Chmod(p, perm); err != nil {
				cleanup()
				return "", nil, err
			}
		}
	}
	return dir, cleanup, nil
}
