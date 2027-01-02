package kb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/repoindex"
	"gopkg.in/yaml.v3"
)

// Relation is one KB a KB depends on, as its settings.yaml `depends_on` says it:
// Name is the mount name of the target on the server, Remote the target's git
// remote in the normalized host/owner/name form, the guard that tells the KB
// meant from another one mounted under the same name. The JSON tags are the wire
// shape of the relation view (the same type, in the contract, is a copy).
type Relation struct {
	Name   string `json:"name"`
	Remote string `json:"remote"`
}

// relationsKey is the settings.yaml key that carries the relations.
const relationsKey = "depends_on"

// containsKey is the settings.yaml key a parent KB lists the KBs it groups in.
// It has the item shape and the validation of depends_on, and it is a grouping
// only: nothing is fetched, bound or inherited because of it, so it must never
// enter the binding path (sync_pull's relations, the closure of
// ResolveRelations).
const containsKey = "contains"

// mountNameRe is the rule for a KB mount name. config.ValidateKBName is the
// original; this package cannot import config, and a config test pins the two
// together (TestValidMountNameMatchesConfig).
var mountNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidMountName reports whether s can be a KB mount name.
func ValidMountName(s string) bool { return mountNameRe.MatchString(s) }

// NormalizeDeclaredRemote turns a remote as a KB file declares it into the
// normalized key repoindex compares by (host/owner/name): either that canonical
// form or any clone URL. paths.yaml and depends_on share it, so one repository
// has one key in the whole codebase.
func NormalizeDeclaredRemote(raw string) (string, error) {
	declared := raw
	// A file:// URL is a clone URL, but it names no host, and the key a
	// relation or a paths.yaml repository is compared by starts with one: say
	// so, instead of the "not a git remote" below (#2462).
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "file://") {
		return "", fmt.Errorf("remote %q is a file:// URL, which is not accepted: a remote key needs a host (host/owner/name or an ssh, https or git:// clone URL)", gitx.RedactRemoteURL(declared))
	}
	// The canonical form the registry documents — host/owner/name — has
	// neither a scheme nor the scp-like colon NormalizeRemote needs.
	if !strings.Contains(raw, "://") && !strings.Contains(raw, ":") {
		raw = "https://" + raw
	}
	norm, err := repoindex.NormalizeRemote(raw)
	// The declared text can carry credentials and reaches a settings finding.
	if err != nil {
		return "", fmt.Errorf("remote %q is not a git remote (expected host/owner/name or a clone URL)", gitx.RedactRemoteURL(declared))
	}
	if strings.Count(string(norm), "/") < 2 {
		return "", fmt.Errorf("remote %q is a git remote whose path needs an owner and a name (host/owner/name)", gitx.RedactRemoteURL(declared))
	}
	return string(norm), nil
}

// parseRelations checks the value of `depends_on` (or `contains`, key says
// which) item by item, so one typo does not drop every item: the well-formed
// items are returned, each bad one is a SettingsMalformed keyed <key>[<i>]. ok
// is false when the value is not a list at all (the key is then left out whole,
// with one finding).
func parseRelations(key string, v *yaml.Node) (rels []Relation, bad []SettingsMalformed, ok bool) {
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		return nil, nil, true // `<key>:` with no value declares none
	}
	if v.Kind != yaml.SequenceNode {
		return nil, []SettingsMalformed{{Key: key, Reason: "must be a list of {name, remote} items"}}, false
	}
	seen := map[string]bool{}
	for i, item := range v.Content {
		itemKey := fmt.Sprintf("%s[%d]", key, i)
		r, reason := parseRelationItem(item)
		if reason == "" && seen[r.Name] {
			reason = fmt.Sprintf("%q declared twice", r.Name)
		}
		if reason != "" {
			bad = append(bad, SettingsMalformed{Key: itemKey, Reason: reason + "; the item is ignored"})
			continue
		}
		seen[r.Name] = true
		rels = append(rels, r)
	}
	return rels, bad, true
}

