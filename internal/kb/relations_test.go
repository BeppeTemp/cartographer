package kb

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const relSettings = "depends_on:\n  - {name: core-kb, remote: git.example.com/org/core}\n"

func commitSettingsHere(t *testing.T, k *KB, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	gitHere(t, k.Root, "add", SettingsFile)
	gitHere(t, k.Root, "-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "deps")
}

// AC-kbrel-3
func TestRelationsAtDefaultBranchOnly(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	commitRawSettings(t, bare, "work", "depends_on:\n  - {name: other-kb, remote: git.example.com/org/other}\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	// An uncommitted working copy value changes nothing either.
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte("depends_on:\n  - {name: local-kb, remote: git.example.com/org/local}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []Relation{{Name: "core-kb", Remote: "git.example.com/org/core"}}
	got, err := k.RelationsAt("refs/remotes/origin/main")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("RelationsAt(origin/main) = %v, %v", got, err)
	}
	got, err = k.Relations()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Relations = %v, %v (the default branch is origin/%s)", got, err, k.RemoteDefaultBranch())
	}
}

func TestRelationsNoRemoteReadsHEAD(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := newTestKB(t)
	if got, err := k.Relations(); err != nil || len(got) != 0 {
		t.Fatalf("no settings.yaml: %v, %v", got, err)
	}
	commitSettingsHere(t, k, relSettings)
	k.forgetRelationsValidation()
	got, err := k.Relations()
	if err != nil || len(got) != 1 || got[0].Name != "core-kb" {
		t.Fatalf("Relations = %v, %v", got, err)
	}
}

// AC-kbrel-4
func TestRelationsAtGitFailureIsAnError(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := newTestKB(t)
	if got, err := k.RelationsAt("no-such-ref"); err == nil {
		t.Fatalf("an unknown ref was read as none: %v", got)
	}
	if err := os.Rename(filepath.Join(k.Root, ".git"), filepath.Join(k.Root, ".git-away")); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Relations(); err == nil {
		t.Fatalf("a broken repository was read as none: %v", got)
	}
}

// The tests below set the package variable relationsMaxAge, so they do not
// run in parallel.
func TestRelationsMemoFollowsTheRef(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	old := relationsMaxAge
	relationsMaxAge = 0 // revalidate on every call
	t.Cleanup(func() { relationsMaxAge = old })
	k := newTestKB(t)
	if got, _ := k.Relations(); len(got) != 0 {
		t.Fatalf("Relations = %v", got)
	}
	commitSettingsHere(t, k, relSettings)
	if got, err := k.Relations(); err != nil || len(got) != 1 {
		t.Fatalf("after the ref moved: %v, %v", got, err)
	}
}

func TestRelationsGitReadsBounded(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	old := relationsMaxAge
	relationsMaxAge = time.Hour
	t.Cleanup(func() { relationsMaxAge = old })
	k := newTestKB(t)
	if _, err := k.Relations(); err != nil {
		t.Fatal(err)
	}
	k.NormalizedOrigin()
	base := relationsGitReads.Load()
	for i := 0; i < 1000; i++ {
		if _, err := k.Relations(); err != nil {
			t.Fatal(err)
		}
		k.NormalizedOrigin()
	}
	if n := relationsGitReads.Load() - base; n != 0 {
		t.Fatalf("%d git reads within relationsMaxAge, want 0", n)
	}
	// A write through the server forgets the validation.
	if err := k.WithGitLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Relations(); err != nil {
		t.Fatal(err)
	}
	if relationsGitReads.Load() == base {
		t.Fatal("a write did not make the next read look at git")
	}
}

func TestNormalizedOrigin(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k := newTestKB(t)
	if o, ok := k.NormalizedOrigin(); ok {
		t.Fatalf("a KB with no remote has origin %q", o)
	}
	gitHere(t, k.Root, "remote", "add", "origin", "https://user:secret@Git.Example.com/org/core.git")
	k.forgetRelationsValidation()
	if o, ok := k.NormalizedOrigin(); !ok || o != "git.example.com/org/core" {
		t.Fatalf("origin = %q, %v", o, ok)
	}
}

// The default branch is the clone's origin/HEAD, not the branch writes go to:
// a configured working branch must not widen a binding (decision 3).
func TestRelationsIgnoreAConfiguredWorkingBranch(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	commitRawSettings(t, bare, "work", "depends_on:\n  - {name: other-kb, remote: git.example.com/org/other}\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	// What `branch: work` (or kbs[].branch) does to the branch writes go to.
	k.setCanonical("work", BranchSourceSettings)
	if got := k.RemoteDefaultBranch(); got != "work" {
		t.Fatalf("setup: RemoteDefaultBranch = %q", got)
	}
	got, err := k.Relations()
	if err != nil || len(got) != 1 || got[0].Name != "core-kb" {
		t.Fatalf("Relations = %v, %v: the working branch widened the binding", got, err)
	}
}

// A KB with a remote and no known default branch has no relations to read yet:
// an error, never HEAD, which can be a working branch.
func TestRelationsRemoteWithoutKnownDefaultIsAnError(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, _ := setupKBWithRemote(t) // a remote added by hand: no origin/HEAD yet
	commitSettingsHere(t, k, relSettings)
	if got, err := k.Relations(); err == nil {
		t.Fatalf("Relations = %v with no known default branch, want an error", got)
	}
}

func TestNormalizedOriginErrIsNotNoRemote(t *testing.T) {
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	old := relationsMaxAge
	relationsMaxAge = time.Hour
	t.Cleanup(func() { relationsMaxAge = old })
	k := newTestKB(t)
	gitHere(t, k.Root, "remote", "add", "origin", "https://git.example.com/org/core.git")
	away := filepath.Join(k.Root, ".git-away")
	if err := os.Rename(filepath.Join(k.Root, ".git"), away); err != nil {
		t.Fatal(err)
	}
	if o, ok, err := k.NormalizedOriginErr(); err == nil {
		t.Fatalf("a failing git read as no remote: %q, %v", o, ok)
	}
	if o, ok := k.NormalizedOrigin(); ok || o != "" {
		t.Fatalf("NormalizedOrigin = %q, %v on a failure", o, ok)
	}
	// The failure was not kept: once git answers, so does the origin.
	if err := os.Rename(away, filepath.Join(k.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	if o, ok, err := k.NormalizedOriginErr(); err != nil || !ok || o != "git.example.com/org/core" {
		t.Fatalf("after recovery: %q, %v, %v", o, ok, err)
	}
}

// A tag or a local branch named origin/<default> wins over refs/remotes/ in a
// short name: Relations must read the remote-tracking ref, not it.
func TestRelationsAmbiguousTagDoesNotWin(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	// A commit with another depends_on, tagged origin/main.
	other := "depends_on:\n  - {name: other-kb, remote: git.example.com/org/other}\n"
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	gitHere(t, k.Root, "add", SettingsFile)
	gitHere(t, k.Root, "-c", "user.name=user", "-c", "user.email=user@example.com", "commit", "-q", "-m", "other")
	gitHere(t, k.Root, "tag", "origin/main")
	got, err := k.Relations()
	if err != nil || len(got) != 1 || got[0].Name != "core-kb" {
		t.Fatalf("Relations = %v, %v: the tag origin/main was read", got, err)
	}
}

// A hand-added remote has no origin/HEAD until the first SyncIn, which fetches
// before it asks the remote for its default branch and records it.
func TestRelationsKnownAfterTheFirstSyncIn(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	gitHere(t, k.Root, "remote", "set-head", "origin", "--delete")
	if _, err := k.Relations(); err == nil {
		t.Fatal("origin/HEAD was deleted: Relations should not know the default branch yet")
	}
	k.forgetRelationsValidation()
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	got, err := k.Relations()
	if err != nil || len(got) != 1 || got[0].Name != "core-kb" {
		t.Fatalf("after the first SyncIn: %v, %v", got, err)
	}
}

// A Relation has lost the protocol, the user and the port: the text stays beside
// it, index-aligned, past the items that are ignored.
func TestSettingsContainedAsWritten(t *testing.T) {
	t.Parallel()
	s, _, err := ParseSettings([]byte("contains:\n" +
		"  - {name: kb-a, remote: \"ssh://git@git.example.com:2222/team/kb-a.git\"}\n" +
		"  - {name: kb-a, remote: git.example.com/team/twice}\n" +
		"  - {name: bad, remote: \"file:///srv/bad\"}\n" +
		"  - {remote: git.example.com/team/kb-b, name: kb-b}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ssh://git@git.example.com:2222/team/kb-a.git", "git.example.com/team/kb-b"}
	if got := s.ContainedAsWritten(); !slices.Equal(got, want) || len(s.Contained()) != len(want) {
		t.Errorf("ContainedAsWritten() = %v beside %v", got, s.Contained())
	}
}

// A remote that is a git URL but has no owner and name says so, apart from a
// text that is no git remote at all (#2446).
func TestNormalizeDeclaredRemoteErrorWording(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"one segment":  "git://host:9418/kb.git",
		"host only":    "https://example.com/kb",
		"not a remote": "",
	}
	for name, raw := range cases {
		_, err := NormalizeDeclaredRemote(raw)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		wantOwner := name != "not a remote"
		if got := strings.Contains(err.Error(), "needs an owner and a name"); got != wantOwner {
			t.Errorf("%s: %q, owner-and-name wording = %v, want %v", name, err, got, wantOwner)
		}
	}
}

// A file:// remote is a clone URL without a host: the finding says that, not
// that it is no git remote (#2462).
func TestNormalizeDeclaredRemoteFileURLWording(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"file:///srv/git/kb.git", "FILE:///srv/git/kb.git"} {
		_, err := NormalizeDeclaredRemote(raw)
		if err == nil {
			t.Fatalf("%s: no error", raw)
		}
		msg := err.Error()
		if !strings.Contains(msg, "file:// URL, which is not accepted: a remote key needs a host") {
			t.Errorf("%s: %q lacks the file:// wording", raw, msg)
		}
		if strings.Contains(msg, "is not a git remote") {
			t.Errorf("%s: %q still says it is not a git remote", raw, msg)
		}
	}
}

// #2465: the findings of depends_on follow the memoized read of the default
// branch the relations use, not the working copy's settings resolved at mount:
// a malformed item committed on the remote shows up once the memo revalidates,
// without re-resolving the settings (a restart). Other findings are kept.
func TestSettingsFindingsFollowTheRelationsRead(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	// What the resolution at mount recorded: a finding of another key, and a
	// depends_on finding of a working copy the default branch no longer has.
	k.SetSettingsInfo(SettingsInfo{Present: true, Findings: []string{
		"usage_stale_days: 1 is under the minimum, 7 is used",
		"depends_on[3]: needs both name and remote; the item is ignored",
	}})
	if got, want := k.SettingsFindings(), []string{"usage_stale_days: 1 is under the minimum, 7 is used"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SettingsFindings = %q, want %q", got, want)
	}

	commitRawSettings(t, bare, "main", relSettings+"  - {name: other-kb}\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	k.forgetRelationsValidation() // the refresh window passing
	got := k.SettingsFindings()
	want := []string{
		"usage_stale_days: 1 is under the minimum, 7 is used",
		"depends_on[1]: needs both name and remote; the item is ignored",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after the default branch moved: SettingsFindings = %q, want %q", got, want)
	}
	if rels, err := k.Relations(); err != nil || len(rels) != 1 || rels[0].Name != "core-kb" {
		t.Fatalf("Relations = %v, %v", rels, err)
	}
}

// Until the default branch is known the read fails: the working copy's
// depends_on findings stay rather than vanish.
func TestSettingsFindingsKeepTheWorkingCopyWhileTheReadFails(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, _ := setupKBWithRemote(t) // no origin/HEAD yet
	wc := []string{"depends_on[0]: needs both name and remote; the item is ignored"}
	k.SetSettingsInfo(SettingsInfo{Present: true, Findings: wc})
	if got := k.SettingsFindings(); !reflect.DeepEqual(got, wc) {
		t.Fatalf("SettingsFindings = %q, want %q", got, wc)
	}
}

// AC-kb-inheritance-2
func TestDescentDefaultBranchOnly(t *testing.T) {
	t.Parallel()
	if !haveGit() {
		t.Skip("git not in PATH")
	}
	k, bare := remoteWithDefault(t)
	commitRawSettings(t, bare, "main", relSettings)
	commitRawSettings(t, bare, "work", "descent: projected\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	// An uncommitted working copy value changes nothing either.
	if err := os.WriteFile(filepath.Join(k.Root, SettingsFile), []byte("descent: projected\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, err := k.Descent(); err != nil || d != DescentFull {
		t.Fatalf("Descent with projected on a working branch = %q, %v; want full", d, err)
	}
	if d, err := k.DescentAt("refs/remotes/origin/work"); err != nil || d != DescentProjected {
		t.Fatalf("DescentAt(origin/work) = %q, %v; want projected", d, err)
	}
	// Put the working copy back before the remote changes the same file: a
	// sync whose autostash re-apply conflicts is a conflict now, not a commit
	// of the markers.
	gitHere(t, k.Root, "checkout", "--", SettingsFile)
	// Once it reaches the default branch it counts, next to the relations.
	commitRawSettings(t, bare, "main", relSettings+"descent: projected\n")
	if _, err := k.SyncIn(); err != nil {
		t.Fatalf("SyncIn: %v", err)
	}
	forgetMemo(k)
	if d, err := k.Descent(); err != nil || d != DescentProjected {
		t.Fatalf("Descent on the default branch = %q, %v; want projected", d, err)
	}
	if rels, err := k.Relations(); err != nil || len(rels) != 1 {
		t.Fatalf("Relations next to descent = %v, %v", rels, err)
	}
}

func forgetMemo(k *KB) { k.forgetRelationsValidation() }
