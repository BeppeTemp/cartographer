package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func hasGit() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

func TestInitAndCommit(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir, err := os.MkdirTemp("", "wiki-gitx-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	// Configure local git identity for the test (required in CI environments without global config).
	runGit(dir, "config", "user.email", "test@wiki.local")
	runGit(dir, "config", "user.name", "Wiki Test")

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !IsRepo(dir) {
		t.Fatal("IsRepo: must return true after Init")
	}

	// Create a file and commit.
	f := filepath.Join(dir, "index.md")
	if err := os.WriteFile(f, []byte("# Index\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Configure local identity in the repo.
	runGit(dir, "config", "user.email", "test@wiki.local")
	runGit(dir, "config", "user.name", "Wiki Test")

	err = Commit(dir, "test: primo commit", "Wiki Test", "test@wiki.local")
	if err != nil && err != ErrNothingToCommit {
		t.Fatalf("Commit: %v", err)
	}

	sha, err := HeadSHA(dir)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	if sha == "" {
		t.Fatal("HeadSHA: empty sha")
	}
}

func TestCommit_NothingToCommit(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir, err := os.MkdirTemp("", "wiki-gitx-empty-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Create and commit a file.
	f := filepath.Join(dir, "file.md")
	os.WriteFile(f, []byte("contenuto"), 0o644)
	runGit(dir, "config", "user.email", "test@wiki.local")
	runGit(dir, "config", "user.name", "Wiki Test")
	Commit(dir, "initial", "Wiki Test", "test@wiki.local")

	// Second commit without changes: must return ErrNothingToCommit.
	err = Commit(dir, "empty", "Wiki Test", "test@wiki.local")
	if err != ErrNothingToCommit {
		t.Fatalf("Commit without changes: expected ErrNothingToCommit, got %v", err)
	}
}

func TestLogNameStatus(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	first := time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC)
	second := first.Add(time.Hour)
	path := filepath.Join(dir, "data", "before.md")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := Commit(dir, "concept_write: before", "First Author", "first@example.test",
		"GIT_AUTHOR_DATE="+first.Format(time.RFC3339), "GIT_COMMITTER_DATE="+first.Format(time.RFC3339)); err != nil {
		t.Fatalf("Commit first: %v", err)
	}

	if err := os.Rename(path, filepath.Join(dir, "data", "after.md")); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := Commit(dir, "concept_move: after", "Second Author", "second@example.test",
		"GIT_AUTHOR_DATE="+second.Format(time.RFC3339), "GIT_COMMITTER_DATE="+second.Format(time.RFC3339)); err != nil {
		t.Fatalf("Commit rename: %v", err)
	}

	commits, err := LogNameStatus(dir, first.Add(-time.Second))
	if err != nil {
		t.Fatalf("LogNameStatus: %v", err)
	}
	if len(commits) != 2 {
		t.Fatalf("LogNameStatus commits = %d, want 2: %#v", len(commits), commits)
	}
	if commits[0].Subject != "concept_move: after" || commits[0].Author != "Second Author" {
		t.Fatalf("newest commit = %#v", commits[0])
	}
	if len(commits[0].Files) != 1 {
		t.Fatalf("rename files = %#v", commits[0].Files)
	}
	got := commits[0].Files[0]
	if got.Status != "R" || got.OldPath != "data/before.md" || got.Path != "data/after.md" {
		t.Errorf("rename = %#v, want R data/before.md -> data/after.md", got)
	}
	if commits[1].Files[0].Status != "A" || commits[1].Files[0].Path != "data/before.md" {
		t.Errorf("add = %#v, want A data/before.md", commits[1].Files[0])
	}
}

func TestLogNameStatus_EmptyHistory(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	commits, err := LogNameStatus(dir, time.Now())
	if err != nil {
		t.Fatalf("LogNameStatus empty repository: %v", err)
	}
	if len(commits) != 0 {
		t.Fatalf("LogNameStatus empty repository = %#v, want no commits", commits)
	}
}

// TestCommit_AuthorAndCommitterIdentity verifies that Commit sets both the
// author (from its authorName/authorEmail parameters) and the committer
// (from GIT_COMMITTER_NAME/EMAIL in env) on the resulting commit.
func TestCommit_AuthorAndCommitterIdentity(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir, err := os.MkdirTemp("", "wiki-gitx-identity-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// Base identity so any commit made without an explicit committer env
	// still succeeds (not exercised here, but keeps the repo well-formed).
	runGit(dir, "config", "user.email", "base@wiki.local")
	runGit(dir, "config", "user.name", "Base User")

	f := filepath.Join(dir, "index.md")
	if err := os.WriteFile(f, []byte("# Index\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	env := []string{"GIT_COMMITTER_NAME=Committer Bot", "GIT_COMMITTER_EMAIL=committer@wiki.local"}
	err = Commit(dir, "test: identity per-KB", "Author Person", "author@wiki.local", env...)
	if err != nil && err != ErrNothingToCommit {
		t.Fatalf("Commit: %v", err)
	}

	out, err := runGit(dir, "log", "-1", "--format=%an <%ae> %cn <%ce>")
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	got := strings.TrimSpace(out)
	want := "Author Person <author@wiki.local> Committer Bot <committer@wiki.local>"
	if got != want {
		t.Fatalf("git log identity = %q, want %q", got, want)
	}
}

// TestRunGitEnv_PassesEnv verifies that runGitEnv makes the extra env
// entries visible to the git subprocess (via a committer identity round-trip,
// since git has no plain "print env" subcommand).
func TestRunGitEnv_PassesEnv(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir, err := os.MkdirTemp("", "wiki-gitx-runenv-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	runGit(dir, "config", "user.email", "base@wiki.local")
	runGit(dir, "config", "user.name", "Base User")

	f := filepath.Join(dir, "f.txt")
	os.WriteFile(f, []byte("content\n"), 0o644)
	runGit(dir, "add", "-A")

	env := []string{"GIT_AUTHOR_NAME=Env Author", "GIT_AUTHOR_EMAIL=env@wiki.local"}
	out, err := runGitEnv(dir, env, "commit", "-m", "env test")
	if err != nil {
		t.Fatalf("runGitEnv commit: %v: %s", err, out)
	}

	logOut, err := runGit(dir, "log", "-1", "--format=%an <%ae>")
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	got := strings.TrimSpace(logOut)
	want := "Env Author <env@wiki.local>"
	if got != want {
		t.Fatalf("git log author = %q, want %q (runGitEnv did not propagate env)", got, want)
	}
}

func TestIsRepo_False(t *testing.T) {
	dir, err := os.MkdirTemp("", "wiki-not-git-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	if IsRepo(dir) {
		t.Fatal("IsRepo: must return false for non-git directory")
	}
}

// TestCloneEnv: the non-interactive defaults are always added, and an
// operator's own GIT_SSH_COMMAND is never overwritten — they have said how to
// reach their forge, and replacing that breaks a working setup to prevent a
// hypothetical one.
func TestCloneEnv(t *testing.T) {
	// cloneEnv starts from os.Environ(), so an inherited GIT_SSH_COMMAND would
	// count as a second caller value. The go command sets one itself when it
	// switches toolchain (go.mod newer than the installed go), which is how
	// this test failed only on such machines. t.Setenv restores it afterwards.
	t.Setenv("GIT_SSH_COMMAND", "")
	os.Unsetenv("GIT_SSH_COMMAND")

	const sshRemote = "git@forge.example.com:team/kb.git"
	env := cloneEnv(sshRemote, nil)
	if !hasEnv(env, "GIT_TERMINAL_PROMPT") {
		t.Error("GIT_TERMINAL_PROMPT must always be set: git must fail rather than prompt")
	}
	if !strings.Contains(strings.Join(env, "\n"), "BatchMode=yes") {
		t.Error("an ssh remote should get BatchMode + ConnectTimeout")
	}
	if strings.Contains(strings.Join(env, "\n"), "StrictHostKeyChecking") {
		t.Error("host-key policy must be left to the operator's ssh config")
	}

	caller := "GIT_SSH_COMMAND=ssh -i /keys/id_ed25519"
	env = cloneEnv(sshRemote, []string{caller})
	var got []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
			got = append(got, kv)
		}
	}
	if len(got) != 1 || got[0] != caller {
		t.Errorf("caller's GIT_SSH_COMMAND was not preserved: %v", got)
	}

	// An https remote needs no ssh wrapper at all.
	env = cloneEnv("https://forge.example.com/team/kb.git", nil)
	if hasEnv(env, "GIT_SSH_COMMAND") {
		t.Error("an https remote should not get GIT_SSH_COMMAND")
	}
}

func TestIsSSHRemote(t *testing.T) {
	cases := map[string]bool{
		"git@forge.example.com:team/kb.git":     true,
		"ssh://git@forge.example.com/team/kb":   true,
		"https://forge.example.com/team/kb.git": false,
		"/srv/git/kb.git":                       false,
		"../local/kb":                           false,
	}
	for remote, want := range cases {
		if got := isSSHRemote(remote); got != want {
			t.Errorf("isSSHRemote(%q) = %v, want %v", remote, got, want)
		}
	}
}

// TestClone_ContextCancelled: a clone stopped by its deadline reports
// ErrCloneTimeout, so the caller can name the flag that raises the budget
// instead of showing git's own wording for a killed process.
func TestClone_ContextCancelled(t *testing.T) {
	if !hasGit() {
		t.Skip("git not available")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Clone(ctx, "https://forge.invalid/team/kb.git", filepath.Join(t.TempDir(), "dest"))
	if !errors.Is(err, ErrCloneTimeout) {
		t.Fatalf("err = %v, want ErrCloneTimeout", err)
	}
}

// TestClone_UnresolvableHost: the failure is translated into something with a
// remedy, and it happens within the deadline rather than hanging on a prompt.
func TestClone_UnresolvableHost(t *testing.T) {
	if !hasGit() {
		t.Skip("git not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dest := filepath.Join(t.TempDir(), "dest")
	start := time.Now()
	err := Clone(ctx, "https://cartographer-nonexistent.invalid/team/kb.git", dest)
	if err == nil {
		t.Fatal("clone from an unresolvable host should fail")
	}
	if errors.Is(err, ErrCloneTimeout) {
		t.Fatalf("should have failed on its own, not on the deadline: %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Error("clone outlived its context")
	}
	// The raw git output is always kept; the remedy is added when recognised.
	if !strings.Contains(err.Error(), "git clone") {
		t.Errorf("error does not name the operation: %v", err)
	}
}

// TestClone_LocalBareRepo is the success path, and pins that --progress and
// the captured stderr do not break a working clone.
func TestClone_LocalBareRepo(t *testing.T) {
	if !hasGit() {
		t.Skip("git not available")
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", DefaultBranch, origin).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	work := t.TempDir()
	if err := Init(work); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Commit(work, "seed", "T", "t@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := AddRemote(work, "origin", origin); err != nil {
		t.Fatal(err)
	}
	if err := PushSetUpstream(work, "origin", DefaultBranch); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "clone")
	if err := Clone(context.Background(), origin, dest); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "README.md")); err != nil {
		t.Errorf("cloned tree is missing the committed file: %v", err)
	}
}

func TestProbeRemoteContent_MissingPathFails(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	if _, err := ProbeRemoteContent(context.Background(), filepath.Join(t.TempDir(), "missing.git")); err == nil {
		t.Error("ProbeRemoteContent(missing path) returned no error")
	}
}

func TestLogNameStatus_Reason(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	base := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	commit := func(i int, msg string) {
		t.Helper()
		name := filepath.Join(dir, "data", fmt.Sprintf("f%d.md", i))
		if err := os.WriteFile(name, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		at := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		if err := Commit(dir, msg, "Author", "a@example.test", "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at); err != nil {
			t.Fatalf("Commit %q: %v", msg, err)
		}
	}
	commit(1, "concept_write: plain")
	commit(2, "concept_write: it's \"quoted\" % $x `y`\n\nReason: incident 42: DNS cutover")
	commit(3, "concept_write: multi\n\nReason: first\nReason: second")

	commits, err := LogNameStatus(dir, base.Add(-time.Second))
	if err != nil {
		t.Fatalf("LogNameStatus: %v", err)
	}
	if len(commits) != 3 {
		t.Fatalf("commits = %d, want 3: %#v", len(commits), commits)
	}
	want := []struct{ subject, reason, path string }{
		{"concept_write: multi", "first", "data/f3.md"},
		{"concept_write: it's \"quoted\" % $x `y`", "incident 42: DNS cutover", "data/f2.md"},
		{"concept_write: plain", "", "data/f1.md"},
	}
	for i, w := range want {
		c := commits[i]
		if c.Subject != w.subject || c.Reason != w.reason {
			t.Errorf("commit %d = subject %q reason %q, want %q / %q", i, c.Subject, c.Reason, w.subject, w.reason)
		}
		if len(c.Files) != 1 || c.Files[0].Path != w.path || c.Files[0].Status != "A" {
			t.Errorf("commit %d files = %#v, want A %s", i, c.Files, w.path)
		}
	}
}

// commitAt commits the working tree at a fixed instant with an optional
// Reason trailer in the message.
func commitAt(t *testing.T, dir, msg string, at time.Time) {
	t.Helper()
	ts := at.Format(time.RFC3339)
	if err := Commit(dir, msg, "Tester", "tester@example.test", "GIT_AUTHOR_DATE="+ts, "GIT_COMMITTER_DATE="+ts); err != nil {
		t.Fatalf("Commit %q: %v", msg, err)
	}
}

func TestFileHistory(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2024, time.March, 1, 10, 0, 0, 0, time.UTC)
	old := filepath.Join(dir, "data", "old.md")
	content := "line one\nline two\nline three\nline four\n"
	if err := os.WriteFile(old, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_write: old", base)
	if err := os.WriteFile(old, []byte(content+"line five\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_write: old\n\nReason: fix the outage note", base.Add(time.Hour))
	if err := os.Rename(old, filepath.Join(dir, "data", "new.md")); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_move: new", base.Add(2*time.Hour))
	if err := os.WriteFile(filepath.Join(dir, "data", "other.md"), []byte("unrelated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_write: other", base.Add(3*time.Hour))

	revs, err := FileHistory(dir, "data/new.md", 10)
	if err != nil {
		t.Fatalf("FileHistory: %v", err)
	}
	if len(revs) != 3 {
		t.Fatalf("revisions = %d, want 3 (a concept_move is followed): %#v", len(revs), revs)
	}
	if revs[0].Status != "A" || revs[0].Path != "data/new.md" || revs[0].Subject != "concept_move: new" {
		t.Errorf("newest = %#v, want the add of data/new.md by the move", revs[0])
	}
	if revs[1].Status != "M" || revs[1].Path != "data/old.md" || revs[1].Reason != "fix the outage note" {
		t.Errorf("middle = %#v, want an edit of data/old.md with its reason", revs[1])
	}
	if revs[2].Status != "A" || revs[2].Reason != "" {
		t.Errorf("oldest = %#v, want the add without a reason", revs[2])
	}

	limited, err := FileHistory(dir, "data/new.md", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("limit 2 = %d revisions, err %v", len(limited), err)
	}
	none, err := FileHistory(dir, "data/missing.md", 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("missing path = %#v, err %v; want empty", none, err)
	}
}

// #1281: a commit of another, merely similar file is not part of the history,
// and an expand keeps the history of both forms.
func TestFileHistory_NoSimilarityPairing(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2024, time.March, 1, 10, 0, 0, 0, time.UTC)
	text := "line one\nline two\nline three\nline four\n"
	write := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("data/notes/b.md", text)
	commitAt(t, dir, "concept_write: notes/b", base)
	write("data/notes/c.md", text+"c\n")
	commitAt(t, dir, "concept_write: notes/c", base.Add(time.Hour))
	if err := os.MkdirAll(filepath.Join(dir, "data", "notes", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "data/notes/b.md"), filepath.Join(dir, "data/notes/b/index.md")); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_expand: notes/b", base.Add(2*time.Hour))
	write("data/notes/c.md", text+"c again\n")
	commitAt(t, dir, "concept_write: notes/c", base.Add(3*time.Hour))

	revs, err := FileHistory(dir, "data/notes/b/index.md", 10)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, r := range revs {
		subjects = append(subjects, r.Subject)
	}
	want := []string{"concept_expand: notes/b", "concept_write: notes/b"}
	if len(subjects) != 2 || subjects[0] != want[0] || subjects[1] != want[1] {
		t.Fatalf("history of notes/b = %v, want %v (no commit of notes/c)", subjects, want)
	}
	if revs[0].Status == "D" || revs[0].Path != "data/notes/b/index.md" {
		t.Errorf("expand revision = %#v, want the surviving form", revs[0])
	}
}

// The case git log --follow got wrong: a new file written in the commit that
// deletes a similar one was paired with it, and the other concept's commits
// came into the history.
func TestFileHistory_DeletedSimilarFileIsNotAPredecessor(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2024, time.March, 1, 10, 0, 0, 0, time.UTC)
	text := "line one\nline two\nline three\nline four\n"
	if err := os.WriteFile(filepath.Join(dir, "data", "c.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_write: c", base)
	if err := os.Remove(filepath.Join(dir, "data", "c.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "b.md"), []byte(text+"b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAt(t, dir, "concept_write: b", base.Add(time.Hour))
	revs, err := FileHistory(dir, "data/b.md", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 || revs[0].Subject != "concept_write: b" {
		t.Fatalf("history of b = %#v, want only its own commit", revs)
	}
}

func TestFileHistory_NotARepo(t *testing.T) {
	revs, err := FileHistory(t.TempDir(), "a.md", 5)
	if err != nil || len(revs) != 0 {
		t.Fatalf("FileHistory outside a repository = %#v, %v; want empty", revs, err)
	}
}

func TestAcceptedFindingTrailerAndStagedChanges(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, "data", name), []byte("content of "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a b.md")
	if err := Commit(dir, "seed", "Author", "a@example.test"); err != nil {
		t.Fatal(err)
	}

	// StagedChanges: a rename (path with a space), an add and a delete.
	if err := os.Rename(filepath.Join(dir, "data", "a b.md"), filepath.Join(dir, "data", "c d.md")); err != nil {
		t.Fatal(err)
	}
	write("new.md")
	changes, err := StagedChanges(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FileChange{}
	for _, c := range changes {
		got[c.Path] = c
	}
	if c := got["data/c d.md"]; c.Status != "R" || c.OldPath != "data/a b.md" {
		t.Errorf("rename = %+v", c)
	}
	if c := got["data/new.md"]; c.Status != "A" {
		t.Errorf("add = %+v", c)
	}

	// DiscardChanges returns to HEAD, untracked files included.
	if err := DiscardChanges(dir); err != nil {
		t.Fatal(err)
	}
	if st, _ := Status(dir); strings.TrimSpace(st) != "" {
		t.Errorf("tree not clean after DiscardChanges: %q", st)
	}

	// The trailer round-trips through LogNameStatus and FileHistory; a commit
	// without it, or with only a Reason, reports none.
	write("t.md")
	msg := "concept_write: t\n\nReason: why\nAccepted-Finding: duplicate_link: kept on purpose\nAccepted-Finding: bare_link_list: legacy"
	if err := Commit(dir, msg, "Author", "a@example.test"); err != nil {
		t.Fatal(err)
	}
	commits, err := LogNameStatus(dir, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if c := commits[0]; c.Reason != "why" || len(c.AcceptedFindings) != 2 || c.AcceptedFindings[0] != "duplicate_link: kept on purpose" {
		t.Errorf("commit = %+v", c)
	}
	if c := commits[1]; len(c.AcceptedFindings) != 0 {
		t.Errorf("seed commit carries %v", c.AcceptedFindings)
	}
	revs, err := FileHistory(dir, "data/t.md", 0)
	if err != nil || len(revs) != 1 || revs[0].Reason != "why" || len(revs[0].AcceptedFindings) != 2 {
		t.Errorf("FileHistory = %+v (%v)", revs, err)
	}
}

func TestAheadBehind(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	g := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=user@example.com", "-c", "user.name=user"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		g(dir, "add", ".")
		g(dir, "commit", "-q", "-m", name)
	}
	base := t.TempDir()
	bare := filepath.Join(base, "remote.git")
	g(base, "init", "-q", "--bare", "-b", "main", bare)
	work := filepath.Join(base, "work")
	g(base, "clone", "-q", bare, work)
	g(work, "checkout", "-q", "-B", "main")
	commit(work, "a")
	g(work, "push", "-q", "origin", "main")
	other := filepath.Join(base, "other")
	g(base, "clone", "-q", bare, other)

	tests := []struct {
		name          string
		setup         func()
		branch        string
		ahead, behind int
		known         bool
	}{
		{"empty branch", func() {}, "", 0, 0, false},
		{"no tracking ref", func() {}, "nope", 0, 0, false},
		{"equal", func() {}, "main", 0, 0, true},
		{"local ahead 1", func() { commit(work, "b") }, "main", 1, 0, true},
		{"remote ahead 1 after fetch only", func() {
			g(work, "reset", "-q", "--hard", "origin/main")
			commit(other, "c")
			g(other, "push", "-q", "origin", "main")
			g(work, "fetch", "-q", "origin")
		}, "main", 0, 1, true},
		{"diverged", func() { commit(work, "d") }, "main", 1, 1, true},
	}
	for _, tt := range tests {
		tt.setup()
		ahead, behind, known, err := AheadBehind(work, "origin", tt.branch)
		if err != nil || ahead != tt.ahead || behind != tt.behind || known != tt.known {
			t.Errorf("%s: got (%d,%d,%v,%v), want (%d,%d,%v,nil)", tt.name, ahead, behind, known, err, tt.ahead, tt.behind, tt.known)
		}
	}
}

func TestIsForgeInitPath(t *testing.T) {
	for p, want := range map[string]bool{
		"README.md": true, "readme": true, "LICENSE": true, "LICENSE.txt": true,
		"COPYING": true, ".gitignore": true, ".gitattributes": true,
		"sub/README.md": false, "index.md": false, "README-old/x": false, "": false,
	} {
		if got := isForgeInitPath(p); got != want {
			t.Errorf("isForgeInitPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestForgeInitialized(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	build := func(files map[string]string, extraCommits int) string {
		dir := t.TempDir()
		if err := Init(dir); err != nil {
			t.Fatal(err)
		}
		runGit(dir, "config", "user.email", "t@example.com")
		runGit(dir, "config", "user.name", "T")
		for name, body := range files {
			full := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runGit(dir, "add", ".")
		if out, err := runGit(dir, "commit", "-m", "Initial commit"); err != nil {
			t.Fatalf("commit: %v: %s", err, out)
		}
		for i := 0; i < extraCommits; i++ {
			runGit(dir, "commit", "--allow-empty", "-m", "more")
		}
		return dir
	}
	cases := []struct {
		name  string
		files map[string]string
		extra int
		want  bool
	}{
		{"readme+license", map[string]string{"README.md": "a", "LICENSE": "b"}, 0, true},
		{"two commits", map[string]string{"README.md": "a"}, 1, false},
		{"source file", map[string]string{"src/main.go": "package main"}, 0, false},
	}
	for _, c := range cases {
		dir := build(c.files, c.extra)
		_, ok, err := ForgeInitialized(dir, "HEAD")
		if err != nil || ok != c.want {
			t.Errorf("%s: ForgeInitialized = (%v, %v), want (%v, nil)", c.name, ok, err, c.want)
		}
	}
	if _, _, err := ForgeInitialized(t.TempDir(), "HEAD"); err == nil {
		t.Error("ForgeInitialized outside a repo returned no error")
	}
}

func TestForgeBoilerplateReadme(t *testing.T) {
	fixture := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "forge-readmes", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const desc = "A short project description."
	cases := []struct {
		name, repo, text string
		want             bool
		wantDesc         string
	}{
		{"github", "kb-a", fixture("github.md"), true, desc},
		{"github title only", "kb-a", fixture("github-title-only.md"), true, ""},
		{"gitea", "kb-a", fixture("gitea.md"), true, desc},
		{"forgejo", "kb-a", fixture("forgejo.md"), true, desc},
		{"gitlab", "kb-a", fixture("gitlab.md"), true, ""},
		{"title case differs", "KB-A", fixture("gitea.md"), true, desc},
		{"title differs from the repo", "kb-b", fixture("gitea.md"), false, ""},
		{"gitlab title differs", "kb-b", fixture("gitlab.md"), false, ""},
		{"two paragraphs", "kb-a", "# kb-a\n\nOne.\n\nTwo.\n", false, ""},
		{"description and list", "kb-a", "# kb-a\n\nOne.\n- item\n", false, ""},
		{"hand-written starting with the name", "kb-a", "# kb-a\n\nNotes on how we run kb-a.\n\n## Usage\n\nRead the index.\n", false, ""},
		{"gitlab without a marker", "kb-a", strings.Replace(fixture("gitlab.md"), "## Add your files", "## Add files", 1), false, ""},
		{"gitlab without the intro", "kb-a", strings.Replace(fixture("gitlab.md"), "get started with GitLab", "start", 1), false, ""},
		{"empty", "kb-a", "\n\n", false, ""},
		{"no repo name", "", "# \n", false, ""},
	}
	for _, c := range cases {
		for variant, text := range map[string]string{
			"lf":   c.text,
			"crlf": strings.ReplaceAll(c.text, "\n", "\r\n"),
			"bom":  "\ufeff" + c.text,
		} {
			got, gotDesc := ForgeBoilerplateReadme(c.repo, text)
			if got != c.want || gotDesc != c.wantDesc {
				t.Errorf("%s/%s: ForgeBoilerplateReadme = (%v, %q), want (%v, %q)", c.name, variant, got, gotDesc, c.want, c.wantDesc)
			}
		}
	}
}

func TestForgeReadmePath(t *testing.T) {
	for _, c := range []struct {
		paths []string
		want  string
		ok    bool
	}{
		{[]string{"README.md", "LICENSE"}, "README.md", true},
		{[]string{"readme.md"}, "readme.md", true},
		{[]string{"README.rst", "LICENSE"}, "", false},
		{[]string{"README"}, "", false},
		{[]string{"README.md", "README.txt"}, "", false},
		{[]string{"README.md", "readme.md"}, "", false},
		{[]string{"LICENSE"}, "", false},
	} {
		got, ok := ForgeReadmePath(c.paths)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ForgeReadmePath(%v) = (%q, %v), want (%q, %v)", c.paths, got, ok, c.want, c.ok)
		}
	}
}

func TestRepoNameFromURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://example.com/user/kb-a.git":         "kb-a",
		"https://example.com/user/kb-a/":            "kb-a",
		"https://example.com/user/kb-a":             "kb-a",
		"ssh://git@example.com:2222/group/kb-a.git": "kb-a",
		"git@example.com:group/sub/kb-a.git":        "kb-a",
		"git@example.com:kb-a.git":                  "kb-a",
		"file:///srv/forge/kb-a.git":                "kb-a",
		`C:\forge\kb-a.git`:                         "kb-a",
	} {
		if got := RepoNameFromURL(url); got != want {
			t.Errorf("RepoNameFromURL(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestLogNameStatusAndFileHistory_Agent(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	base := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	msgs := []string{
		"concept_write: both\n\nReason: why\nAgent: client-a",
		"concept_write: agent only\n\nAgent: client-b\nAgent: client-c",
		"concept_write: neither",
	}
	for i, msg := range msgs {
		if err := os.WriteFile(filepath.Join(dir, "f.md"), []byte(fmt.Sprintf("v%d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		if err := Commit(dir, msg, "Author", "a@example.test", "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at); err != nil {
			t.Fatal(err)
		}
	}
	want := []struct{ agent, reason string }{{"", ""}, {"client-b", ""}, {"client-a", "why"}}

	commits, err := LogNameStatus(dir, base.Add(-time.Second))
	if err != nil || len(commits) != 3 {
		t.Fatalf("LogNameStatus = %d commits, err %v", len(commits), err)
	}
	for i, w := range want {
		c := commits[i]
		if c.Agent != w.agent || c.Reason != w.reason || len(c.Files) != 1 || c.Files[0].Path != "f.md" {
			t.Errorf("commit %d = agent %q reason %q files %#v, want %q / %q", i, c.Agent, c.Reason, c.Files, w.agent, w.reason)
		}
	}

	revs, err := FileHistory(dir, "f.md", 0)
	if err != nil || len(revs) != 3 {
		t.Fatalf("FileHistory = %d revisions, err %v", len(revs), err)
	}
	for i, w := range want {
		r := revs[i]
		if r.Agent != w.agent || r.Reason != w.reason || r.Path != "f.md" {
			t.Errorf("revision %d = agent %q reason %q path %q, want %q / %q", i, r.Agent, r.Reason, r.Path, w.agent, w.reason)
		}
	}
}

// The Cartographer-Token trailer (D904) is read back by both log readers, the
// last one winning, and does not displace the Reason that follows it in the
// format.
func TestLogNameStatusAndFileHistory_Token(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	base := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	msgs := []string{
		"concept_write: one\n\nReason: why\nAgent: client-a\nCartographer-Token: tok-a",
		"concept_write: two\n\nCartographer-Token: tok-b\nCartographer-Token: tok-c",
		"concept_write: none",
	}
	for i, msg := range msgs {
		if err := os.WriteFile(filepath.Join(dir, "f.md"), []byte(fmt.Sprintf("v%d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		if err := Commit(dir, msg, "Author", "a@example.test", "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at); err != nil {
			t.Fatal(err)
		}
	}
	want := []struct{ token, reason string }{{"", ""}, {"tok-c", ""}, {"tok-a", "why"}}

	commits, err := LogNameStatus(dir, base.Add(-time.Second))
	if err != nil || len(commits) != 3 {
		t.Fatalf("LogNameStatus = %d commits, err %v", len(commits), err)
	}
	revs, err := FileHistory(dir, "f.md", 0)
	if err != nil || len(revs) != 3 {
		t.Fatalf("FileHistory = %d revisions, err %v", len(revs), err)
	}
	for i, w := range want {
		if c := commits[i]; c.Token != w.token || c.Reason != w.reason || len(c.Files) != 1 {
			t.Errorf("commit %d = token %q reason %q files %d, want %q / %q", i, c.Token, c.Reason, len(c.Files), w.token, w.reason)
		}
		if r := revs[i]; r.Token != w.token || r.Reason != w.reason {
			t.Errorf("revision %d = token %q reason %q, want %q / %q", i, r.Token, r.Reason, w.token, w.reason)
		}
	}
}

// TestStashPushAllEnv_NoIdentityOnHost checks that a stash of uncommitted
// work succeeds on a host with no git identity (no user.name/user.email in
// the repo, the global config or the system config), when the caller passes
// the server identity. git stash creates commits, so without it it fails with
// "Committer identity unknown".
func TestStashPushAllEnv_NoIdentityOnHost(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}

	dir := t.TempDir()
	home := t.TempDir()
	// No identity anywhere git looks: empty home, no system config.
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "missing-gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("GIT_AUTHOR_EMAIL", "")
	t.Setenv("GIT_COMMITTER_NAME", "")
	t.Setenv("GIT_COMMITTER_EMAIL", "")
	t.Setenv("EMAIL", "")
	t.Setenv("USER", "")
	t.Setenv("USERNAME", "")

	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	ident := []string{"GIT_AUTHOR_NAME=Server", "GIT_AUTHOR_EMAIL=server@wiki.local",
		"GIT_COMMITTER_NAME=Server", "GIT_COMMITTER_EMAIL=server@wiki.local"}
	f := filepath.Join(dir, "index.md")
	if err := os.WriteFile(f, []byte("# Index\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := Commit(dir, "init", "Server", "server@wiki.local", ident...); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Uncommitted work, tracked and untracked.
	if err := os.WriteFile(f, []byte("# Index\nchanged\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.md"), []byte("new\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := StashPushAllEnv(dir, ident...); err != nil {
		t.Fatalf("StashPushAllEnv with server identity: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.md")); !os.IsNotExist(err) {
		t.Fatalf("untracked file should be stashed away, stat err = %v", err)
	}
	if err := StashPop(dir); err != nil {
		t.Fatalf("StashPop: %v", err)
	}
	if got, _ := os.ReadFile(f); string(got) != "# Index\nchanged\n" {
		t.Fatalf("restored index.md = %q", got)
	}
}

func TestValidateRemote(t *testing.T) {
	ok := []string{
		"git@forge.example.com:team/kb.git",
		"ssh://git@forge.example.com:2222/team/kb.git",
		"https://forge.example.com/team/kb.git",
		"HTTP://forge.example.com/team/kb.git",
		"git://forge.example.com/team/kb.git",
		"file:///srv/kb.git",
		"git@[::1]:repo.git",
		"ssh://[::1]/x",
		"/srv/kb.git",
		"./relative/kb.git",
	}
	for _, r := range ok {
		if err := ValidateRemote(r); err != nil {
			t.Errorf("ValidateRemote(%q) = %v, want nil", r, err)
		}
	}
	bad := []string{
		"", "-oProxyCommand=x", "--upload-pack=x", "ext::sh -c id", "fd::3", "[::1]::x",
		"http::https://example.com/r", "ftp://h/r", "rsync://h/r", "https://h/r\nx",
	}
	for _, r := range bad {
		if err := ValidateRemote(r); err == nil {
			t.Errorf("ValidateRemote(%q) = nil, want an error", r)
		}
	}
}

func TestRemoteHelpersAreRefused(t *testing.T) {
	if !hasGit() {
		t.Skip("git not available")
	}
	marker := filepath.Join(t.TempDir(), "pwned")
	helper := "ext::touch " + marker

	if err := Clone(context.Background(), helper, filepath.Join(t.TempDir(), "c")); err == nil {
		t.Error("Clone accepted a transport helper")
	}
	if _, err := ProbeRemoteContent(context.Background(), helper); err == nil {
		t.Error("ProbeRemoteContent accepted a transport helper")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the transport helper ran")
	}

	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if err := AddRemote(dir, "origin", "--upload-pack=x"); err == nil {
		t.Error("AddRemote accepted an option-like URL")
	}
	if out, _ := exec.Command("git", "-C", dir, "config", "--get-regexp", `^remote\.`).Output(); len(out) != 0 {
		t.Errorf("a remote was configured: %s", out)
	}
	// Pins that this git accepts "--" in "remote add" for a valid URL.
	if err := AddRemote(dir, "origin", "https://forge.example.com/team/kb.git"); err != nil {
		t.Errorf("AddRemote with a valid URL: %v", err)
	}
}

func TestCloneEnv_AllowProtocol(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	os.Unsetenv("GIT_ALLOW_PROTOCOL")
	if env := cloneEnv("/srv/kb.git", nil); !hasEnv(env, "GIT_ALLOW_PROTOCOL") {
		t.Error("GIT_ALLOW_PROTOCOL must be set when nobody provided one")
	}
	env := cloneEnv("/srv/kb.git", []string{"GIT_ALLOW_PROTOCOL=file"})
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("caller's GIT_ALLOW_PROTOCOL must be kept alone, got %d entries", n)
	}
}

func TestRemoteRemedy_PerForgePhrase(t *testing.T) {
	const notFound = "the remote repository does not exist or this account cannot see it"
	for _, out := range []string{
		"remote: Repository not found.\nfatal: repository 'x' not found",
		"remote: The project you were looking for could not be found or you don't have permission to view it.\nfatal: Could not read from remote repository.",
	} {
		if got := remoteRemedy(out); got != notFound {
			t.Errorf("remoteRemedy(%q) = %q, want %q", out, got, notFound)
		}
	}
}

func TestProbeRemoteContent(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	ctx := context.Background()
	mk := func(files map[string]string, commits int) string {
		src := t.TempDir()
		if err := Init(src); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < commits; i++ {
			for name, body := range files {
				if err := os.WriteFile(filepath.Join(src, name), []byte(body+string(rune('a'+i))), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := Commit(src, "c", "t", "t@example.com"); err != nil {
				t.Fatal(err)
			}
		}
		return src
	}
	empty := filepath.Join(t.TempDir(), "empty.git")
	if out, err := exec.Command("git", "init", "--bare", empty).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cases := []struct {
		name string
		repo string
		want RemoteProbe
	}{
		{"empty", empty, RemoteProbe{}},
		{"forge initial commit", mk(map[string]string{"README.md": "x", ".gitignore": "x"}, 1), RemoteProbe{HasRefs: true, ForgeInit: true}},
		{"forge files but history", mk(map[string]string{"README.md": "x"}, 2), RemoteProbe{HasRefs: true}},
		{"one commit with content", mk(map[string]string{"a.md": "x"}, 1), RemoteProbe{HasRefs: true}},
	}
	for _, c := range cases {
		got, err := ProbeRemoteContent(ctx, c.repo)
		if err != nil || got != c.want {
			t.Errorf("%s: ProbeRemoteContent = (%+v, %v), want %+v", c.name, got, err, c.want)
		}
	}
	two := mk(map[string]string{"README.md": "x"}, 1)
	if out, err := exec.Command("git", "-C", two, "branch", "other").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got, err := ProbeRemoteContent(ctx, two); err != nil || got != (RemoteProbe{HasRefs: true}) {
		t.Errorf("two branches = (%+v, %v), want refs only", got, err)
	}
}

// Ancestors answers for the commits of the given paths only, and a rev named
// like a file in the repository root is not ambiguous.
func TestAncestors(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2024, time.March, 1, 10, 0, 0, 0, time.UTC)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("page.md", "one\n")
	commitAt(t, dir, "c1", base)
	first, _ := HeadSHA(dir)
	write("page.md", "two\n")
	write("other.md", "x\n")
	commitAt(t, dir, "c2", base.Add(time.Hour))
	second, _ := HeadSHA(dir)
	write("other.md", "y\n")
	commitAt(t, dir, "c3", base.Add(2*time.Hour))
	third, _ := HeadSHA(dir)

	// A branch and a file with one name: the rev must resolve as the branch.
	if out, err := runGit(dir, "branch", "shared", first); err != nil {
		t.Fatalf("branch: %v %s", err, out)
	}
	write("shared", "a file\n")

	set, err := Ancestors(dir, "shared", []string{"page.md"})
	if err != nil {
		t.Fatalf("Ancestors with a file named like the rev: %v", err)
	}
	if len(set) != 1 || !set[first] {
		t.Fatalf("set = %v, want only %s", set, first)
	}
	set, err = Ancestors(dir, third, []string{"page.md"})
	if err != nil || len(set) != 2 || !set[first] || !set[second] {
		t.Fatalf("set = %v, err = %v: want the two commits touching page.md", set, err)
	}
	if set[third] {
		t.Error("a commit that does not touch the paths is outside the bounded set")
	}
	if _, err := Ancestors(dir, "deadbeefdeadbeef", []string{"page.md"}); err == nil {
		t.Error("an unknown rev must be an error")
	}
}

// The commands run in an anonymous clone afterwards must not read the operator's
// git config either, on a git older than 2.32 too: HOME and XDG_CONFIG_HOME are
// redirected (D1262).
func TestAnonymousReadEnvHidesTheOperatorsConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[operator]\n\tsecret = yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-qm", "one")

	empty := t.TempDir()
	env := AnonymousReadEnv(empty)
	// The older-git case: the variable that only git 2.32+ honours is not what protects.
	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, "GIT_CONFIG_GLOBAL=") })
	if out, err := runGitEnv(dir, nil, "config", "--get", "operator.secret"); err != nil || strings.TrimSpace(out) != "yes" {
		t.Fatalf("setup: the operator's config is not read without the env: %q %v", out, err)
	}
	if out, err := runGitEnv(dir, env, "config", "--get", "operator.secret"); err == nil {
		t.Fatalf("the operator's config was read under AnonymousReadEnv: %q", out)
	}
	// The four reads accept the env and still work.
	head, err := HeadSHA(dir, env...)
	if err != nil || len(head) < 40 {
		t.Fatalf("HeadSHA: %q %v", head, err)
	}
	if ok, err := IsAncestor(dir, head, head, env...); err != nil || !ok {
		t.Fatalf("IsAncestor: %v %v", ok, err)
	}
	if b, err := TreeBlobs(dir, head, env...); err != nil || len(b) != 1 || b[0].Path != "a.md" {
		t.Fatalf("TreeBlobs: %v %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "-qam", "two")
	head2, _ := HeadSHA(dir, env...)
	if d, err := DiffTree(dir, head, head2, env...); err != nil || len(d) != 1 || d[0].Status != "M" {
		t.Fatalf("DiffTree: %v %v", d, err)
	}
}

func TestRemoveRemote_DropsTheRemoteAndItsTracking(t *testing.T) {
	if !hasGit() {
		t.Skip("git not available")
	}
	origin := filepath.Join(t.TempDir(), "origin.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", DefaultBranch, origin).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	work := t.TempDir()
	if err := Init(work); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Commit(work, "seed", "T", "t@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := AddRemote(work, "origin", origin); err != nil {
		t.Fatal(err)
	}
	if err := PushSetUpstream(work, "origin", DefaultBranch); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRemote(work, "origin"); err != nil {
		t.Fatalf("RemoveRemote: %v", err)
	}
	if _, err := RemoteURL(work, "origin"); err == nil {
		t.Error("origin is still configured")
	}
	if out, _ := runGit(work, "for-each-ref", "refs/remotes"); strings.TrimSpace(out) != "" {
		t.Errorf("remote-tracking refs left: %q", out)
	}
	if err := RemoveRemote(work, "origin"); err == nil {
		t.Error("removing a missing remote succeeded")
	}
}

func TestMoveRenames(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := MoveRenames(dir, 10); err != nil || len(got) != 0 {
		t.Fatalf("no commit: %v, %v", got, err)
	}
	if got, err := MoveRenames(t.TempDir(), 10); err != nil || len(got) != 0 {
		t.Fatalf("no repository: %v, %v", got, err)
	}
	write := func(rel string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("a body long enough for git to see the rename of "+rel+"\nsecond line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mv := func(from, to, subject string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, to)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
			t.Fatal(err)
		}
		if err := Commit(dir, subject, "user", "user@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"a", "b", "c", "d"} {
		write("data/ops/" + f + ".md")
	}
	write("data/ops/dossier/index.md")
	if err := Commit(dir, "setup", "user", "user@example.test"); err != nil {
		t.Fatal(err)
	}
	mv("data/ops/a.md", "data/ops/a2.md", "concept_move: ops/a")
	mv("data/ops/b.md", "data/ops/b2.md", "manual rename")
	mv("data/ops/c.md", "data/ops/c2.md", "concept_archive: ops/c -> ops/c2")
	mv("data/ops/dossier/index.md", "data/ops/folder/index.md", "kb_repair: nonslug_file_name")
	mv("data/ops/d.md", "data/ops/d2.md", "concept_move: ops/d")
	write("data/ops/e.md")
	if err := Commit(dir, "setup e", "user", "user@example.test"); err != nil {
		t.Fatal(err)
	}
	// Near-miss subjects are no recorded move: the server writes "<tool>" or "<tool>: ...".
	mv("data/ops/e.md", "data/ops/e2.md", "concept_moveX: ops/e")
	write("data/ops/f.md")
	if err := Commit(dir, "setup f", "user", "user@example.test"); err != nil {
		t.Fatal(err)
	}
	mv("data/ops/f.md", "data/ops/f2.md", "kb_repair_all")

	got, err := MoveRenames(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	var pairs []string
	for _, r := range got {
		pairs = append(pairs, r.OldPath+">"+r.Path)
	}
	want := []string{"data/ops/a.md>data/ops/a2.md", "data/ops/c.md>data/ops/c2.md", "data/ops/dossier/index.md>data/ops/folder/index.md", "data/ops/d.md>data/ops/d2.md"}
	if !slices.Equal(pairs, want) {
		t.Fatalf("oldest first, move subjects only: %v, want %v", pairs, want)
	}
	if got[0].SHA == "" || got[0].Subject != "concept_move: ops/a" || got[0].At.IsZero() {
		t.Errorf("rename fields: %+v", got[0])
	}
	// -n counts rename commits: the two near-miss commits are the newest, so
	// they take the budget and the two before them are the answer.
	got, err = MoveRenames(dir, 4)
	if err != nil || len(got) != 2 || got[0].OldPath != "data/ops/dossier/index.md" {
		t.Fatalf("limit 4: %+v, %v", got, err)
	}
	// The walk is bounded on commits: with a 3-commit window only the
	// near-miss renames and setup are seen.
	old := MoveWalkCommits
	MoveWalkCommits = 3
	defer func() { MoveWalkCommits = old }()
	got, err = MoveRenames(dir, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("window 3: %+v, %v", got, err)
	}
}

func TestMoveRenamesSince(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	commit := func(subject string) string {
		if err := Commit(dir, subject, "user", "user@example.test"); err != nil {
			t.Fatal(err)
		}
		sha, _ := HeadSHA(dir)
		return sha
	}
	put := func(rel string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("a body long enough for git to see the rename of "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("data/a.md")
	put("data/x.md")
	base := commit("setup")
	if err := os.Rename(filepath.Join(dir, "data/a.md"), filepath.Join(dir, "data/b.md")); err != nil {
		t.Fatal(err)
	}
	first := commit("concept_move: a")
	if err := os.Rename(filepath.Join(dir, "data/x.md"), filepath.Join(dir, "data/y.md")); err != nil {
		t.Fatal(err)
	}
	commit("concept_move: x")

	got, ok, err := MoveRenamesSince(dir, first, 10)
	if err != nil || !ok || len(got) != 1 || got[0].OldPath != "data/x.md" {
		t.Fatalf("since first: %+v ok=%v %v", got, ok, err)
	}
	if got, ok, _ := MoveRenamesSince(dir, base, 10); !ok || len(got) != 2 {
		t.Fatalf("since base: %+v ok=%v", got, ok)
	}
	// A commit that is not an ancestor of HEAD (a rewrite) is no incremental answer.
	if _, err := runGit(dir, "reset", "--hard", base); err != nil {
		t.Fatal(err)
	}
	put("data/z.md")
	commit("other work")
	if _, ok, _ := MoveRenamesSince(dir, first, 10); ok {
		t.Error("a non-ancestor answered incrementally")
	}
	if _, ok, _ := MoveRenamesSince(dir, "0000000000000000000000000000000000000000", 10); ok {
		t.Error("an unknown commit answered incrementally")
	}
	// More commits than the window since the cached one: read it all again.
	old := MoveWalkCommits
	MoveWalkCommits = 0
	defer func() { MoveWalkCommits = old }()
	if _, ok, _ := MoveRenamesSince(dir, base, 10); ok {
		t.Error("a range past the window answered incrementally")
	}
}

// Identical pages moved in one commit are paired by git, not by the server: the
// pairing may be crosswise. The documented behaviour is that the sources and
// the targets are right and the pairing is git's.
func TestMoveRenames_IdenticalPagesPairingIsGits(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	same := []byte("the very same body in both pages, long enough to be detected\n")
	_ = os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	for _, n := range []string{"a", "c"} {
		if err := os.WriteFile(filepath.Join(dir, "data", n+".md"), same, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Commit(dir, "setup", "user", "user@example.test"); err != nil {
		t.Fatal(err)
	}
	_ = os.Rename(filepath.Join(dir, "data/a.md"), filepath.Join(dir, "data/d.md"))
	_ = os.Rename(filepath.Join(dir, "data/c.md"), filepath.Join(dir, "data/b.md"))
	if err := Commit(dir, "concept_move", "user", "user@example.test"); err != nil {
		t.Fatal(err)
	}
	got, err := MoveRenames(dir, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	froms, tos := []string{got[0].OldPath, got[1].OldPath}, []string{got[0].Path, got[1].Path}
	slices.Sort(froms)
	slices.Sort(tos)
	if !slices.Equal(froms, []string{"data/a.md", "data/c.md"}) || !slices.Equal(tos, []string{"data/b.md", "data/d.md"}) {
		t.Fatalf("sources %v targets %v", froms, tos)
	}
	// Which source went to which target is git's pairing (a->d and c->b, or crosswise): not pinned.
}

func TestLogNameStatusRange(t *testing.T) {
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q", "-b", "main")
	mustGit(t, dir, "config", "user.name", "Tester")
	mustGit(t, dir, "config", "user.email", "tester@example.test")
	var shas []string
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustGit(t, dir, "add", "-A")
		mustGit(t, dir, "commit", "-q", "-m", "add "+name)
		sha, err := HeadSHA(dir)
		if err != nil {
			t.Fatal(err)
		}
		shas = append(shas, sha)
	}

	got, head, err := LogNameStatusRange(dir, shas[0])
	if err != nil {
		t.Fatal(err)
	}
	if head != shas[2] {
		t.Fatalf("range head = %s, want the end of the range %s", head, shas[2])
	}
	if len(got) != 2 || got[0].SHA != shas[2] || got[1].SHA != shas[1] || got[0].Files[0].Path != "c.md" {
		t.Fatalf("range = %+v", got)
	}

	if at, err := CommitTime(dir, shas[0]); err != nil || at.IsZero() {
		t.Fatalf("CommitTime = %v, %v", at, err)
	}
	if _, err := CommitTime(dir, "HEAD"); !errors.Is(err, ErrUnknownRev) {
		t.Errorf("CommitTime(HEAD) err = %v", err)
	}

	if got, _, err := LogNameStatusRange(dir, shas[2]); err != nil || len(got) != 0 {
		t.Fatalf("empty range = %+v, %v", got, err)
	}

	for _, bad := range []string{
		"", "HEAD", "main", "--all", "-n1", shas[0][:12], strings.ToUpper(shas[0]),
		shas[0] + "..HEAD", strings.Repeat("0", 40),
	} {
		if _, _, err := LogNameStatusRange(dir, bad); !errors.Is(err, ErrUnknownRev) {
			t.Errorf("from %q: err = %v, want ErrUnknownRev", bad, err)
		}
	}
	if _, _, err := LogNameStatusRange(t.TempDir(), shas[0]); !errors.Is(err, ErrUnknownRev) {
		t.Errorf("not a repository: err = %v", err)
	}

	old := MaxRangeCommits
	MaxRangeCommits = 1
	_, _, err = LogNameStatusRange(dir, shas[0])
	MaxRangeCommits = old
	if !errors.Is(err, ErrRangeTooLarge) {
		t.Errorf("over the cap: err = %v", err)
	}

	// An annotated tag's own object name peels to its commit: the range and the
	// commit time use the commit, and no error carries the tag's message.
	mustGit(t, dir, "tag", "-a", "-m", "tag message secret", "v1", shas[0])
	tagSHA, err := runGit(dir, "rev-parse", "v1")
	if err != nil {
		t.Fatal(err)
	}
	tagSHA = strings.TrimSpace(tagSHA)
	if tagSHA == shas[0] {
		t.Fatal("tag is not annotated")
	}
	if got, _, err := LogNameStatusRange(dir, tagSHA); err != nil || len(got) != 2 {
		t.Errorf("range from a tag = %d commits, %v", len(got), err)
	}
	atTag, err := CommitTime(dir, tagSHA)
	atCommit, _ := CommitTime(dir, shas[0])
	if err != nil || !atTag.Equal(atCommit) {
		t.Errorf("CommitTime(tag) = %v, %v; want %v", atTag, err, atCommit)
	}
	if blob, err := runGit(dir, "rev-parse", shas[0]+"^{tree}"); err == nil {
		if _, err := CommitTime(dir, strings.TrimSpace(blob)); !errors.Is(err, ErrUnknownRev) {
			t.Errorf("CommitTime(tree) = %v", err)
		}
	}

	// LogNameStatusAt returns the head its commits end at.
	if got, head, err := LogNameStatusAt(dir, time.Now().Add(-time.Hour)); err != nil || head != shas[2] || len(got) != 3 {
		t.Errorf("LogNameStatusAt = %d commits, head %s, %v", len(got), head, err)
	}
	if got, head, err := LogNameStatusAt(t.TempDir(), time.Now()); err != nil || head != "" || len(got) != 0 {
		t.Errorf("LogNameStatusAt(no repo) = %v, %q, %v", got, head, err)
	}

	// After a reset --hard the dropped commit exists but is no ancestor of HEAD.
	mustGit(t, dir, "reset", "-q", "--hard", shas[0])
	if _, _, err := LogNameStatusRange(dir, shas[2]); !errors.Is(err, ErrUnknownRev) {
		t.Errorf("sha off the history: err = %v", err)
	}
}

func TestLogNameStatusHeadErrors(t *testing.T) {
	unborn := t.TempDir()
	mustGit(t, unborn, "init", "-q", "-b", "main")
	if got, head, err := LogNameStatusAt(unborn, time.Now().Add(-time.Hour)); err != nil || head != "" || len(got) != 0 {
		t.Errorf("unborn LogNameStatusAt = %v, %q, %v; want empty and no error", got, head, err)
	}
	if _, _, err := LogNameStatusRange(unborn, strings.Repeat("a", 40)); !errors.Is(err, ErrUnknownRev) {
		t.Errorf("unborn LogNameStatusRange err = %v, want ErrUnknownRev", err)
	}

	// A detached HEAD naming an object that does not exist is a failure to read
	// HEAD, not an empty history.
	broken := t.TempDir()
	mustGit(t, broken, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(broken, ".git", "HEAD"), []byte(strings.Repeat("b", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LogNameStatusAt(broken, time.Now().Add(-time.Hour)); err == nil {
		t.Error("corrupt HEAD: LogNameStatusAt returned no error")
	}
	if _, _, err := LogNameStatusRange(broken, strings.Repeat("a", 40)); err == nil || errors.Is(err, ErrUnknownRev) {
		t.Errorf("corrupt HEAD: LogNameStatusRange err = %v, want a non-ErrUnknownRev error", err)
	}
}

// AC-surveyor-run-commit-5: the Surveyor-Run trailer is read back with the last
// value winning (the server appends its own last, so a forged first one cannot
// win), "" without one, and it does not displace the Reason that follows it in
// the format.
func TestLogNameStatusSurveyorRunLastWins(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH, skipping gitx tests")
	}
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init: %v", err)
	}
	base := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	msgs := []string{
		"concept_write: one\n\nReason: why\nSurveyor-Run: rep-1-1\nCartographer-Token: tok",
		"concept_write: two\n\nSurveyor-Run: forged\nSurveyor-Run: rep-1-2",
		"concept_write: none",
		"concept_write: no trailer paragraph\n\nbody text only",
	}
	for i, msg := range msgs {
		if err := os.WriteFile(filepath.Join(dir, "f.md"), []byte(fmt.Sprintf("v%d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		if err := Commit(dir, msg, "Author", "a@example.test", "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at); err != nil {
			t.Fatal(err)
		}
	}
	commits, err := LogNameStatus(dir, base.Add(-time.Second))
	if err != nil || len(commits) != 4 {
		t.Fatalf("LogNameStatus = %d commits, err %v", len(commits), err)
	}
	want := []struct{ run, reason, token string }{{"", "", ""}, {"", "", ""}, {"rep-1-2", "", ""}, {"rep-1-1", "why", "tok"}}
	for i, w := range want {
		if c := commits[i]; c.SurveyorRun != w.run || c.Reason != w.reason || c.Token != w.token || len(c.Files) != 1 {
			t.Errorf("commit %d = run %q reason %q token %q files %d, want %q / %q / %q", i, c.SurveyorRun, c.Reason, c.Token, len(c.Files), w.run, w.reason, w.token)
		}
	}
}

func TestUncommittable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Skipf("git init: %v\n%s", err, out)
	}
	for name, content := range map[string]string{".gitignore": "*.tmp\n!kept.tmp\n", "tracked.tmp": "x\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", dir, "add", "-f", "tracked.tmp").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	got, err := Uncommittable(dir, []string{"tracked.tmp", "kept.tmp", "plain.md", "new one.tmp"})
	if err != nil {
		t.Fatal(err)
	}
	want := []IgnoredPath{{Path: "new one.tmp", Source: ".gitignore", Line: "1", Pattern: "*.tmp"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Uncommittable = %+v, want %+v", got, want)
	}
}