func parseRelationItem(item *yaml.Node) (Relation, string) {
	if item.Kind != yaml.MappingNode {
		return Relation{}, "must be a mapping with name and remote"
	}
	var name, remote string
	var hasName, hasRemote bool
	for i := 0; i+1 < len(item.Content); i += 2 {
		f, val := item.Content[i].Value, item.Content[i+1]
		if f != "name" && f != "remote" {
			return Relation{}, fmt.Sprintf("unknown field %q", f)
		}
		if val.Kind != yaml.ScalarNode || val.Tag != "!!str" {
			return Relation{}, fmt.Sprintf("field %q must be a string", f)
		}
		switch {
		case f == "name" && !hasName:
			name, hasName = strings.TrimSpace(val.Value), true
		case f == "remote" && !hasRemote:
			remote, hasRemote = strings.TrimSpace(val.Value), true
		default:
			return Relation{}, fmt.Sprintf("field %q declared twice", f)
		}
	}
	if !hasName || !hasRemote {
		return Relation{}, "needs both name and remote"
	}
	if !ValidMountName(name) {
		return Relation{}, fmt.Sprintf("name %q is not a KB name (letters, digits, '-' and '_')", name)
	}
	norm, err := NormalizeDeclaredRemote(remote)
	if err != nil {
		return Relation{}, err.Error()
	}
	return Relation{Name: name, Remote: norm}, ""
}

// Relations returns the relations the working copy's settings.yaml declares
// (well-formed items only). It is for display (SettingsInfo); consumers read
// KB.Relations, which looks at the default branch only.
func (s Settings) Relations() []Relation { return append([]Relation(nil), s.relations...) }

// Contained is Relations for `contains`: the working copy's well-formed items,
// for display; KB.Contains is the reader consumers use.
func (s Settings) Contained() []Relation { return append([]Relation(nil), s.contained...) }

// ContainedAsWritten returns, index-aligned with Contained, the remote of each
// item as the file writes it: a Relation keeps only host/owner/name, which has
// lost the protocol, the user and the port. The text can carry a credential.
func (s Settings) ContainedAsWritten() []string { return append([]string(nil), s.containedAt...) }

// writtenRemotes pairs each of rels with the remote of the item of v it was
// parsed from.
func writtenRemotes(v *yaml.Node, rels []Relation) []string {
	var out []string
	for _, item := range v.Content {
		r, reason := parseRelationItem(item)
		if reason != "" || len(out) >= len(rels) || r != rels[len(out)] {
			continue
		}
		for i := 0; i+1 < len(item.Content); i += 2 {
			if item.Content[i].Value == "remote" {
				out = append(out, strings.TrimSpace(item.Content[i+1].Value))
			}
		}
	}
	return out
}

// RelationsAt reads `depends_on` as committed on ref. Like `branch` (D903), the
// working copy is not read, so a working branch cannot widen a binding. An
// absent file or key is none; a git failure is an error, never "none"; a file
// that does not parse, or a malformed item, yields the well-formed items (the
// finding is reported by settings_findings).
func (k *KB) RelationsAt(ref string) ([]Relation, error) {
	r, err := k.relationsReadAt(ref)
	return r.rels, err
}

// ContainsAt is RelationsAt for `contains`: the items committed on ref, from the
// same read, with the same errors.
func (k *KB) ContainsAt(ref string) ([]Relation, error) {
	r, err := k.relationsReadAt(ref)
	return r.contained, err
}

// relationsRead is what one read of settings.yaml on a ref yields: the items of
// depends_on and of contains, and the findings of the items it left out of
// either, worded as settings_findings prints them.
type relationsRead struct {
	rels, contained []Relation
	findings        []string
	descent         Descent // `descent`, Full when settings.yaml says nothing
}

