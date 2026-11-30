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

// parseRelations checks the value of `depends_on` item by item, so one typo
// does not drop every dependency: the well-formed items are returned, each bad
// one is a SettingsMalformed keyed depends_on[<i>]. ok is false when the value
// is not a list at all (the key is then left out whole, with one finding).
func parseRelations(v *yaml.Node) (rels []Relation, bad []SettingsMalformed, ok bool) {
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		return nil, nil, true // `depends_on:` with no value declares none
	}
	if v.Kind != yaml.SequenceNode {
		return nil, []SettingsMalformed{{Key: relationsKey, Reason: "must be a list of {name, remote} items"}}, false
	}
	seen := map[string]bool{}
	for i, item := range v.Content {
		key := fmt.Sprintf("%s[%d]", relationsKey, i)
		r, reason := parseRelationItem(item)
		if reason == "" && seen[r.Name] {
			reason = fmt.Sprintf("%q declared twice", r.Name)
		}
		if reason != "" {
			bad = append(bad, SettingsMalformed{Key: key, Reason: reason + "; the item is ignored"})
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

// RelationsAt reads `depends_on` as committed on ref. Like `branch` (D903), the
// working copy is not read, so a working branch cannot widen a binding. An
// absent file or key is none; a git failure is an error, never "none"; a file
// that does not parse, or a malformed item, yields the well-formed items (the
// finding is reported by settings_findings).
func (k *KB) RelationsAt(ref string) ([]Relation, error) {
	rels, _, err := k.relationsAndFindingsAt(ref)
	return rels, err
}

// relationsAndFindingsAt is RelationsAt that also returns the findings of the
// depends_on items it left out, worded as settings_findings prints them: they
// come from the same read as the relations, not from the working copy (#2465).
func (k *KB) relationsAndFindingsAt(ref string) ([]Relation, []string, error) {
	relationsGitReads.Add(1)
	text, exists, err := gitx.ShowFileIfExists(k.Root, ref, SettingsFile)
	if err != nil {
		// The raw git output can carry absolute server paths: it goes to the log only.
		fmt.Fprintf(os.Stderr, "cartographer: read %s on %s: %v\n", SettingsFile, ref, err)
		return nil, nil, fmt.Errorf("could not read %s on %s: git did not answer (details in the server log)", SettingsFile, ref)
	}
	if !exists {
		return nil, nil, nil
	}
	s, bad, perr := ParseSettings([]byte(text))
	if perr != nil {
		return nil, nil, nil
	}
	var findings []string
	for _, m := range bad {
		if f := m.String(); isRelationsFinding(f) {
			findings = append(findings, f)
		}
	}
	return s.Relations(), findings, nil
}

// isRelationsFinding reports whether a settings finding is about depends_on:
// SettingsMalformed.String starts it with the key, bare or indexed.
func isRelationsFinding(f string) bool {
	return strings.HasPrefix(f, relationsKey+":") || strings.HasPrefix(f, relationsKey+"[")
}

// SettingsFindings is SettingsInfo().Findings for kb_status, with the findings
// of depends_on taken from the read Relations memoizes (the remote's default
// branch) in place of the working copy's: a malformed item committed there is
// reported as soon as the relations see the commit, without a restart (#2465).
// While that read fails (before the first sync, git not answering) the working
// copy's depends_on findings are kept.
func (k *KB) SettingsFindings() []string {
	wc := k.SettingsInfo().Findings
	_, relFindings, err := k.relationsMemoized()
	if err != nil {
		return wc
	}
	var out []string
	for _, f := range wc {
		if !isRelationsFinding(f) {
			out = append(out, f)
		}
	}
	return append(out, relFindings...)
}

// relationsMaxAge is how long Relations and NormalizedOrigin answer from memory
// without a git call: a change of depends_on on the default branch, or of the
// origin, is seen within it. A variable so tests can set it.
var relationsMaxAge = 3 * time.Second

// relationsGitReads counts the git reads of Relations, RelationsAt and
// NormalizedOrigin (tests only: it is how they assert the memo holds).
var relationsGitReads atomic.Int64

// RelationsGitReads is relationsGitReads for the tests of other packages.
func RelationsGitReads() int64 { return relationsGitReads.Load() }

// relationsMemo is the memory of Relations and NormalizedOrigin of one KB.
type relationsMemo struct {
	mu sync.Mutex
	// relations
	ref       string // ref the memo was read on
	sha       string // its commit
	rels      []Relation
	findings  []string // the depends_on findings of the same read
	have      bool
	checkedAt time.Time // last time ref/sha were confirmed
	// origin
	origin     string
	originOK   bool
	originHave bool
	originAt   time.Time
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
		return "", fmt.Errorf("could not read %s: git did not answer (details in the server log)", SettingsFile)
	} else if !exists {
		return "HEAD", nil
	}
	def, ok, err := gitx.RemoteHeadBranchErr(k.Root, remote)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: read the default branch of %s: %v\n", filepath.Base(k.Root), err)
		return "", fmt.Errorf("could not read %s: git did not answer (details in the server log)", SettingsFile)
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
	rels, _, err := k.relationsMemoized()
	return rels, err
}

// relationsMemoized is Relations with the depends_on findings of the same read.
func (k *KB) relationsMemoized() ([]Relation, []string, error) {
	m := &k.relMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.have && now.Sub(m.checkedAt) < relationsMaxAge {
		return append([]Relation(nil), m.rels...), append([]string(nil), m.findings...), nil
	}
	ref, err := k.relationsRef()
	if err != nil {
		m.have = false
		return nil, nil, err
	}
	relationsGitReads.Add(1)
	sha, err := gitx.HeadSHAAt(k.Root, ref)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cartographer: resolve %s: %v\n", ref, err)
		m.have = false
		return nil, nil, fmt.Errorf("could not read %s on %s: git did not answer (details in the server log)", SettingsFile, ref)
	}
	if m.have && m.ref == ref && m.sha == sha {
		m.checkedAt = now
		return append([]Relation(nil), m.rels...), append([]string(nil), m.findings...), nil
	}
	rels, findings, err := k.relationsAndFindingsAt(sha)
	if err != nil {
		m.have = false
		return nil, nil, err
	}
	m.have, m.rels, m.findings, m.ref, m.sha, m.checkedAt = true, rels, findings, ref, sha, now
	return append([]Relation(nil), rels...), append([]string(nil), findings...), nil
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
		return m.origin, m.originOK, nil
	}
	relationsGitReads.Add(1)
	raw, exists, err := gitx.RemoteURLIfConfigured(k.Root, "origin")
	if err != nil {
		m.originHave = false
		fmt.Fprintf(os.Stderr, "cartographer: read the origin of %s: %v\n", filepath.Base(k.Root), err)
		return "", false, fmt.Errorf("could not read the origin of the KB: git did not answer (details in the server log)")
	}
	m.origin, m.originOK = "", false
	if exists {
		if norm, nerr := repoindex.NormalizeRemote(gitx.RedactRemoteURL(raw)); nerr == nil {
			m.origin, m.originOK = string(norm), true
		}
	}
	m.originHave, m.originAt = true, now
	return m.origin, m.originOK, nil
}
