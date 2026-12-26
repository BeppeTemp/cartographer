// Package kb — conflict registry and degraded-marker support (Step 3).
// State is persisted in <root>/.cartographer/conflicts.json, which is local-only
// (gitignored) so it never enters the versioned history.

package kb

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/okf"
)

const (
	cartographerSubdir = ".cartographer"
	conflictsFilename  = "conflicts.json"
)

// Conflict describes a rebase conflict detected on a specific concept.
type Conflict struct {
	ConceptID  string   `json:"concept_id"`
	Path       string   `json:"path"`       // git-relative file path (e.g. "data/shared/notes/c.md")
	LocalSHA   string   `json:"local_sha"`  // HEAD SHA before the failed rebase
	RemoteSHA  string   `json:"remote_sha"` // SHA of <remote>/<branch> after fetch
	Branch     string   `json:"branch"`
	Files      []string `json:"files"`       // all conflicting git paths in the same rebase
	DetectedAt string   `json:"detected_at"` // RFC3339 UTC
	// Kind is ConflictKindReserved for a reserved file the server could not
	// reconcile by itself (D311), or ConflictKindArtifact for any other
	// non-concept file (a skill, template, asset, settings file, D1563):
	// ConceptID then holds its git path. Empty for a concept.
	Kind string `json:"kind,omitempty"`

	// Step 4 — recorded resolution (empty until the agent calls git_conflict_resolve).
	ResolutionStrategy string `json:"resolution_strategy,omitempty"` // "ours" | "theirs" | "edit" | "union" (reserved log.md or index.md only)
	ResolutionBody     string `json:"resolution_body,omitempty"`     // full reconciled file content, used when strategy="edit"
	// ResolutionDropped: a recorded resolution was discarded because the
	// a version of the page changed; RecordResolution clears it.
	ResolutionDropped bool `json:"resolution_dropped,omitempty"`
}

// SettledConflict is a conflict DropSettledConflicts removed. NotApplied: it
// had a recorded resolution (or had lost one), which nothing applied.
type SettledConflict struct {
	ConceptID  string
	NotApplied bool
	// Unmerged: the page stopped conflicting while the rebase is still open,
	// so HEAD does not hold its remote side yet: the merge brings it.
	Unmerged bool
}

// SettledConflicts lists the settled conflicts whose page has not conflicted
// again.
func (k *KB) SettledConflicts() []SettledConflict {
	k.settledMu.Lock()
	defer k.settledMu.Unlock()
	return slices.Clone(k.settled)
}

// cartographerDirPath returns the path to the .cartographer directory inside the KB root.
func (k *KB) cartographerDirPath() string {
	return filepath.Join(k.Root, cartographerSubdir)
}

// conflictsFilePath returns the path of the conflicts.json file.
func (k *KB) conflictsFilePath() string {
	return filepath.Join(k.cartographerDirPath(), conflictsFilename)
}

// ensureCartographerDir creates the .cartographer directory and ensures it is
// excluded from git via .git/info/exclude (ensureInfoExclude, D62) — never a
// versioned .gitignore.
func (k *KB) ensureCartographerDir() error {
	if err := k.checkStatePath(""); err != nil {
		return fmt.Errorf("ensureCartographerDir: %w", err)
	}
	if err := os.MkdirAll(k.cartographerDirPath(), 0o755); err != nil {
		return fmt.Errorf("ensureCartographerDir: %w", err)
	}
	if err := k.checkStatePath(""); err != nil {
		return fmt.Errorf("ensureCartographerDir: %w", err)
	}
	return ensureInfoExclude(k.Root, ".cartographer/")
}

// loadConflicts reads the current conflict registry, keeping the entries that
// name a file of the KB. Returns nil, nil if not present.
func (k *KB) loadConflicts() ([]Conflict, error) {
	if err := k.checkStatePath(k.conflictsFilePath()); err != nil {
		return nil, fmt.Errorf("loadConflicts: %w", err)
	}
	data, err := os.ReadFile(k.conflictsFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("loadConflicts: %w", err)
	}
	var all []Conflict
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("loadConflicts: unmarshal: %w", err)
	}
	var conflicts []Conflict
	for _, c := range all {
		if !c.namesKBFile() {
			fmt.Fprintf(os.Stderr, "cartographer: conflict registry: entry %q (path %q) does not name a file of the KB, skipped\n", c.ConceptID, c.Path)
			continue
		}
		conflicts = append(conflicts, c)
	}
	return conflicts, nil
}