// relationsReadAt reads depends_on and contains in one git read; the findings
// come from the same read as the items, not from the working copy (#2465).
func (k *KB) relationsReadAt(ref string) (relationsRead, error) {
	relationsGitReads.Add(1)
	text, exists, err := gitx.ShowFileIfExists(k.Root, ref, SettingsFile)
	if err != nil {
		// The raw git output can carry absolute server paths: it goes to the log only.
		fmt.Fprintf(os.Stderr, "cartographer: read %s on %s: %v\n", SettingsFile, ref, err)
		return relationsRead{}, fmt.Errorf("could not read %s on %s: %s", SettingsFile, ref, gitFailure(err))
	}
	if !exists {
		return relationsRead{descent: DescentFull}, nil
	}
	s, bad, perr := ParseSettings([]byte(text))
	if perr != nil {
		return relationsRead{descent: DescentFull}, nil
	}
	var findings []string
	for _, m := range bad {
		if f := m.String(); isRelationsFinding(f) {
			findings = append(findings, f)
		}
	}
	return relationsRead{rels: s.Relations(), contained: s.Contained(), findings: findings, descent: s.Descent()}, nil
}

// isRelationsFinding reports whether a settings finding is about depends_on or
// contains: SettingsMalformed.String starts it with the key, bare or indexed.
// Both keys are read from the default branch and only for display and grouping:
// contains must never enter the binding path.
func isRelationsFinding(f string) bool {
	for _, key := range []string{relationsKey, containsKey} {
		if strings.HasPrefix(f, key+":") || strings.HasPrefix(f, key+"[") {
			return true
		}
	}
	return false
}

// SettingsFindings is SettingsInfo().Findings for kb_status, with the findings
// of depends_on and contains taken from the read Relations memoizes (the
// remote's default branch) in place of the working copy's: a malformed item committed there is
// reported as soon as the relations see the commit, without a restart (#2465).
// While that read fails (before the first sync, git not answering) the working
// copy's depends_on findings are kept.
func (k *KB) SettingsFindings() []string {
	wc := k.SettingsInfo().Findings
	r, err := k.relationsMemoized()
	if err != nil {
		return wc
	}
	var out []string
	for _, f := range wc {
		if !isRelationsFinding(f) {
			out = append(out, f)
		}
	}
	return append(out, r.findings...)
}

// relationsMaxAge is how long Relations and NormalizedOrigin answer from memory
// without a git call: a change of depends_on on the default branch, or of the
// origin, is seen within it. A variable so tests can set it.
var relationsMaxAge = 3 * time.Second

// relationsGitReads counts the git reads of Relations, RelationsAt and
// NormalizedOrigin (tests only: it is how they assert the memo holds).
var relationsGitReads atomic.Int64

// SetRelationsMaxAge sets relationsMaxAge, for the tests of other packages that
// need it expired, and returns what puts it back.
func SetRelationsMaxAge(d time.Duration) (restore func()) {
	old := relationsMaxAge
	relationsMaxAge = d
	return func() { relationsMaxAge = old }
}

// RelationsGitReads is relationsGitReads for the tests of other packages.
func RelationsGitReads() int64 { return relationsGitReads.Load() }

// relationsMemo is the memory of Relations and NormalizedOrigin of one KB.
type relationsMemo struct {
	mu sync.Mutex
	// relations
	ref       string        // ref the memo was read on
	sha       string        // its commit
	read      relationsRead // depends_on, contains and the findings of the same read
	have      bool
	checkedAt time.Time // last time ref/sha were confirmed
	// origin
	origin     string
	originOK   bool
	originHave bool
	originAt   time.Time
}

// relationsSnapFailures is how many consecutive failed reads of a KB make it
// read as unknown again: one transient failure keeps the last good answer.
// Failures are counted in time, not in attempts: one is counted only when the
// last counted one is at least relationsMaxAge old, so concurrent readers
// meeting one git error make one failure, and a persistent one (the default
// branch unknown, a broken repository) still leaves the KB out in time.
const relationsSnapFailures = 2

// countFailure says whether a failure now is a new one, and records it if so.
func countFailure(last *time.Time) bool {
	now := time.Now()
	if !last.IsZero() && now.Sub(*last) < relationsMaxAge {
		return false
	}
	*last = now
	return true
}

