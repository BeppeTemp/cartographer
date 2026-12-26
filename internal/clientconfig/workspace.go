package clientconfig

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/procattr"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

// workspace.go (D193) — the workspace↔KB↔provider binding.
//
// D169's per-provider binding is static: it does not depend on the directory a
// session is running in. That closed the originating incident for a provider
// dedicated to one perimeter, and could not close it for a provider used in
// two: one global catalogue, two perimeters, and a skill belonging to one of
// them offered in the other.
//
// A workspace binding is a *projection*, not an authorization boundary (D169):
// a process running as the same user can read any file on the machine. What it
// prevents is accidental exposure and activation. Do not promise more.

// ProjectionScope selects where a provider's KB artifacts are materialized.
const (
	// ScopeProvider is the historical behaviour: one global catalogue under the
	// user's home, shared by every session of that provider.
	ScopeProvider = "provider"
	// ScopeWorkspace materializes each workspace's KBs into that workspace's
	// own project-local directories, and materializes nothing KB-sourced
	// globally.
	ScopeWorkspace = "workspace"
)

// WorkspaceBinding binds one directory to the KBs a provider may receive while
// working in it.
//
// Path is canonical and absolute: it is resolved once, at bind time, and
// persisted. Remote is the normalized git remote of the repository at that path
// when there is one, recorded as a **guard** against moves and accidental
// reuse — never as a selector, because one remote has many clones and
// worktrees and choosing between them by remote would pick the wrong one.
//
// KBs is explicit and may be empty: "this workspace receives no KB artifacts"
// is a declaration, distinct from "this workspace is not bound", which is the
// absence of the entry. Neither ever means "every KB" — that is what
// fail-closed means here (decision 8).
type WorkspaceBinding struct {
	Path   string   `yaml:"path"`
	Remote string   `yaml:"remote,omitempty"`
	KBs    []string `yaml:"kbs"`

	// Worktrees opts the binding in to the repository's linked git worktrees
	// (`workspace bind --worktrees`): they receive the same projection as Path.
	// Off when absent, and turned off by a rebind without the flag.
	Worktrees bool `yaml:"worktrees,omitempty"`

	// NoLineage turns the lineage off for this binding: it receives only the
	// KBs it names. Exclude names KBs that are never brought by lineage; it
	// removes nothing the binding names itself. Both are the person's choice on
	// this machine, never the KB's, and a rebind that does not repeat them
	// turns them off.
	NoLineage bool     `yaml:"no_lineage,omitempty"`
	Exclude   []string `yaml:"exclude,omitempty"`

	// Subtree opts the binding in to the contained KBs (`contains`) below its
	// own KBs, read-only: no artifacts, no instructions, never pulled. The
	// descendants are stored by sync and applied at read time (SubtreeKBs).
	// Off when absent, and turned off by a rebind without the flag.
	Subtree bool `yaml:"subtree,omitempty"`

	// Isolated gives the folder its own KBs and nothing else: no lineage, no
	// subtree, no trade or transversal KB, no projected ancestor skill, and a
	// session that names no KB outside its set (the bridge asks the server for
	// isolation and serves no tool without its confirmation). It excludes
	// NoLineage, Exclude and Subtree, which it already implies. Off when
	// absent, and turned off by a rebind without the flag.
	Isolated bool `yaml:"isolated,omitempty"`

	// Instructions: absent means tracked, as before; read InstructionsMode.
	Instructions string `yaml:"instructions,omitempty"`

	// Conflict is never stored: effectiveWorkspaces sets it on the one binding
	// it makes of two on a folder whose options differ (CheckConflict).
	Conflict bool `yaml:"-"`

	// Derived and Sources are never stored here: a binding with Derived set
	// comes from the paths.yaml of the KBs named in Sources (D1019), not from
	// the user's `workspaces:` table.
	Derived bool     `yaml:"-"`
	Sources []string `yaml:"-"`

	// Lineage is never stored here either: it is set on the bindings that
	// effectiveWorkspaces returns, and maps each KB brought by lineage to the
	// own KBs of the binding it came from. KBs is then the effective set.
	Lineage map[string][]string `yaml:"-"`

	// LineageAllow is, on a derived binding, the lineage KBs the operator
	// accepted with it (derived_consent.go); only those come along.
	LineageAllow []string `yaml:"-"`

	// SubtreeKBs is never stored here: it is set on the bindings that
	// effectiveWorkspaces returns, when Subtree is on, to the stored descendants
	// of the own KBs that the binding does not already carry. It is never part
	// of KBs, so no projection, pull set or instruction region sees it; only the
	// bridge (read-only) and the displays read it.
	SubtreeKBs []string `yaml:"-"`
}