// saveConflicts persists the conflict registry atomically.
func (k *KB) saveConflicts(conflicts []Conflict) error {
	if err := k.ensureCartographerDir(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(conflicts, "", "  ")
	if err != nil {
		return fmt.Errorf("saveConflicts: marshal: %w", err)
	}
	if err := k.checkStatePath(k.conflictsFilePath()); err != nil {
		return fmt.Errorf("saveConflicts: %w", err)
	}
	return writeFileAtomic(k.conflictsFilePath(), data)
}

// RegisterConflict adds or updates the conflict entry for c.ConceptID.
// Idempotent: if an entry for the same ConceptID already exists it is replaced.
// A resolution recorded on it is carried over only while both versions of the
// page are those it was made against; otherwise it is dropped and flagged.
func (k *KB) RegisterConflict(c Conflict) error {
	if c.DetectedAt == "" {
		c.DetectedAt = time.Now().UTC().Format(time.RFC3339)
	}
	k.settledMu.Lock()
	k.settled = slices.DeleteFunc(k.settled, func(s SettledConflict) bool { return s.ConceptID == c.ConceptID })
	k.settledMu.Unlock()
	conflicts, err := k.loadConflicts()
	if err != nil {
		return err
	}
	for i, existing := range conflicts {
		if existing.ConceptID == c.ConceptID {
			// The incoming conflict (e.g. a re-detection during a later
			// SyncIn) carries no resolution of its own.
			if c.ResolutionStrategy == "" {
				switch {
				case existing.ResolutionStrategy == "":
					c.ResolutionDropped = existing.ResolutionDropped
				case k.sameSides(c.Path, existing, c.LocalSHA, c.RemoteSHA):
					c.ResolutionStrategy = existing.ResolutionStrategy
					c.ResolutionBody = existing.ResolutionBody
				default:
					c.ResolutionDropped = true
				}
			}
			conflicts[i] = c
			return k.saveConflicts(conflicts)
		}
	}
	conflicts = append(conflicts, c)
	return k.saveConflicts(conflicts)
}

// sameSides reports whether both versions of path are, at localSHA and
// remoteSHA, those the entry c holds: a version that cannot be read is not.
func (k *KB) sameSides(path string, c Conflict, localSHA, remoteSHA string) bool {
	if c.LocalSHA != localSHA && c.LocalSHA != "" {
		// remoteVersion with the sides swapped is the local file of path,
		// followed through the same renames.
		before, had, err := k.remoteVersion(path, c.RemoteSHA, c.LocalSHA)
		if err != nil {
			return false
		}
		after, has, err := k.remoteVersion(path, c.RemoteSHA, localSHA)
		if err != nil || had != has || before != after {
			return false
		}
	}
	if c.RemoteSHA == remoteSHA {
		return true
	}
	before, had, err := k.remoteVersion(path, localSHA, c.RemoteSHA)
	if err != nil {
		return false
	}
	after, has, err := k.remoteVersion(path, localSHA, remoteSHA)
	return err == nil && had == has && before == after
}

// remoteVersion is the file of path as the remote commit holds it. Where it
// holds none under that name, the file is followed through the rename either
// side made since their merge base: a page renamed here is still under its old
// name there.
func (k *KB) remoteVersion(path, localSHA, remoteSHA string) (string, bool, error) {
	content, exists, err := gitx.ShowFileIfExists(k.Root, remoteSHA, path)
	if err != nil || exists || localSHA == "" {
		return content, exists, err
	}
	base, err := gitx.MergeBase(k.Root, localSHA, remoteSHA)
	if err != nil {
		return "", false, err
	}
	renamed, err := gitx.Renames(k.Root, base, localSHA)
	if err != nil {
		return "", false, err
	}
	name := path
	for from, to := range renamed {
		if to == path {
			name = from
		}
	}
	content, exists, err = gitx.ShowFileIfExists(k.Root, remoteSHA, name)
	if err != nil || exists {
		return content, exists, err
	}
	if renamed, err = gitx.Renames(k.Root, base, remoteSHA); err != nil || renamed[name] == "" {
		return "", false, err
	}
	return gitx.ShowFileIfExists(k.Root, remoteSHA, renamed[name])
}

// bothSidesHave reports whether the path is a file at both commits.
func (k *KB) bothSidesHave(path, localSHA, remoteSHA string) bool {
	_, local, lerr := gitx.ShowFileIfExists(k.Root, localSHA, path)
	_, remote, rerr := gitx.ShowFileIfExists(k.Root, remoteSHA, path)
	return lerr == nil && rerr == nil && local && remote
}

// ConflictDeletedIn is "local" or "remote" when that side alone has deleted the
// file, so its strategy (ours, theirs) deletes it and the other keeps it; ""
// otherwise: neither side, both (no version is left to keep), a side that never
// had the file (InMergeBase), or a commit that cannot be read.
func (k *KB) ConflictDeletedIn(c Conflict) string {
	_, local, lerr := gitx.ShowFileIfExists(k.Root, c.LocalSHA, c.Path)
	_, remote, rerr := gitx.ShowFileIfExists(k.Root, c.RemoteSHA, c.Path)
	if lerr != nil || rerr != nil || local == remote {
		return ""
	}
	if had, err := k.InMergeBase(c); err != nil || !had {
		return ""
	}
	if remote {
		return "local"
	}
	return "remote"
}

// InMergeBase reports whether the merge base of the two sides of c has its path.
// Only then is its absence from one side a deletion: a file renamed on one side
// and edited on both is registered under the new path, which the other side
// never had.
func (k *KB) InMergeBase(c Conflict) (bool, error) {
	base, err := gitx.MergeBase(k.Root, c.LocalSHA, c.RemoteSHA)
	if err != nil {
		return false, err
	}
	_, had, err := gitx.ShowFileIfExists(k.Root, base, c.Path)
	return had, err
}

// errSideNeverHadFile is the refusal of the strategy of a side that lacks a file
// it did not delete.
var errSideNeverHadFile = errors.New("that side never had the file")

// errOnlyInMerge: neither side nor the merge base has the path, git moved the
// file there during the merge (into a folder the other side renamed). There is
// one version, in the index of the merge, and nothing was deleted.
var errOnlyInMerge = errors.New("the file is only in the merge")

// sideContent is resolvedContent for "ours" and "theirs": the version of c.Path
// at sha, the commit of the chosen side. When it has none the resolution is the
// deletion of the file, provided the merge base has it (that side deleted it);
// otherwise it fails, rather than lose a file nobody deleted.
func (k *KB) sideContent(c Conflict, sha string) (string, bool, error) {
	content, exists, err := gitx.ShowFileIfExists(k.Root, sha, c.Path)
	if err != nil || exists {
		return content, exists, err
	}
	had, err := k.InMergeBase(c)
	if err != nil || had {
		return "", false, err
	}
	other, side, way := c.RemoteSHA, "local", "theirs"
	if c.ResolutionStrategy == "theirs" {
		other, side, way = c.LocalSHA, "remote", "ours"
	}
	_, kept, err := gitx.ShowFileIfExists(k.Root, other, c.Path)
	if err != nil {
		return "", false, err
	}
	if !kept {
		return "", false, errOnlyInMerge
	}
	if c.Kind == "" {
		way += ", or edit with the full file in body"
	}
	return "", false, fmt.Errorf("%w: the %s version has no %s and did not delete it (it was renamed on the other side), "+
		"so %q cannot take it: resolve it with strategy %s", errSideNeverHadFile, side, c.Path, c.ResolutionStrategy, way)
}

// ListConflicts returns all open conflicts (never nil on success — may be empty slice).
func (k *KB) ListConflicts() ([]Conflict, error) {
	cs, err := k.loadConflicts()
	if cs == nil && err == nil {
		return []Conflict{}, nil
	}
	return cs, err
}

// ClearConflict removes the conflict entry for conceptID. No-op if not present.
func (k *KB) ClearConflict(conceptID string) error {
	conflicts, err := k.loadConflicts()
	if err != nil {
		return err
	}
	filtered := conflicts[:0]
	for _, c := range conflicts {
		if c.ConceptID != conceptID {
			filtered = append(filtered, c)
		}
	}
	return k.saveConflicts(filtered)
}

// DropSettledConflicts removes the entries that are over, with whatever
// resolution they hold, and returns their ids: HEAD contains their remote
// commit (a later sync rebased cleanly, or the histories were joined by hand),
// or the current <remote>/<branch> (the commit was force-pushed away). Such a
// resolution must not be applied: merging a commit HEAD holds answers "Already
// up to date", and writing the resolved text over HEAD would discard what the
// remote added since. What git cannot read settles nothing. With an empty
// registry it runs no git process. Callers hold the git lock.
func (k *KB) DropSettledConflicts() ([]string, error) {
	conflicts, err := k.loadConflicts()
	if err != nil || len(conflicts) == 0 {
		return nil, err
	}
	contained := func(rev string) bool {
		ok, err := gitx.IsAncestor(k.Root, rev, "HEAD")
		return ok && err == nil
	}
	var open []Conflict
	var settled []SettledConflict
	var ids, localSHAs []string
	stillOpen, settledPath := map[string]bool{}, map[string]bool{}
	for _, c := range conflicts {
		if c.RemoteSHA != "" && (contained(c.RemoteSHA) || c.Branch != "" && contained("refs/remotes/origin/"+c.Branch)) {
			ids = append(ids, c.ConceptID)
			localSHAs = append(localSHAs, c.LocalSHA)
			settledPath[c.Path] = true
			settled = append(settled, SettledConflict{ConceptID: c.ConceptID, NotApplied: c.ResolutionStrategy != "" || c.ResolutionDropped})
		} else {
			open = append(open, c)
			stillOpen[c.Path] = true
		}
	}
	if len(settled) == 0 {
		return nil, nil
	}
	// Before the registry is saved. The markers go by what is on disk, not by
	// the entries' ids: the sync may have moved a page (a rename, an
	// expansion), its uncommitted marker included. A path that existed before
	// the sync and is no settled entry's keeps its status: a person wrote it.
	brought := func(path string) bool {
		for _, sha := range localSHAs {
			if _, had, err := gitx.ShowFileIfExists(k.Root, sha, path); err != nil || had {
				return false
			}
		}
		return true
	}
	dirty, err := gitx.DirtyTracked(k.Root)
	if err != nil {
		return nil, err
	}
	for _, f := range dirty {
		id, ok := GitPathToConceptID(f)
		if !ok {
			id, ok = GitPathToExpandedConceptID(f)
		}
		if ok && !stillOpen[f] && (settledPath[f] || brought(f)) {
			k.dropDegradedMarker(id)
		}
	}
	if err := k.saveConflicts(open); err != nil {
		return nil, err
	}
	if len(open) == 0 {
		k.clearConflictStatus()
	}
	k.settledMu.Lock()
	k.settled = append(k.settled, settled...)
	k.settledMu.Unlock()
	fmt.Fprintf(os.Stderr, "cartographer: conflict(s) settled, HEAD holds the remote side: %s\n", strings.Join(ids, ", "))
	return ids, nil
}

// RefreshConflicts brings the entries a rebase that conflicted again did not
// name (git stops at the first commit that conflicts, and a page may have
// stopped conflicting) to its remote commit. An entry whose remote page changed,
// that both sides have and that a merge of the two no longer conflicts on leaves
// the registry: the final merge brings both sides. One a side lacks never
// leaves, or that merge could delete a page somebody chose to keep. None leaves when that merge cannot be
// computed or conflicts on a file no entry covers (a renamed page). Callers
// hold the git lock.
func (k *KB) RefreshConflicts(rce *gitx.RebaseConflictError) error {
	if rce.LocalSHA == "" || rce.RemoteSHA == "" {
		return nil
	}
	conflicts, err := k.loadConflicts()
	if err != nil {
		return err
	}
	var stale []Conflict
	covered := map[string]bool{}
	for _, f := range rce.Files {
		covered[f] = true
	}
	for _, c := range conflicts {
		if !covered[c.Path] && c.RemoteSHA != rce.RemoteSHA {
			stale = append(stale, c)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	for _, c := range conflicts {
		covered[c.Path] = true
	}
	files, merr := gitx.MergeConflicts(k.Root, rce.LocalSHA, rce.RemoteSHA)
	droppable := merr == nil
	if merr != nil {
		fmt.Fprintf(os.Stderr, "cartographer: conflict registry: %v\n", merr)
	}
	conflicted := map[string]bool{}
	for _, f := range files {
		conflicted[f] = true
		droppable = droppable && (covered[f] || IsReservedPath(f))
	}
	left := map[string]bool{}
	var settled []SettledConflict
	for _, c := range stale {
		if droppable && !conflicted[c.Path] && k.bothSidesHave(c.Path, rce.LocalSHA, rce.RemoteSHA) &&
			!k.sameSides(c.Path, c, rce.LocalSHA, rce.RemoteSHA) {
			left[c.ConceptID] = true
			settled = append(settled, SettledConflict{ConceptID: c.ConceptID, NotApplied: c.ResolutionStrategy != "" || c.ResolutionDropped, Unmerged: true})
			if c.Kind == "" {
				// An uncommitted marker would make git refuse the merge.
				k.dropDegradedMarker(c.ConceptID)
			}
			continue
		}
		c.LocalSHA, c.RemoteSHA, c.Branch = rce.LocalSHA, rce.RemoteSHA, rce.Branch
		// RegisterConflict keeps or drops the recorded resolution itself.
		c.ResolutionStrategy, c.ResolutionBody = "", ""
		if err := k.RegisterConflict(c); err != nil {
			return err
		}
	}
	if len(settled) == 0 {
		return nil
	}
	if conflicts, err = k.loadConflicts(); err != nil {
		return err
	}
	if err := k.saveConflicts(slices.DeleteFunc(conflicts, func(c Conflict) bool { return left[c.ConceptID] })); err != nil {
		return err
	}
	k.settledMu.Lock()
	k.settled = append(k.settled, settled...)
	k.settledMu.Unlock()
	return nil
}

// CanRegisterConflict reports whether a registry entry can express the conflict
// on file: a path of the KB that one side or their merge base holds. A path git
// made up for the merge (a file/directory conflict) is in none of them.
func (k *KB) CanRegisterConflict(file, localSHA, remoteSHA string) bool {
	if !isKBFilePath(file) {
		return false
	}
	base, _ := gitx.MergeBase(k.Root, localSHA, remoteSHA)
	for _, sha := range []string{localSHA, remoteSHA, base} {
		if sha == "" {
			continue
		}
		if _, exists, err := gitx.ShowFileIfExists(k.Root, sha, file); err == nil && exists {
			return true
		}
	}
	return false
}

// ErrUncoveredConflicts is FinalizeConflicts refusing to merge: the merge also
// conflicts on files no registry entry covers. Nothing was merged and the
// recorded resolutions stand.
type ErrUncoveredConflicts struct {
	Files                       []string
	LocalSHA, RemoteSHA, Branch string
}

func (e *ErrUncoveredConflicts) Error() string {
	return "the merge also conflicts on files not in the registry: " + strings.Join(e.Files, ", ")
}

// ErrEditedOutside is FinalizeConflicts refusing to merge: the merge would
// overwrite uncommitted changes of Files, made outside the server (empty when
// git's names cannot be read). Nothing was merged and the recorded resolutions
// stand.
type ErrEditedOutside struct{ Files []string }

func (e *ErrEditedOutside) Error() string {
	return "uncommitted edit(s) would be overwritten by the merge: " + strings.Join(e.Files, ", ")
}

// editsInTheWay reads from git's refusal to start a merge the paths it would
// not overwrite; refused is false when mergeErr is another failure. The names
// are git's own list, so renames and file/directory clashes are in it; they may
// be none when git words the list otherwise. gitx runs git with LC_ALL=C.
func editsInTheWay(mergeErr error) (files []string, refused bool) {
	listing := false
	for _, line := range strings.Split(mergeErr.Error(), "\n") {
		name, tabbed := strings.CutPrefix(line, "\t")
		switch {
		case listing && tabbed:
			files = append(files, strings.TrimSuffix(name, "\r"))
		case strings.Contains(line, "would be overwritten by merge"),
			strings.Contains(line, "would be removed by merge"),
			strings.Contains(line, "would lose untracked files in"):
			listing, refused = true, true
		default:
			listing = false
		}
	}
	return files, refused
}

// BeforeMergeCommit edits the tree of a resolution before it is committed.
// resolved are the conflicts being merged, kept the paths with uncommitted
// changes of their own, which it must leave alone; write replaces a tracked file
// and stages it.
type BeforeMergeCommit func(resolved []Conflict, kept []string, write func(rel, content string) error)

// conceptFile is the git path of the file that holds the page now, flat or
// expanded; "" when there is none. MarkDegraded writes there, whatever path the
// conflict entry names.
func (k *KB) conceptFile(id string) string {
	for _, name := range []string{id + ".md", id + "/index.md"} {
		abs := filepath.Join(k.DataRoot(), filepath.FromSlash(name))
		if _, err := os.Lstat(abs); err != nil {
			continue
		}
		if rel, err := filepath.Rel(k.Root, abs); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return ""
}

// markedFiles are the files a conflict's degraded marker or an edit of the
// conflicted file can be on: the entry's path and its page's file.
func (k *KB) markedFiles(c Conflict) []string {
	files := []string{c.Path}
	if f := k.conceptFile(c.ConceptID); c.Kind == "" && f != "" && f != c.Path {
		files = append(files, f)
	}
	return files
}

// DropDegradedMarkers takes the server's marker off every conflicted page, so
// that nothing uncommitted of its own stands in the way of a merge by hand.
func (k *KB) DropDegradedMarkers() error {
	conflicts, err := k.loadConflicts()
	for _, c := range conflicts {
		if c.Kind == "" {
			k.dropDegradedMarker(c.ConceptID)
		}
	}
	return err
}

// editedConflicts lists the conflicted files with an uncommitted change that
// is not the degraded marker alone.
func (k *KB) editedConflicts(conflicts []Conflict) []string {
	dirty, err := gitx.DirtyTracked(k.Root)
	if err != nil {
		return nil // the same read fails the finalization below
	}
	var edited []string
	for _, c := range conflicts {
		for _, f := range k.markedFiles(c) {
			if slices.Contains(dirty, f) && (c.Kind != "" || !k.onlyMarked(f)) {
				edited = append(edited, f)
			}
		}
	}
	return edited
}

// onlyMarked reports whether the page file differs from HEAD by the degraded
// status MarkDegraded set (with its rewrite of the frontmatter) and no more.
func (k *KB) onlyMarked(path string) bool {
	parse := func(text string) (*okf.Frontmatter, string, string) {
		raw, body, _ := okf.SplitFrontmatter(strings.ReplaceAll(text, "\r\n", "\n"))
		fm, err := okf.ParseFrontmatter(raw)
		if err != nil {
			return nil, "", ""
		}
		status, _ := fm.Get("status")
		fm.Delete("status")
		s, _ := status.(string)
		return fm, strings.TrimSpace(body), s
	}
	abs := filepath.Join(k.Root, filepath.FromSlash(path))
	if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	tree, err := os.ReadFile(abs)
	if err != nil {
		return false
	}
	committed, exists, err := gitx.ShowFileIfExists(k.Root, "HEAD", path)
	if err != nil || !exists {
		return false
	}
	now, nowBody, status := parse(string(tree))
	head, headBody, _ := parse(committed)
	return now != nil && head != nil && status == "degraded" && nowBody == headBody && now.Serialize() == head.Serialize()
}

// mergingFile records, while FinalizeConflicts has a merge open, what undoing
// it needs: the merge is the server's, not an operator's.
const mergingFile = "merging.json"

type openMerge struct {
	Remote string `json:"remote"`
	// Log is log.md's version in the index before the entry was staged on it,
	// nil while it was not; Tracked is whether the index had the file.
	Log     *string `json:"log,omitempty"`
	Tracked bool    `json:"log_tracked,omitempty"`
	// State is the merge as the server last left it (mergeState).
	State map[string]string `json:"state,omitempty"`
	// Entry is the staged log.md entry, written to the file after the commit.
	Entry string    `json:"entry,omitempty"`
	Time  time.Time `json:"time,omitzero"`
}

func (k *KB) saveMerging(m openMerge) error {
	if err := k.ensureCartographerDir(); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(k.cartographerDirPath(), mergingFile), data)
}

func (k *KB) clearMerging() {
	_ = os.Remove(filepath.Join(k.cartographerDirPath(), mergingFile))
}

// mergeState is what the merge in progress holds: per path that differs from
// HEAD, its index entries and the hash of its file.
func (k *KB) mergeState() (map[string]string, error) {
	// A restored or copied clone has stale file times.
	gitx.RefreshIndex(k.Root)
	var paths []string
	for _, list := range []func(string) ([]string, error){gitx.DirtyTracked, gitx.StagedPaths, gitx.UnmergedFiles} {
		p, err := list(k.Root)
		if err != nil {
			return nil, err
		}
		paths = append(paths, p...)
	}
	index, err := gitx.IndexEntries(k.Root)
	if err != nil {
		return nil, err
	}
	state := map[string]string{}
	for _, p := range paths {
		abs := filepath.Join(k.Root, filepath.FromSlash(p))
		var file []byte
		if fi, err := os.Lstat(abs); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(abs)
			file = []byte("link " + target)
		} else if err == nil {
			if file, err = os.ReadFile(abs); err != nil {
				return nil, err
			}
		}
		state[p] = fmt.Sprintf("%s %x", index[p], sha256.Sum256(file))
	}
	return state, nil
}

// saveMergeState records the merge as it is now. Best-effort: without a record
// an interrupted merge is left to the operator.
func (k *KB) saveMergeState(m *openMerge) {
	state, err := k.mergeState()
	if err == nil {
		m.State = state
		err = k.saveMerging(*m)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: record the merge: %v\n", err)
	}
}

// AbortInterruptedResolution settles what a resolution stopped by a killed
// server left. Before the commit, the merge is aborted, only while it is as the
// server left it: the registry and its resolutions stay, so it can be
// finished. A merge changed since is refused, naming the files. After the
// commit, the log entry it may not have written is added to log.md. Any other
// merge is left alone. Callers hold the git lock.
func (k *KB) AbortInterruptedResolution() error {
	data, err := os.ReadFile(filepath.Join(k.cartographerDirPath(), mergingFile))
	if err != nil {
		return nil
	}
	var m openMerge
	if err := json.Unmarshal(data, &m); err != nil {
		k.clearMerging()
		return nil
	}
	head, herr := gitx.ResolveCommit(k.Root, "MERGE_HEAD")
	switch {
	case herr == nil && head == m.Remote:
		now, err := k.mergeState()
		if err != nil {
			return fmt.Errorf("the merge of an interrupted conflict resolution cannot be read: %w", err)
		}
		unstaged, err := gitx.UnstagedPaths(k.Root)
		if err != nil {
			return fmt.Errorf("the merge of an interrupted conflict resolution cannot be read: %w", err)
		}
		// A file equal to its recorded index entry holds what the server staged
		// and was killed before recording.
		stagedOnly := func(p, v string) bool {
			index := func(s string) string { return s[:max(strings.LastIndexByte(s, ' '), 0)] }
			return m.State[p] != "" && index(m.State[p]) == index(v) && !slices.Contains(unstaged, p)
		}
		var changed []string
		for p, v := range now {
			if m.State[p] != v && !stagedOnly(p, v) {
				changed = append(changed, p)
			}
		}
		for p := range m.State {
			if _, ok := now[p]; !ok {
				changed = append(changed, p)
			}
		}
		if len(changed) > 0 {
			sort.Strings(changed)
			return fmt.Errorf("a conflict resolution was interrupted and its merge has changed since (%s): "+
				"the operator finishes it in the server's clone (`git commit`)", strings.Join(changed, ", "))
		}
		if m.Log != nil {
			k.unstageLogEntry(m)
			// The staged entry carried no file times.
			gitx.RefreshIndex(k.Root)
		}
		if err := k.restoreStaged(); err != nil {
			return fmt.Errorf("abort the interrupted resolution: %w", err)
		}
		if err := gitx.MergeAbort(k.Root); err != nil {
			return fmt.Errorf("abort the interrupted resolution: %w", err)
		}
		fmt.Fprintln(os.Stderr, "cartographer: aborted the merge of an interrupted conflict resolution")
	case herr != nil && m.Entry != "":
		k.replayLogEntry(m)
	}
	k.clearMerging()
	return nil
}

// restoreStaged writes from the index each file the merge staged and a kill
// left unwritten, which the abort refuses as "not uptodate". Only staged ones:
// an uncommitted edit outside the merge is never staged.
func (k *KB) restoreStaged() error {
	staged, err := gitx.StagedPaths(k.Root)
	if err != nil {
		return err
	}
	unstaged, err := gitx.UnstagedPaths(k.Root)
	if err != nil {
		return err
	}
	unmerged, err := gitx.UnmergedFiles(k.Root)
	if err != nil {
		return err
	}
	var stale []string
	for _, p := range unstaged {
		if slices.Contains(staged, p) && !slices.Contains(unmerged, p) {
			stale = append(stale, p)
		}
	}
	return gitx.CheckoutIndex(k.Root, stale...)
}

// replayLogEntry adds to log.md the entry a commit holds and the file lacks:
// left out, the next commit of the tree would take it off again.
func (k *KB) replayLogEntry(m openMerge) {
	block := prependLogEntry("", m.Entry, m.Time)
	has := func(s string) bool { return strings.Contains(strings.ReplaceAll(s, "\r\n", "\n"), block) }
	committed, exists, err := gitx.ShowFileIfExists(k.Root, "HEAD", k.logRel())
	if err != nil || !exists || !has(committed) {
		return
	}
	file, err := os.ReadFile(filepath.Join(k.Root, filepath.FromSlash(k.logRel())))
	if err == nil && !has(string(file)) {
		err = k.AppendLog(m.Entry, m.Time)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: replay the log entry: %v\n", err)
	}
}

func (k *KB) logRel() string {
	rel, err := filepath.Rel(k.Root, filepath.Join(k.DataRoot(), "log.md"))
	if err != nil {
		return "data/log.md"
	}
	return filepath.ToSlash(rel)
}

// unstageLogEntry gives log.md in the index its version from before the entry.
func (k *KB) unstageLogEntry(m openMerge) {
	var err error
	if m.Tracked {
		err = gitx.StageContent(k.Root, k.logRel(), *m.Log)
	} else {
		err = gitx.Untrack(k.Root, k.logRel())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: unstage the log entry: %v\n", err)
	}
}

// stageLogEntry adds the log.md entry to the index, so it is part of the merge
// commit of remote, on top of the version the index holds: the file is not
// touched until the commit is made, so an edit of it (tracked or not) stays the
// operator's and stays on disk. The returned function is called once: after the
// commit, to add the entry to the file, or before the abort, to take it off the
// index. Best-effort: a log that cannot be staged, or is a symlink, is left as
// it was.
func (k *KB) stageLogEntry(entry string, m *openMerge) func(committed bool) {
	nothing := func(bool) {}
	rel := k.logRel()
	warn := func(err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: FinalizeConflicts: log entry: %v\n", err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(k.Root, filepath.FromSlash(rel))); err == nil && !fi.Mode().IsRegular() {
		warn(fmt.Errorf("%s is not a regular file", rel))
		return nothing
	}
	// The merge's version of the file is the index's (ref ""), none when the
	// file is not tracked.
	log := new(string)
	tracked, err := gitx.TrackedPaths(k.Root, rel)
	if err == nil && !tracked[rel] {
		// An ignored log stays out of git.
		var ignored []string
		if ignored, err = gitx.IgnoredPaths(k.Root, []string{rel}); err == nil && len(ignored) > 0 {
			return nothing
		}
	}
	if m.Tracked = tracked[rel]; err == nil && m.Tracked {
		*log, err = gitx.ShowFile(k.Root, "", rel)
	}
	now := time.Now()
	if err == nil {
		m.Log, m.Entry, m.Time = log, entry, now
		err = k.saveMerging(*m)
	}
	if err == nil {
		err = gitx.StageContent(k.Root, rel, prependLogEntry(*log, entry, now))
	}
	if err != nil {
		warn(err)
		return nothing
	}
	return func(committed bool) {
		if committed {
			warn(k.AppendLog(entry, now))
			return
		}
		k.unstageLogEntry(*m)
	}
}

// dropDegradedMarker gives a page MarkDegraded marked the status it has in
// HEAD, leaving any other uncommitted edit of it. Best-effort, like
// MarkDegraded: a failure is logged.
func (k *KB) dropDegradedMarker(id string) {
	path := k.conceptFile(id)
	warn := func(err error) {
		fmt.Fprintf(os.Stderr, "cartographer: unmark degraded %q: %v\n", id, err)
	}
	data, err := k.ReadConcept(okf.ConceptID(id))
	if err != nil {
		return // the page is gone: no marker left
	}
	fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
	if err != nil {
		warn(err)
		return
	}
	if status, _ := fm.Get("status"); status != "degraded" {
		return
	}
	committed, exists, err := gitx.ShowFileIfExists(k.Root, "HEAD", path)
	if err != nil || !exists {
		return
	}
	raw, body, _ := okf.SplitFrontmatter(committed)
	head, err := okf.ParseFrontmatter(raw)
	if err != nil {
		warn(fmt.Errorf("HEAD: %w", err))
		return
	}
	status, had := head.Get("status")
	if status == "degraded" {
		return
	}
	// When the marker (with MarkDegraded's rewrite of the frontmatter) is the
	// only difference, HEAD's own bytes go back: writing the page would leave
	// it dirty and push it reformatted. Compared without status, whose quoting
	// the marker loses.
	bare, err := okf.ParseFrontmatter(data.FrontmatterRaw)
	if err != nil {
		warn(err)
		return
	}
	bare.Delete("status")
	head.Delete("status")
	if had {
		fm.Set("status", status)
	} else {
		fm.Delete("status")
	}
	if bare.Serialize() == head.Serialize() && body == data.Body {
		err = writeFileAtomic(filepath.Join(k.Root, filepath.FromSlash(path)), []byte(committed))
	} else {
		_, err = k.WriteConcept(okf.ConceptID(id), fm, data.Body, "")
	}
	if err != nil {
		warn(err)
	}
}

// MarkDegraded sets status: degraded on the given concept's frontmatter.
// Best-effort: if the concept does not exist or its frontmatter cannot be parsed,
// an error is returned and the caller decides whether to log and continue.
func (k *KB) MarkDegraded(conceptID string) error {
	data, err := k.ReadConcept(okf.ConceptID(conceptID))
	if err != nil {
		return fmt.Errorf("MarkDegraded: read %q: %w", conceptID, err)
	}
	fm, err := okf.ParseFrontmatter(data.FrontmatterRaw)
	if err != nil {
		return fmt.Errorf("MarkDegraded: parse frontmatter %q: %w", conceptID, err)
	}
	fm.Set("status", "degraded")
	if _, err := k.WriteConcept(okf.ConceptID(conceptID), fm, data.Body, ""); err != nil {
		return fmt.Errorf("MarkDegraded: write %q: %w", conceptID, err)
	}
	return nil
}

// RecordResolution stores the agent's chosen resolution for a registered conflict.
// strategy must be "ours", "theirs", or "edit"; for "edit", body is the full reconciled
// file content (frontmatter + body). Returns an error if no conflict is registered for
// conceptID. The git transaction is deferred to FinalizeConflicts.
func (k *KB) RecordResolution(conceptID, strategy, body string) error {
	if strategy == "edit" {
		if err := ValidateResolutionBody(body); err != nil {
			return err
		}
	}
	conflicts, err := k.loadConflicts()
	if err != nil {
		return err
	}
	for i := range conflicts {
		if conflicts[i].ConceptID == conceptID {
			// A side that never had the file is refused here, before it is
			// recorded; every other failure is the finalization's to report.
			if strategy == "ours" || strategy == "theirs" {
				c := conflicts[i]
				c.ResolutionStrategy = strategy
				if _, _, err := k.resolvedContent(c); errors.Is(err, errSideNeverHadFile) {
					return err
				}
			}
			conflicts[i].ResolutionStrategy = strategy
			conflicts[i].ResolutionBody = body
			conflicts[i].ResolutionDropped = false
			return k.saveConflicts(conflicts)
		}
	}
	return fmt.Errorf("RecordResolution: no open conflict for %q", conceptID)
}

// PendingConflictCount returns how many open conflicts still lack a recorded resolution.
func (k *KB) PendingConflictCount() (int, error) {
	conflicts, err := k.loadConflicts()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range conflicts {
		if c.ResolutionStrategy == "" {
			n++
		}
	}
	return n, nil
}

// resolvedContent computes the final file content for a conflict from its recorded
// resolution. "ours"/"theirs" are materialised by content from the local/remote SHA
// (git show), which sidesteps the inverted --ours/--theirs semantics of a live rebase.
// exists is false when the resolution is the deletion of the file (sideContent).
func (k *KB) resolvedContent(c Conflict) (content string, exists bool, err error) {
	switch c.ResolutionStrategy {
	case "ours":
		return k.sideContent(c, c.LocalSHA)
	case "theirs":
		return k.sideContent(c, c.RemoteSHA)
	case "union":
		content, err = k.unionContent(c.Path, c.LocalSHA, c.RemoteSHA)
		return content, true, err
	case "edit":
		if c.ResolutionBody == "" {
			return "", false, fmt.Errorf("resolvedContent: empty body for edit resolution of %q", c.ConceptID)
		}
		return k.withoutMarker(c), true, nil
	default:
		return "", false, fmt.Errorf("resolvedContent: unknown strategy %q for %q", c.ResolutionStrategy, c.ConceptID)
	}
}

// withoutMarker returns the edit body of c without the marker MarkDegraded
// wrote on the page: an agent that reads the file and sends it back sends
// "status: degraded" too. The page gets the status of the local version, else
// the remote's, else none. Both committed versions are read because a
// "degraded" either of them holds is the author's value, and the working copy,
// which carries the marker, cannot tell the two apart. Any other status is the
// agent's choice. The body is returned unchanged when the conflict is not on a
// page, its frontmatter does not parse or a commit cannot be read.
func (k *KB) withoutMarker(c Conflict) string {
	if c.IsPathConflict() {
		return c.ResolutionBody
	}
	raw, body, _ := okf.SplitFrontmatter(c.ResolutionBody)
	fm, err := okf.ParseFrontmatter(raw)
	if err != nil {
		return c.ResolutionBody
	}
	if status, _ := fm.Get("status"); status != "degraded" {
		return c.ResolutionBody
	}
	var status any
	// The local version, then the remote one: the other side and this one.
	for _, shas := range [][2]string{{c.RemoteSHA, c.LocalSHA}, {c.LocalSHA, c.RemoteSHA}} {
		// A side that renamed nothing holds a renamed page under its old
		// name. A version without the page, or with an unparseable
		// frontmatter, has no status to give.
		content, _, err := k.remoteVersion(c.Path, shas[0], shas[1])
		if err != nil {
			return c.ResolutionBody
		}
		head, _, _ := okf.SplitFrontmatter(content)
		committed, err := okf.ParseFrontmatter(head)
		if err != nil {
			continue
		}
		v, had := committed.Get("status")
		if v == "degraded" {
			return c.ResolutionBody
		}
		if had && status == nil {
			status = v
		}
	}
	if status == nil {
		fm.Delete("status")
	} else {
		fm.Set("status", status)
	}
	return "---\n" + fm.Serialize() + "\n---\n" + body
}

// stageResolved writes and stages the resolved version of file during the
// merge, or stages its deletion. The merge may already have removed the file
// and, with it, its folder. file is the path of a file of the KB, as an entry
// names it: each folder of it is a folder of the KB itself.
func (k *KB) stageResolved(file, content string, exists bool) error {
	if !isKBFilePath(file) {
		return fmt.Errorf("%w: %q does not name a file of the KB", okf.ErrInvalidPath, file)
	}
	if dir := path.Dir(file); dir != "." {
		if err := rejectSymlinkPath(k.Root, dir); err != nil {
			return err
		}
	}
	if !exists {
		return gitx.RemovePath(k.Root, file)
	}
	abs := filepath.Join(k.Root, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(abs, []byte(content)); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	return gitx.AddPath(k.Root, file)
}

// ErrResolutionDropped is FinalizeConflicts refusing to merge: a recorded
// resolution was made against another version of its page than the one the
// merge would bring in. It is dropped, so that conflict is pending again.
var ErrResolutionDropped = errors.New("recorded resolution dropped: a version of the page changed")

// dropStaleResolutions returns the newest remote commit of the registry, the one
// to merge. A resolution holds only while the page, at HEAD and at that commit,
// is what it was made against: otherwise it is dropped, the registry is saved on
// those commits and the error is ErrResolutionDropped.
func (k *KB) dropStaleResolutions(conflicts []Conflict) (string, error) {
	newest := conflicts[0].RemoteSHA
	for _, c := range conflicts {
		if c.RemoteSHA == "" {
			return "", fmt.Errorf("missing remote SHA")
		}
		if c.RemoteSHA == newest {
			continue
		}
		newer, err := gitx.IsAncestor(k.Root, newest, c.RemoteSHA)
		if err != nil {
			return "", err
		}
		if newer {
			newest = c.RemoteSHA
		}
	}
	head, err := gitx.HeadSHA(k.Root)
	if err != nil {
		return "", err
	}
	dropped := false
	for i, c := range conflicts {
		if !k.sameSides(c.Path, c, head, newest) {
			conflicts[i].ResolutionStrategy = ""
			conflicts[i].ResolutionBody = ""
			conflicts[i].ResolutionDropped = true
			dropped = true
		}
		conflicts[i].LocalSHA = head
		conflicts[i].RemoteSHA = newest
	}
	if !dropped {
		return newest, nil
	}
	if err := k.saveConflicts(conflicts); err != nil {
		return "", err
	}
	return "", ErrResolutionDropped
}

// FinalizeConflicts converges the diverged history in a single git merge: it merges the
// remote conflict SHA into the current branch, overwrites every conflicting file with the
// content chosen by its recorded resolution, commits the merge, pushes (best-effort,
// when the KB has a remote), and clears the registry and degraded markers.
//
// It must only be called when every open conflict has a recorded resolution (see
// PendingConflictCount). Returns the resolved concept IDs, or
// ErrResolutionDropped, having merged nothing. On any git failure the merge is
// aborted and the pre-merge working tree (including the degraded markers) is restored.
func (k *KB) FinalizeConflicts() ([]string, error) {
	ids, _, err := k.FinalizeConflictsKeeping()
	return ids, err
}

// FinalizeConflictsKeeping is FinalizeConflicts that also returns the tracked
// paths with uncommitted changes of their own (a hand edit, the residue of a
// failed write) that the resolution left in the tree: only the conflicted
// pages' degraded markers are stashed and dropped, and the merge commit holds
// only the resolution. When the merge would overwrite such a change, git
// refuses it and the call fails with ErrEditedOutside, the markers restored.
func (k *KB) FinalizeConflictsKeeping(before ...BeforeMergeCommit) (ids, kept []string, err error) {
	conflicts, err2 := k.loadConflicts()
	err = err2
	if err != nil {
		return nil, nil, err
	}
	if len(conflicts) == 0 {
		return nil, nil, nil
	}
	for _, c := range conflicts {
		if c.ResolutionStrategy == "" {
			return nil, nil, fmt.Errorf("FinalizeConflicts: conflict on %q has no recorded resolution", c.ConceptID)
		}
	}
	// Only the server's own marker is set aside below: any other uncommitted
	// change of a conflicted file would be lost with it.
	if edited := k.editedConflicts(conflicts); len(edited) > 0 {
		return nil, nil, fmt.Errorf("FinalizeConflicts: uncommitted edit(s) on conflicted file(s) would be lost: %s; "+
			"nothing was resolved, the operator commits or discards them in the clone, then call git_conflict_resolve again", strings.Join(edited, ", "))
	}
	headBefore, _ := gitx.HeadSHA(k.Root)
	remoteSHA, err := k.dropStaleResolutions(conflicts)
	if err != nil {
		return nil, nil, fmt.Errorf("FinalizeConflicts: %w", err)
	}
	if err := k.guardLeftovers(); err != nil {
		return nil, nil, fmt.Errorf("FinalizeConflicts: %w", err)
	}

	// The degraded markers are uncommitted and would block the merge: stash
	// them away, and only them (never popped on success — the resolution
	// supersedes them). Any other change of the tree is not the registry's to
	// discard: it stays where it is and is named to the caller.
	isMarker := make(map[string]bool, len(conflicts))
	for _, c := range conflicts {
		for _, f := range k.markedFiles(c) {
			isMarker[f] = true
		}
	}
	// markerPaths are the conflicted paths git tracks with a change: a degraded
	// marker is a tracked edit. A pathspec git does not know (an untracked or
	// never-added path) makes "git stash push" fail, and has no marker to save.
	var markerPaths []string
	if dirty, derr := gitx.DirtyTracked(k.Root); derr == nil {
		for _, f := range dirty {
			if isMarker[f] {
				markerPaths = append(markerPaths, f)
			} else {
				kept = append(kept, f)
			}
		}
	}
	// A change already staged outside the markers would be folded into the
	// merge commit (the commit takes the index as it is): refuse, naming it.
	staged, serr := gitx.StagedPaths(k.Root)
	if serr != nil {
		return nil, nil, fmt.Errorf("FinalizeConflicts: cannot read the index: %w", serr)
	}
	var foreignStaged []string
	for _, f := range staged {
		if !isMarker[f] {
			foreignStaged = append(foreignStaged, f)
		}
	}
	if len(foreignStaged) > 0 {
		return nil, nil, fmt.Errorf("FinalizeConflicts: staged change(s) outside the conflicted pages would join the resolution commit: %s; nothing was resolved, the operator unstages or commits them first", strings.Join(foreignStaged, ", "))
	}
	// stash is the entry made for the markers, "" when none was (a path with
	// no tracked change saves nothing): only that entry is ever dropped or
	// popped, never whatever is on top of the stash.
	stash := ""
	if len(markerPaths) > 0 {
		sha, err := gitx.StashPushPaths(k.Root, markerPaths, ServerGitEnv()...)
		if err != nil {
			return nil, nil, fmt.Errorf("FinalizeConflicts: stash: %w", err)
		}
		stash = sha
	}
	restore := func() {
		if stash != "" {
			_ = gitx.StashPopSha(k.Root, stash)
		}
	}

	merging := &openMerge{Remote: remoteSHA}
	if err := k.saveMerging(*merging); err != nil {
		restore()
		return nil, nil, fmt.Errorf("FinalizeConflicts: %w", err)
	}
	// Whatever ends this call, the merge is then committed or aborted.
	defer k.clearMerging()
	if _, err := gitx.MergeNoCommitNoFFEnv(k.Root, remoteSHA, ServerGitEnv()...); err != nil {
		restore()
		if files, refused := editsInTheWay(err); refused {
			return nil, nil, &ErrEditedOutside{Files: files}
		}
		return nil, nil, fmt.Errorf("FinalizeConflicts: merge: %w", err)
	}
	k.saveMergeState(merging)

	uncovered := func(files []string) error {
		_ = gitx.MergeAbort(k.Root)
		restore()
		return &ErrUncoveredConflicts{Files: files, LocalSHA: conflicts[0].LocalSHA, RemoteSHA: remoteSHA, Branch: conflicts[0].Branch}
	}
	// Before anything is staged: a file/directory conflict would fail the
	// staging with an error that names no way out.
	if unmerged, uerr := gitx.UnmergedFiles(k.Root); uerr == nil {
		var missing []string
		for _, f := range unmerged {
			if !IsReservedPath(f) && !slices.ContainsFunc(conflicts, func(c Conflict) bool { return c.Path == f }) {
				missing = append(missing, f)
			}
		}
		if len(missing) > 0 {
			return nil, nil, uncovered(missing)
		}
	}

	// Overwrite each conflicting file with its resolved content and stage it.
	resolvedPaths := make(map[string]bool, len(conflicts))
	for _, c := range conflicts {
		content, exists, err := k.resolvedContent(c)
		if errors.Is(err, errOnlyInMerge) {
			content, exists, err = gitx.ShowUnmerged(k.Root, c.Path)
			if err == nil && !exists {
				// git has no such path left to decide (the other side of
				// the merge moved it on): the merge's own result stands.
				resolvedPaths[c.Path] = true
				continue
			}
		}
		if err == nil {
			err = k.stageResolved(c.Path, content, exists)
		}
		if err != nil {
			_ = gitx.MergeAbort(k.Root)
			restore()
			return nil, nil, fmt.Errorf("FinalizeConflicts: %w", err)
		}
		resolvedPaths[c.Path] = true
	}

	// Refuse to finalize if the merge left conflicting files the registry does not cover.
	if unmerged, uerr := gitx.UnmergedFiles(k.Root); uerr == nil {
		var foreign []string
		for _, f := range unmerged {
			if resolvedPaths[f] {
				continue
			}
			// A reserved file that conflicted alongside a concept was left
			// out of the registry (D311): it takes its automatic resolution
			// here, with the concepts the agent resolved.
			if IsReservedPath(f) {
				content, rerr := k.reservedResolution(f, conflicts[0].LocalSHA, remoteSHA)
				if rerr != nil {
					// The remote has no such file: the server deletes no
					// reserved file that nobody chose to delete, the local one
					// stays. Any other failure (a file git cannot merge) stands,
					// or the remote change would be overwritten in silence.
					if _, exists, err := gitx.ShowFileIfExists(k.Root, remoteSHA, f); err == nil && !exists {
						content, rerr = gitx.ShowFile(k.Root, conflicts[0].LocalSHA, f)
					}
				}
				if rerr == nil {
					rerr = k.stageResolved(f, content, true)
				}
				if rerr == nil {
					continue
				}
			}
			foreign = append(foreign, f)
		}
		if len(foreign) > 0 {
			return nil, nil, uncovered(foreign)
		}
	}

	ids = make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		ids = append(ids, c.ConceptID)
	}
	// The index first: a kill in between leaves a merge that can still be
	// aborted, a written and unstaged file does not.
	write := func(rel, content string) error {
		abs := filepath.Join(k.Root, filepath.FromSlash(rel))
		if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		if err := gitx.StageContent(k.Root, rel, content); err != nil {
			return err
		}
		k.saveMergeState(merging)
		return writeFileAtomic(abs, []byte(content))
	}
	k.saveMergeState(merging)
	for _, edit := range before {
		edit(conflicts, kept, write)
	}

	msg := "resolve git conflict: " + strings.Join(ids, ", ")
	logDone := k.stageLogEntry("git_conflict_resolve: "+strings.Join(ids, ", "), merging)
	k.saveMergeState(merging)
	if err := gitx.CommitStaged(k.Root, msg, "", "", k.GitCommandEnv()...); err != nil && !errors.Is(err, gitx.ErrNothingToCommit) {
		logDone(false)
		_ = gitx.MergeAbort(k.Root)
		restore()
		return nil, nil, fmt.Errorf("FinalizeConflicts: commit: %w", err)
	}
	logDone(true)

	if len(kept) > 0 {
		fmt.Fprintf(os.Stderr, "cartographer: FinalizeConflicts: left uncommitted in the tree: %s\n", strings.Join(kept, ", "))
	}
	// Resolution committed: discard the stashed degraded markers.
	if stash != "" {
		if derr := gitx.StashDropSha(k.Root, stash); derr != nil {
			fmt.Fprintf(os.Stderr, "cartographer: FinalizeConflicts: stash entry %s of the degraded markers was not dropped: %v\n", stash, derr)
		}
	}

	// Push the converged history (best-effort). A failure here leaves the resolution
	// committed locally; the next write or RetryPush re-attempts the push.
	if perr := k.SyncOut(); perr != nil {
		fmt.Fprintf(os.Stderr, "cartographer: FinalizeConflicts push: %v\n", perr)
	}

	// Clear the registry.
	for _, c := range conflicts {
		_ = k.ClearConflict(c.ConceptID)
	}
	// Last, so that what OnSyncIn wakes finds no open conflict.
	k.afterPull(headBefore)
	return ids, kept, nil
}

// GitPathToConceptID converts a git-relative file path to a ConceptID.
// Only paths of the form "data/<...>.md" are converted; all others return ("", false).
// Reserved files (index.md, log.md, _map.md, _archive.md) are excluded — note
// this means an expanded concept's "index.md" (D77 WP2) is not reported here;
// callers that need it add GitPathToExpandedConceptID (conceptIDFromGitPath in
// mcpserver). The Atlas births feed deliberately stays on this narrower
// mapping: the growth replay of the 3D view breaks when an expanded concept
// gains a birth (e2e/graph3d.spec.ts).
func GitPathToConceptID(path string) (string, bool) {
	// Normalize to forward slashes regardless of OS.
	path = filepath.ToSlash(path)
	const prefix = "data/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	if !strings.HasSuffix(path, ".md") {
		return "", false
	}
	id := strings.TrimPrefix(path, prefix)
	id = strings.TrimSuffix(id, ".md")
	if id == "" {
		return "", false
	}
	// Exclude reserved filenames at any depth.
	if IsReservedFile(filepath.Base(id + ".md")) {
		return "", false
	}
	return id, true
}

// ValidateResolutionBody is the gate of the "edit" strategy (#1277): the file
// the agent supplies is checked the way concept_write checks a page before
// anything is committed. It needs a parseable frontmatter block with a type,
// a body that round-trips, no NUL byte, and none of the three git conflict
// markers (lines starting "<<<<<<< " or ">>>>>>> ", or the line "=======").
func ValidateResolutionBody(content string) error {
	if strings.ContainsRune(content, 0) {
		return fmt.Errorf("%w: the body contains a NUL byte", okf.ErrInvalidConcept)
	}
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "<<<<<<< ") || line == "=======" || strings.HasPrefix(line, ">>>>>>> ") {
			return fmt.Errorf("%w: the body still contains git conflict markers (%q): resolve them and send the reconciled file",
				okf.ErrInvalidConcept, strings.TrimSpace(line))
		}
	}
	raw, _, ok := okf.SplitFrontmatter(content)
	if !ok {
		return fmt.Errorf("%w: the body has no frontmatter block: send the full file (frontmatter and body)", okf.ErrInvalidConcept)
	}
	fm, err := okf.ParseFrontmatter(raw)
	if err != nil {
		return fmt.Errorf("%w: unparseable frontmatter: %v", okf.ErrInvalidConcept, err)
	}
	if fm.Type() == "" {
		return fmt.Errorf("%w: type field is required", okf.ErrInvalidConcept)
	}
	if err := okf.VerifyRoundTrip(fm.Serialize()); err != nil {
		return fmt.Errorf("%w: %v", okf.ErrInvalidConcept, err)
	}
	return nil
}