// relationsSnap is the last answer of git about a KB, kept apart from relMemo
// (whose mutex is held across a git read) so that PeekRelations never waits.
// readAt and originAt are the time of the last attempt, successful or not.
type relationsSnap struct {
	mu           sync.Mutex
	read         relationsRead
	readAt       time.Time
	haveRead     bool
	readFails    int
	readFailAt   time.Time // the last failure that was counted
	origin       string
	originOK     bool
	originAt     time.Time
	haveOrigin   bool
	originFails  int
	originFailAt time.Time
	warmed       bool // a read was ever attempted: a writer then refreshes it
	refreshing   atomic.Bool
	wg           sync.WaitGroup
}

func (k *KB) snapRead(r relationsRead, ok bool) {
	s := &k.relSnap
	s.mu.Lock()
	s.warmed, s.readAt = true, time.Now()
	if ok {
		s.read, s.haveRead, s.readFails, s.readFailAt = r.copy(), true, 0, time.Time{}
	} else if countFailure(&s.readFailAt) {
		if s.readFails++; s.readFails >= relationsSnapFailures {
			s.haveRead = false
		}
	}
	s.mu.Unlock()
}

func (k *KB) snapOrigin(origin string, originOK, ok bool) {
	s := &k.relSnap
	s.mu.Lock()
	s.warmed, s.originAt = true, time.Now()
	if ok {
		s.origin, s.originOK, s.haveOrigin, s.originFails, s.originFailAt = origin, originOK, true, 0, time.Time{}
	} else if countFailure(&s.originFailAt) {
		if s.originFails++; s.originFails >= relationsSnapFailures {
			s.haveOrigin = false
		}
	}
	s.mu.Unlock()
}

// RelationsPeek is what PeekRelations returns.
type RelationsPeek struct {
	Relations []Relation
	Descent   Descent
	Origin    string
	OriginOK  bool
}

// PeekRelations answers from memory only: the last known settings.yaml and
// origin of the KB, whatever their age. It starts no git read and waits for
// none. It answers false only for a KB never read since it was mounted, or one
// whose last relationsSnapFailures reads all failed. When the answer is older
// than relationsMaxAge a refresh starts off the caller's path (one at a time
// per KB), so a later call finds it new; a writer refreshes it itself
// (relationsChanged).
func (k *KB) PeekRelations() (RelationsPeek, bool) {
	s := &k.relSnap
	s.mu.Lock()
	now := time.Now()
	have := s.haveRead && s.haveOrigin
	stale := !have || now.Sub(s.readAt) >= relationsMaxAge || now.Sub(s.originAt) >= relationsMaxAge
	var out RelationsPeek
	if have {
		r := s.read.copy()
		out = RelationsPeek{Relations: r.rels, Descent: r.descent, Origin: s.origin, OriginOK: s.originOK}
	}
	s.mu.Unlock()
	if stale {
		k.RefreshRelationsAsync()
	}
	return out, have
}

// RefreshRelationsAsync re-reads settings.yaml and the origin in the
// background, at most one refresh per KB at a time; it is also how a KB is
// warmed when it is mounted.
func (k *KB) RefreshRelationsAsync() {
	if !k.relSnap.refreshing.CompareAndSwap(false, true) {
		return
	}
	k.relSnap.wg.Add(1)
	go func() {
		defer k.relSnap.wg.Done()
		defer k.relSnap.refreshing.Store(false)
		k.WarmRelations()
	}()
}

// WaitRelationsRefresh returns when no background refresh of this KB is
// running: for a test before it removes the KB's directory.
func (k *KB) WaitRelationsRefresh() { k.relSnap.wg.Wait() }

// WarmRelations reads settings.yaml and the origin now, so that PeekRelations
// has them. Errors are left to the readers that need them.
func (k *KB) WarmRelations() {
	_, _ = k.relationsMemoized()
	_, _, _ = k.NormalizedOriginErr()
}