// FollowsLineage says whether the folder gets the KBs its own KBs depend on:
// not with no_lineage, and never for an isolated binding. Every reader of the
// folder's expected lineage (the overlay, status, doctor) asks it, so they
// agree with what sync binds.
func (w WorkspaceBinding) FollowsLineage() bool {
	return !w.NoLineage && !w.Isolated
}

// OwnKBs is the KBs the binding names itself: KBs without the ones brought by
// lineage. A printed `workspace bind` command uses it, never KBs, because a
// rebind that wrote the effective set would turn lineage KBs into hand-bound
// ones.
func (w WorkspaceBinding) OwnKBs() []string {
	out := make([]string, 0, len(w.KBs))
	for _, k := range w.KBs {
		if _, ok := w.Lineage[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// ValidKBName reports whether name follows the rule a KB name written into the
// configuration follows (what sync applies to the names a server sends).
func ValidKBName(name string) bool { return validKBName(name) }

// validKBName is the rule a KB name written into the configuration follows:
// non-empty, trimmed, no control character, and a "/" only as <server>/<kb>.
func validKBName(name string) bool {
	if name == "" || name != strings.TrimSpace(name) {
		return false
	}
	if _, _, ok := SplitQualified(name); !ok && strings.Contains(name, "/") {
		return false
	}
	return !strings.ContainsFunc(name, unicode.IsControl)
}

// gitRemoteFn is indirected for tests: a bind must work in a temp dir with no
// git at all, and a test must be able to fake a remote without a real clone.
var gitRemoteFn = gitRemoteOrigin

// dirReadErrFn is indirected for tests. It reports why a directory that exists
// cannot be listed (a permission refusal, macOS TCC over SSH): git then prints
// nothing, and "" must not read as "another remote" (#2105). A missing
// directory is not an error here: callers have their own word for it.
var dirReadErrFn = dirReadErr

func dirReadErr(dir string) error {
	wait := dirProbeTimeout
	if dirProbeStalled.Load() {
		wait = dirProbeStalledWait
	}
	type result struct{ err error }
	done := make(chan result, 1)
	go func() {
		f, err := openDirFn(dir)
		if err == nil {
			_, err = f.Readdirnames(1)
			// The close is here, not in the caller: an open that answers
			// after the caller gave up must not leak its descriptor.
			_ = f.Close()
		}
		done <- result{err}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var err error
	select {
	case r := <-done:
		err = r.err
	case <-timer.C:
		dirProbeStalled.Store(true)
		return &dirProbeTimeoutError{wait: wait}
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func init() {
	// Search roots get the probe of the workspace directories (#2883): only a
	// timeout is reported, the other errors keep repoindex's own wording.
	repoindex.DirProbe = func(dir string) error {
		var t *dirProbeTimeoutError
		if err := dirReadErrFn(dir); errors.As(err, &t) {
			return err
		}
		return nil
	}
}

// dirProbeTimeoutError is a probe that got no answer. Its message already
// carries its own hint, which the callers then do not repeat.
type dirProbeTimeoutError struct{ wait time.Duration }

func (e *dirProbeTimeoutError) Error() string {
	return timeoutMessage(runtime.GOOS, e.wait)
}

// withAccessHint appends the hint to a probe error that does not carry it.
func withAccessHint(err error) string {
	var t *dirProbeTimeoutError
	if errors.As(err, &t) {
		return err.Error()
	}
	return fmt.Sprintf("%v — %s", err, GrantAccessHint)
}

func remoteCheckDetail(err error) string {
	var t *dirProbeTimeoutError
	if errors.As(err, &t) {
		return fmt.Sprintf("%v — its git remote cannot be checked", err)
	}
	return fmt.Sprintf("%v — its git remote cannot be checked; %s", err, GrantAccessHint)
}

// openDirFn is indirected for tests: a fake that blocks stands for the open(2)
// that a macOS consent prompt nobody answers holds for good (#2866).
var openDirFn = func(dir string) (interface {
	Readdirnames(int) ([]string, error)
	Close() error
}, error) {
	return os.Open(dir)
}

// dirProbeTimeout bounds one probe: sync holds the client lock while it runs,
// so a read that never answers must not hold it for good (#2866). Tests shrink it.
var dirProbeTimeout = 10 * time.Second

// dirProbeStalledWait is the wait of every probe after one has timed out in this
// process: the process is blocked on a consent prompt, and N declared clones
// must not cost N times dirProbeTimeout. A short wait, not none, so a clone
// that answers at once is still read.
var dirProbeStalledWait = 500 * time.Millisecond

// dirProbeStalled is set by the first probe that timed out.
var dirProbeStalled atomic.Bool

// gitRemoteOrigin returns the normalized `origin` URL of the repository
// containing dir as configured (`remote.origin.url`, before git's
// `url.<base>.insteadOf` rewriting), or "" when dir is not in a git repository
// (which is a legal workspace: a plain directory binds fine, it simply carries
// no guard). The raw value is what a KB declares and what a user typed: a
// global insteadOf rule must not make the declared repository look foreign.
func gitRemoteOrigin(dir string) string {
	return gitRemoteQuery(dir, "config", "--get", "remote.origin.url")
}

// gitRemoteRewrittenFn is the origin after insteadOf rewriting, indirected for
// tests. Bindings stored before gitRemoteOrigin read the raw value hold this
// form, so CheckWorkspaceRemote accepts it too.
var gitRemoteRewrittenFn = func(dir string) string {
	return gitRemoteQuery(dir, "remote", "get-url", "origin")
}

func gitRemoteQuery(dir string, args ...string) string {
	cmd := procattr.Hide(exec.Command("git", append([]string{"-C", dir}, args...)...))
	cmd.Env = gitx.Env() // -C names the repository: a hook's GIT_DIR must not
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return NormalizeRemote(string(out))
}

// NormalizeRemote reduces a git remote URL to a comparable form: trimmed,
// lowercased, without a trailing ".git" or "/", and with the scp-like SSH
// syntax rewritten to a path. It exists so `git@host:owner/repo.git` and
// `https://host/owner/repo` compare equal — the same repository reached two
// ways must not read as a moved workspace.
func NormalizeRemote(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
		if at := strings.Index(s, "@"); at >= 0 && at < strings.Index(s+"/", "/") {
			s = s[at+1:]
		}
	} else if at := strings.Index(s, "@"); at >= 0 {
		// scp-like: user@host:owner/repo.git
		s = strings.Replace(s[at+1:], ":", "/", 1)
	}
	// Trailing "/" first, then ".git": a URL copied from a browser can carry
	// both ("…/repo.git/"), and trimming in the other order leaves the ".git".
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.TrimRight(s, "/")
}

// CanonicalWorkspacePath resolves dir to the absolute, symlink-free path that
// is persisted and compared. Resolving once at bind time is what makes the
// later comparison a string comparison rather than a filesystem walk.
func CanonicalWorkspacePath(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("clientconfig: empty workspace path")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("clientconfig: resolve workspace path %q: %w", dir, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// The path must exist to be bound: binding a directory that is not
		// there records a guard nothing can ever check.
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("workspace folder %q does not exist: create it, or pass the path of an existing folder", dir)
		}
		return "", fmt.Errorf("clientconfig: workspace path %q: %w", dir, err)
	}
	return resolved, nil
}

// WorkspaceScope reports the projection scope configured for provider.
// The zero value is ScopeProvider, so every existing configuration keeps the
// global catalogue it has: a new scope must never switch under anyone
// (decision: migration is explicit).
func (c *Config) WorkspaceScope(provider string) string {
	if c.Scopes == nil {
		return ScopeProvider
	}
	if s, ok := c.Scopes[provider]; ok && s == ScopeWorkspace {
		return ScopeWorkspace
	}
	return ScopeProvider
}

// UnboundDefault is the unbound_access key that applies to every provider.
const UnboundDefault = "default"

// UnboundAccess reports the access mode of a folder under no workspace
// binding for provider (#1356): mode is "read" or "write", origin is "default"
// when nothing sets it, "providers.<provider>.unbound_access" or
// "defaults.unbound_access" otherwise (an explicit read included). A
// <provider> entry beats "default", which beats the built-in read; any value other than "write" is read, so an invalid one never opens
// write access.
func (c *Config) UnboundAccess(provider string) (mode, origin string) {
	for _, k := range []string{provider, UnboundDefault} {
		if v, ok := c.UnboundModes[k]; ok {
			origin = "providers." + provider + ".unbound_access"
			if k == UnboundDefault {
				origin = "defaults.unbound_access"
			}
			if v == "write" {
				return "write", origin
			}
			return "read", origin
		}
	}
	return "read", "default"
}

// SetWorkspaceScope records provider's projection scope. Setting it to
// ScopeProvider removes the entry, so the file does not accumulate keys that
// restate the default.
func (c *Config) SetWorkspaceScope(provider, scope string) error {
	switch scope {
	case ScopeProvider:
		delete(c.Scopes, provider)
		return nil
	case ScopeWorkspace:
		if c.Scopes == nil {
			c.Scopes = map[string]string{}
		}
		c.Scopes[provider] = ScopeWorkspace
		return nil
	default:
		return fmt.Errorf("clientconfig: unknown projection scope %q (want %q or %q)", scope, ScopeProvider, ScopeWorkspace)
	}
}

// WorkspaceBindings returns provider's workspace bindings, as a copy: the
// explicit ones and, for a provider in workspace scope, the ones its KBs derive
// from the repositories they declare (D1019), an explicit binding replacing the
// derived one on the same path.
func (c *Config) WorkspaceBindings(provider string) []WorkspaceBinding {
	effective := c.effectiveWorkspaces(provider)
	out := make([]WorkspaceBinding, 0, len(effective))
	for _, w := range effective {
		// Empty, never nil: an opt-out folder reports "kbs": [], not null.
		w.KBs = append([]string{}, w.KBs...)
		out = append(out, w)
	}
	return out
}

// BindWorkspace binds dir to kbs for provider, replacing any existing binding
// for the same canonical path. kbs may be empty — an explicit "no KB artifacts
// here" — but never nil-means-all.
//
// The git remote is recorded when dir is in a repository. It is a guard: a
// later sync that finds a different remote at the same path refuses rather than
// projecting one perimeter's artifacts into another's checkout.
func (c *Config) BindWorkspace(provider, dir string, kbs []string) error {
	return c.BindWorkspaceWith(provider, dir, kbs, BindOptions{})
}

// BindOptions are the optional properties of a workspace binding. The binding
// is replaced whole, so an option left at its zero value is turned off.
type BindOptions struct {
	// Worktrees records the opt-in to the repository's linked worktrees.
	Worktrees bool
	// NoLineage and Exclude are the lineage opt-outs (see WorkspaceBinding).
	NoLineage bool
	Exclude   []string
	// Subtree records the opt-in to the descendants of the own KBs.
	Subtree bool
	// Isolated records the isolated binding (see WorkspaceBinding); it cannot
	// be combined with the three options above.
	Isolated bool
	// Instructions is stored as given ("" leaves the key out).
	Instructions string
}

// The `workspace bind --instructions` values: never into a tracked file, into
// the standard project file, no block.
const (
	InstructionsLocal   = "local"
	InstructionsTracked = "tracked"
	InstructionsNone    = "none"
)

// ValidateInstructions refuses a value that is not one of the three.
func ValidateInstructions(mode string) error {
	switch mode {
	case InstructionsLocal, InstructionsTracked, InstructionsNone:
		return nil
	}
	return fmt.Errorf("invalid instructions mode %q: it is %s, %s or %s", mode, InstructionsLocal, InstructionsTracked, InstructionsNone)
}

// InstructionsMode is the effective mode. An unknown value (a hand edit) reads
// as local, which never edits a tracked file.
func (w WorkspaceBinding) InstructionsMode() string {
	switch {
	case w.Derived:
		return InstructionsLocal
	case w.Instructions == "":
		return InstructionsTracked
	case ValidateInstructions(w.Instructions) != nil:
		return InstructionsLocal
	}
	return w.Instructions
}

// StoredWorkspace is provider's stored binding of dir: the one typed as its
// canonical path, else one whose path cleans to it (/x/ for /x).
func (c *Config) StoredWorkspace(provider, dir string) (WorkspaceBinding, bool) {
	path, err := CanonicalWorkspacePath(dir)
	if err != nil {
		return WorkspaceBinding{}, false
	}
	found, ok := WorkspaceBinding{}, false
	for _, w := range c.Workspaces[provider] {
		if w.Path == path {
			return w, true
		}
		if !ok && filepath.Clean(w.Path) == path {
			found, ok = w, true
		}
	}
	return found, ok
}

// BindWorkspaceWith is BindWorkspace with the binding's options.
func (c *Config) BindWorkspaceWith(provider, dir string, kbs []string, opts BindOptions) error {
	if provider == "" || provider != strings.TrimSpace(provider) {
		return fmt.Errorf("clientconfig: invalid provider name %q", provider)
	}
	path, err := CanonicalWorkspacePath(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("clientconfig: workspace %q is not a directory", dir)
	}
	for _, kb := range kbs {
		if !validKBName(kb) {
			return fmt.Errorf("clientconfig: invalid KB name %q", kb)
		}
	}
	if opts.Isolated && (opts.NoLineage || opts.Subtree || len(opts.Exclude) > 0) {
		return fmt.Errorf("clientconfig: an isolated binding takes no no_lineage, exclude or subtree: it already serves its own KBs only")
	}
	if opts.Instructions != "" {
		if err := ValidateInstructions(opts.Instructions); err != nil {
			return fmt.Errorf("clientconfig: %w", err)
		}
	}
	var exclude []string
	for _, kb := range opts.Exclude {
		if !validKBName(kb) {
			return fmt.Errorf("clientconfig: invalid KB name %q in exclude", kb)
		}
		if containsString(kbs, kb) {
			return fmt.Errorf("clientconfig: KB %q is both bound and excluded: drop it from one of the two", kb)
		}
		if !containsString(exclude, kb) {
			exclude = append(exclude, kb)
		}
	}
	for _, kb := range kbs {
		delete(c.BoundAt, kb) // as Bind
	}
	if c.Workspaces == nil {
		c.Workspaces = map[string][]WorkspaceBinding{}
	}
	binding := WorkspaceBinding{
		Path:   path,
		Remote: gitRemoteFn(path),
		KBs:    append([]string{}, kbs...),

		Worktrees: opts.Worktrees,
		NoLineage: opts.NoLineage,
		Exclude:   exclude,
		Subtree:   opts.Subtree,
		Isolated:  opts.Isolated,

		Instructions: opts.Instructions,
	}
	// Every entry that cleans to the folder is replaced, /x/ typed by hand too.
	same := func(w WorkspaceBinding) bool { return filepath.Clean(w.Path) == path }
	list := c.Workspaces[provider]
	if i := slices.IndexFunc(list, same); i >= 0 {
		list[i] = binding
		c.Workspaces[provider] = append(list[:i+1], slices.DeleteFunc(list[i+1:], same)...)
		return nil
	}
	c.Workspaces[provider] = append(list, binding)
	return nil
}

// UnbindWorkspace removes provider's binding for dir. Unbinding a path that is
// not bound is a silent no-op, matching Unbind. The path is canonicalized when
// it still exists and compared verbatim when it does not, so a workspace whose
// directory was deleted can still be removed from the config.
func (c *Config) UnbindWorkspace(provider, dir string) error {
	if provider == "" {
		return fmt.Errorf("clientconfig: invalid provider name %q", provider)
	}
	path, err := CanonicalWorkspacePath(dir)
	if err != nil {
		abs, absErr := filepath.Abs(dir)
		if absErr != nil {
			return err
		}
		path = abs
	}
	path = filepath.Clean(path)
	list := c.Workspaces[provider]
	kept := make([]WorkspaceBinding, 0, len(list))
	for _, w := range list {
		if filepath.Clean(w.Path) != path {
			kept = append(kept, w)
		}
	}
	if len(kept) == 0 {
		delete(c.Workspaces, provider)
		return nil
	}
	c.Workspaces[provider] = kept
	return nil
}

// WorkspaceLookupError distinguishes the ways a bound workspace can fail to
// resolve. Each is an error, never a fallback to "every KB": falling back is
// how a perimeter's artifacts end up in another's checkout.
type WorkspaceLookupError struct {
	Path   string
	Reason string
	Detail string
}

func (e *WorkspaceLookupError) Error() string {
	return fmt.Sprintf("workspace %s: %s (%s)", e.Path, e.Reason, e.Detail)
}

// ResolveWorkspace returns provider's binding for the workspace containing dir.
//
// The match is the **longest** bound path that is dir or a parent of it, so a
// repository bound inside another bound directory wins over the outer one. A
// dir under no bound path returns ok=false with no error: that is an unbound
// workspace, which is fail-closed for KB artifacts and receives only the
// transversal bundle — a legal state, not a failure.
//
// A bound path that no longer exists, or whose git remote no longer matches the
// one recorded at bind time, returns an error. Both mean the binding describes
// something that is not there any more, and continuing would project a
// perimeter's artifacts into a checkout nobody bound.
func (c *Config) ResolveWorkspace(provider, dir string) (WorkspaceBinding, bool, error) {
	list := c.effectiveWorkspaces(provider)
	if len(list) == 0 {
		return WorkspaceBinding{}, false, nil
	}
	target, err := CanonicalWorkspacePath(dir)
	if err != nil {
		return WorkspaceBinding{}, false, err
	}

	best, bestLen := -1, 0
	for i, w := range list {
		root := ""
		switch {
		case pathWithin(target, w.Path):
			root = w.Path
		case w.Worktrees && !w.Derived:
			root = linkedWorktreeRoot(w.Path, target)
		}
		if root == "" {
			continue
		}
		if best < 0 || len(root) > bestLen {
			best, bestLen = i, len(root)
		}
	}
	if best < 0 {
		return WorkspaceBinding{}, false, nil
	}
	w := list[best]

	if err := CheckConflict(w); err != nil {
		return WorkspaceBinding{}, false, err
	}
	if info, err := os.Stat(w.Path); err != nil || !info.IsDir() {
		return WorkspaceBinding{}, false, &WorkspaceLookupError{
			Path: w.Path, Reason: "bound directory is gone",
			Detail: "rebind it with `cartographer workspace bind`, or remove the binding with `workspace unbind`",
		}
	}
	if err := CheckWorkspaceRemote(w); err != nil {
		return WorkspaceBinding{}, false, err
	}
	w.KBs = append([]string(nil), w.KBs...)
	return w, true, nil
}

// LinkedWorktrees lists a bound folder's linked git worktrees: the expansion of
// a `--worktrees` binding, shared by the sync projection, `workspace status`
// and the resolution below. A variable so tests can replace it.
var LinkedWorktrees = gitx.LinkedWorktrees

// linkedWorktreeRoot returns the linked worktree of the `--worktrees` binding
// at bound that contains target (canonical), or "". A listing that fails
// matches nothing: the directory then resolves as unbound, never as bound.
func linkedWorktreeRoot(bound, target string) string {
	wts, err := LinkedWorktrees(bound)
	if err != nil {
		return ""
	}
	for _, wt := range wts {
		if c, err := CanonicalWorkspacePath(wt); err == nil {
			wt = c
		}
		if pathWithin(target, wt) {
			return wt
		}
	}
	return ""
}

// GrantAccessHint is what an operator does about a bound directory the process
// may not list (#2105).
//
// Only macOS has a privacy prompt and the Files and Folders / Full Disk Access
// settings; elsewhere a refusal is a plain permission (#2874).
var GrantAccessHint = accessHint(runtime.GOOS)

func accessHint(goos string) string {
	if goos == "darwin" {
		return "grant the process access to it (macOS: Files and Folders, or Full Disk Access) and retry"
	}
	return "check the directory's permissions and retry"
}

// timeoutMessage says a probe got no answer, and what to do, for goos.
func timeoutMessage(goos string, wait time.Duration) string {
	if goos == "darwin" {
		return fmt.Sprintf("no answer after %s (a macOS privacy prompt may be waiting): %s", wait, accessHint(goos))
	}
	return fmt.Sprintf("no answer after %s (the directory did not answer; an unreachable network or removable mount?): check that it is reachable and retry", wait)
}

// WorkspaceUnreadable says why the directory of a binding that exists cannot be
// listed, with the hint, or "" when it can (#2135). sync skips such a workspace
// rather than fail every provider over it.
func WorkspaceUnreadable(path string) string {
	if err := dirReadErrFn(path); err != nil {
		return "bound directory cannot be read: " + withAccessHint(err)
	}
	return ""
}

// CheckConflict reports a folder bound twice with different options: nothing is
// read from or written to it until one of the two is gone.
func CheckConflict(w WorkspaceBinding) error {
	if !w.Conflict {
		return nil
	}
	return &WorkspaceLookupError{
		Path: w.Path, Reason: "bound twice with different options",
		Detail: "keep one of the two bindings under `workspaces:` in " + FileName,
	}
}

// CheckWorkspaceRemote reports an error when the repository now at w.Path is
// not the one the binding recorded: the git remote guard of BindWorkspace,
// shared by ResolveWorkspace and the sync path so that no write reaches a
// directory that is a checkout of another repository. A binding with no
// recorded remote (not a repository when bound) has nothing to compare.
func CheckWorkspaceRemote(w WorkspaceBinding) error {
	if w.Remote == "" {
		return nil
	}
	if err := dirReadErrFn(w.Path); err != nil {
		return &WorkspaceLookupError{
			Path: w.Path, Reason: "bound directory cannot be read",
			Detail: remoteCheckDetail(err),
		}
	}
	// The configured origin, or its insteadOf-rewritten form: a binding stored
	// under a rewrite rule (before the raw read) must not read as moved.
	if got := gitRemoteFn(w.Path); got != w.Remote && gitRemoteRewrittenFn(w.Path) != w.Remote {
		return &WorkspaceLookupError{
			Path: w.Path, Reason: "git remote changed since it was bound",
			Detail: fmt.Sprintf("bound to %s, found %q — rebind deliberately rather than projecting another perimeter's artifacts here", gitx.RedactRemoteURL(w.Remote), gitx.RedactRemoteURL(got)),
		}
	}
	return nil
}

// pathWithin reports whether target is root or a descendant of it. It compares
// canonical paths textually, which is what makes the check cheap enough to run
// on every sync.
func pathWithin(target, root string) bool {
	if target == root {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// RoutedBinding is an explicit KB binding as it goes into ?kbs=: sorted,
// deduplicated and, when the server's KB list is known, restricted to what the
// server mounts. Shared by the MCP entries `sync` writes and by the stdio
// bridge (D737), so the two can never disagree about a set.
func RoutedBinding(mounted, bound []string) []string {
	live := map[string]bool{}
	for _, n := range mounted {
		live[n] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range bound {
		if seen[n] || (len(live) > 0 && !live[n]) {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// UsesBridge reports whether provider's global MCP entry is the local stdio
// bridge (D737) rather than the HTTP URL: the server has the routed endpoint
// the bridge proxies to and either the provider has at least one workspace
// binding (explicit or derived, D1019) or an active plugin provides tools
// (D1757). The single rule both the entry
// writer and the Atlas report apply.
//
// A provider with an access profile (clients.<provider>.access, D1184) never
// gets the bridge, which does not carry the profile and would run read-write in
// a bound folder: it keeps its HTTP entry (see ProfileIgnoresWorkspaces).
func (c *Config) UsesBridge(provider, routedPath string) bool {
	return routedPath != "" && c.Clients[provider].Access == "" && (len(c.effectiveWorkspaces(provider)) > 0 || c.PluginProvidesTools())
}

// PluginOnlyBridge reports whether provider is served by the bridge only for
// plugin tools: UsesBridge is true and the provider has no workspace binding.
// It describes the entry sync writes now; the session scope is decided by
// BridgeIsHTTPEquivalent, not by this, so it survives a plugin change that the
// entry has not caught up with.
func (c *Config) PluginOnlyBridge(provider, routedPath string) bool {
	return c.UsesBridge(provider, routedPath) && len(c.effectiveWorkspaces(provider)) == 0
}

// BridgeIsHTTPEquivalent reports whether a bridge session of provider should
// get the scope its HTTP entry would give: no effective workspace binding and
// no access profile. The bridge can then only be running for plugin tools, or
// as a stale entry that the next sync rewrites (after plugin disable/remove or
// an unbind); either way it must grant nothing less or more than the HTTP entry.
//
// A workspace-scope provider is never equivalent: its bindings may all be
// derived from a KB's paths.yaml, and a lost, foreign or outdated derived file
// loads as an empty state (LoadDerived), which would read as "no binding" and
// open the whole KB set read-write in the very folder it was bound to. It keeps
// the read-only unbound default instead.
func (c *Config) BridgeIsHTTPEquivalent(provider string) bool {
	return c.Clients[provider].Access == "" && c.WorkspaceScope(provider) != ScopeWorkspace && len(c.effectiveWorkspaces(provider)) == 0
}

// ProfileIgnoresWorkspaces reports whether provider has workspace bindings
// (explicit or derived) that its access profile makes inert (D1184).
func (c *Config) ProfileIgnoresWorkspaces(provider, routedPath string) bool {
	return routedPath != "" && c.Clients[provider].Access != "" && len(c.effectiveWorkspaces(provider)) > 0
}