// relationsChanged is what WithGitLock calls once its function is done, still
// holding the KB's in-process git lock (k.mu; the file lock is no part of it).
// If the KB was never read there is nothing to refresh: the memo is forgotten.
// Otherwise one rev-parse of the ref the snapshot was read on says whether it
// moved (a commit that reached it, a pull, a rebase): if not, nothing about
// settings.yaml changed, the memo stays valid and only the origin is read
// again; if it did, or the ref cannot be resolved, the snapshot is read again
// there and then, so the next request sees the new settings. The one who changes
// the KB pays for it, never a caller who names it.
func (k *KB) relationsChanged() {
	k.relSnap.mu.Lock()
	warmed := k.relSnap.warmed
	k.relSnap.mu.Unlock()
	if !warmed {
		k.forgetRelationsValidation()
		return
	}
	m := &k.relMemo
	m.mu.Lock()
	moved := true
	if m.have && m.ref != "" {
		if sha, err := gitx.HeadSHAAt(k.Root, m.ref); err == nil && sha == m.sha {
			moved = false
			m.checkedAt = time.Now()
			m.originAt = time.Time{}
		}
	}
	m.mu.Unlock()
	if moved {
		k.forgetRelationsValidation()
		k.WarmRelations()
		return
	}
	_, _, _ = k.NormalizedOriginErr()
}

// forgetRelationsValidation makes the next Relations and NormalizedOrigin look
// at git again: every write goes through WithGitLock, which calls it when the
// write ends.
func (k *KB) forgetRelationsValidation() {
	k.relMemo.mu.Lock()
	k.relMemo.checkedAt = time.Time{}
	k.relMemo.originAt = time.Time{}
	k.relMemo.mu.Unlock()
}

// ErrRelationsRefUnknown is what Relations returns, wrapped, while a KB with a
// remote has not learned the remote's default branch yet (it is learned at the
// first sync). It is an expected state at startup, not a failure: a caller that
// only reports findings stays quiet on it (errors.Is).
var ErrRelationsRefUnknown = errors.New("the default branch of the remote is not known yet (it is learned at the first sync)")

// relationsRef is the ref Relations reads: the remote's default branch when the
// KB has a remote, HEAD only for a KB with no remote (it has no other branch to
// widen from). The default branch is the clone's refs/remotes/<remote>/HEAD, not
// RemoteDefaultBranch: that one is the branch writes go to, which `branch` in
// settings.yaml or kbs[].branch can set to a working branch. A KB with a remote
// whose default branch is not known yet (before the first sync) is an error,
// never HEAD, which can be a working branch.
func (k *KB) relationsRef() (string, error) {
	relationsGitReads.Add(1)
	const remote = "origin"
	if _, exists, err := gitx.RemoteURLIfConfigured(k.Root, remote); err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: read the origin of %s: %v\n", filepath.Base(k.Root), err)
		return "", fmt.Errorf("could not read %s: %s", SettingsFile, gitFailure(err))
	} else if !exists {
		return "HEAD", nil
	}
	def, ok, err := gitx.RemoteHeadBranchErr(k.Root, remote)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: read the default branch of %s: %v\n", filepath.Base(k.Root), err)
		return "", fmt.Errorf("could not read %s: %s", SettingsFile, gitFailure(err))
	}
	if !ok {
		return "", fmt.Errorf("could not read %s: %w", SettingsFile, ErrRelationsRefUnknown)
	}
	// Fully qualified: a tag or a local branch named origin/<def> wins over
	// refs/remotes/ in a short name, and would be read in its place.
	return "refs/remotes/" + remote + "/" + def, nil
}

// Relations returns the KB's relations as committed on the remote's default
// branch (HEAD without a remote), the only reader consumers use. It is memoized
// on the ref's commit: within relationsMaxAge it is an in-memory read, after
// it one rev-parse confirms the commit did not move. An error is never kept.
func (k *KB) Relations() ([]Relation, error) {
	r, err := k.relationsMemoized()
	return r.rels, err
}

// Contains returns the KBs this KB declares in `contains`, as committed on the
// remote's default branch: the same ref rules, errors and memoized read as
// Relations (one git read serves both). A git failure, or a default branch not
// known yet (ErrRelationsRefUnknown), is an error, never none.
func (k *KB) Contains() ([]Relation, error) {
	r, err := k.relationsMemoized()
	return r.contained, err
}

// copy returns r with its slices copied, so a caller cannot write the memo.
func (r relationsRead) copy() relationsRead {
	return relationsRead{
		rels:      append([]Relation(nil), r.rels...),
		contained: append([]Relation(nil), r.contained...),
		findings:  append([]string(nil), r.findings...),
		descent:   r.descent,
	}
}

// relationsMemoized is the memoized read of depends_on, contains and their findings.
func (k *KB) relationsMemoized() (relationsRead, error) {
	m := &k.relMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.have && now.Sub(m.checkedAt) < relationsMaxAge {
		k.snapRead(m.read, true)
		return m.read.copy(), nil
	}
	ref, err := k.relationsRef()
	if err != nil {
		m.have = false
		k.snapRead(relationsRead{}, false)
		return relationsRead{}, err
	}
	relationsGitReads.Add(1)
	sha, err := gitx.HeadSHAAt(k.Root, ref)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: resolve %s: %v\n", ref, err)
		m.have = false
		k.snapRead(relationsRead{}, false)
		return relationsRead{}, fmt.Errorf("could not read %s on %s: %s", SettingsFile, ref, gitFailure(err))
	}
	if m.have && m.ref == ref && m.sha == sha {
		m.checkedAt = now
		k.snapRead(m.read, true)
		return m.read.copy(), nil
	}
	read, err := k.relationsReadAt(sha)
	if err != nil {
		m.have = false
		k.snapRead(relationsRead{}, false)
		return relationsRead{}, err
	}
	m.have, m.read, m.ref, m.sha, m.checkedAt = true, read, ref, sha, now
	k.snapRead(read, true)
	return read.copy(), nil
}

// NormalizedOrigin is NormalizedOriginErr for a display: a failure to read the
// origin reads as none. A decision (a relation's guard) uses NormalizedOriginErr,
// where a failure is an error and never "no remote".
func (k *KB) NormalizedOrigin() (string, bool) {
	o, ok, err := k.NormalizedOriginErr()
	if err != nil {
		return "", false
	}
	return o, ok
}

// NormalizedOriginErr is the KB's origin in the normalized host/owner/name form
// (the origin URL with credentials redacted, then repoindex.NormalizeRemote),
// and whether it has one. Memoized for relationsMaxAge, because reading it is a
// git call. A KB with no remote, or one whose URL cannot be normalized, has none
// (ok false, nil error); a git failure reading the config is an error, and it is
// never memoized, so it cannot pass for "no remote".
func (k *KB) NormalizedOriginErr() (origin string, ok bool, err error) {
	m := &k.relMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.originHave && now.Sub(m.originAt) < relationsMaxAge {
		k.snapOrigin(m.origin, m.originOK, true)
		return m.origin, m.originOK, nil
	}
	relationsGitReads.Add(1)
	raw, exists, err := gitx.RemoteURLIfConfigured(k.Root, "origin")
	if err != nil {
		m.originHave = false
		k.snapOrigin("", false, false)
		fmt.Fprintf(os.Stderr, "cartographer: read the origin of %s: %v\n", filepath.Base(k.Root), err)
		return "", false, fmt.Errorf("could not read the origin of the KB: %s", gitFailure(err))
	}
	m.origin, m.originOK = "", false
	if exists {
		if norm, nerr := repoindex.NormalizeRemote(gitx.RedactRemoteURL(raw)); nerr == nil {
			m.origin, m.originOK = string(norm), true
		}
	}
	m.originHave, m.originAt = true, now
	k.snapOrigin(m.origin, m.originOK, true)
	return m.origin, m.originOK, nil
}
