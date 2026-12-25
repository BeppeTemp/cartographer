package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// offline is a KB with writes its remote has not seen.
type offline struct{ divergedPages }

// newOffline seeds base on both sides, pushes remote's files (and removals, ""
// content) from another clone, then commits each of local as its own write.
func newOffline(t *testing.T, base, remote map[string]string, local ...map[string]string) offline {
	t.Helper()
	k, bare := setupGitKBWithRemote(t)
	k.SyncInWindow = 0
	write := func(dir string, files map[string]string) {
		t.Helper()
		for rel, content := range files {
			abs := filepath.Join(dir, filepath.FromSlash(rel))
			if content == "" {
				if err := os.Remove(abs); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	commit := func() {
		t.Helper()
		if _, err := k.CommitOpAs("local write", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	write(k.Root, base)
	commit()
	if err := k.SyncOut(); err != nil {
		t.Fatal(err)
	}
	branch, _ := gitx.Branch(k.Root)
	d := offline{divergedPages{k: k, bare: bare, branch: branch}}
	clone := filepath.Join(t.TempDir(), "clone")
	d.git(t, bare, "clone", "-q", "-b", branch, bare, clone)
	write(clone, remote)
	d.git(t, clone, "add", "-A")
	d.git(t, clone, "commit", "-q", "-m", "remote writes")
	d.git(t, clone, "push", "-q", "origin", branch)
	for _, files := range local {
		write(k.Root, files)
		commit()
	}
	return d
}

func (d offline) open(t *testing.T) string {
	t.Helper()
	cs, err := d.k.ListConflicts()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range cs {
		paths = append(paths, c.Path)
	}
	slices.Sort(paths)
	return strings.Join(paths, " ")
}

// apply resolves path (a page or artifact) with strategy, edit writing
// "edited", and returns the answer.
func (d offline) apply(t *testing.T, path, strategy string) string {
	t.Helper()
	id := path
	if page, ok := kb.GitPathToConceptID(path); ok {
		id = page
	}
	args := map[string]string{"concept_id": id, "strategy": strategy}
	if strategy == "edit" {
		args["body"] = pageText("edited")
	}
	raw, _ := json.Marshal(args)
	r, err := toolGitConflictResolve(d.k).Handler(authLocalContext(), raw)
	if err != nil || r.IsError {
		t.Fatalf("resolve %s: %+v, %v", path, r, err)
	}
	return r.Content[0].Text
}

var strategyLine = map[string]string{"ours": "local", "theirs": "remote", "edit": "edited"}

const gammaFile, artFile = "data/notes/gamma.md", "instructions.md"

func pages(first string, files ...string) map[string]string {
	m := map[string]string{}
	for _, f := range files {
		m[f] = pageText(first)
	}
	return m
}

// #2924: git stops at the first local commit that conflicts, so the files of
// the later ones were never registered and no resolution could finish.
func TestOfflineConflicts_EveryFileIsRegisteredAtOnce(t *testing.T) {
	t.Parallel()
	for name, files := range map[string][]string{
		"two pages":         {alphaFile, betaFile},
		"page and artifact": {alphaFile, artFile},
		"three commits":     {alphaFile, betaFile, gammaFile},
		"one page twice":    {alphaFile, alphaFile},
	} {
		for _, variant := range []string{"in order ours", "reversed theirs", "reversed edit"} {
			strategy := variant[strings.LastIndex(variant, " ")+1:]
			t.Run(name+" "+variant, func(t *testing.T) {
				t.Parallel()
				var local []map[string]string
				seen := map[string]bool{}
				var want []string
				for i, f := range files {
					if seen[f] {
						local = append(local, map[string]string{f: pageText("local", "second write")})
						continue
					}
					seen[f] = true
					want = append(want, f)
					local = append(local, pages("local", files[i]))
				}
				d := newOffline(t, pages("base", want...), pages("remote", want...), local...)
				d.detect(t)
				slices.Sort(want)
				if got := d.open(t); got != strings.Join(want, " ") {
					t.Fatalf("registry = %q, want %v", got, want)
				}
				// The edit of an artifact does not exist.
				order := slices.Clone(want)
				if strings.HasPrefix(variant, "reversed") {
					slices.Reverse(order)
				}
				for _, f := range order {
					s := strategy
					if f == artFile && s == "edit" {
						s = "ours"
					}
					d.apply(t, f, s)
				}
				if got := d.open(t); got != "" {
					t.Fatalf("still open: %s", got)
				}
				for _, f := range want {
					line := strategyLine[strategy]
					if f == artFile && strategy == "edit" {
						line = "local"
					}
					d.pushed(t, f, line)
				}
			})
		}
	}
}

// A stop on a reserved file registers the page a later commit conflicts on.
// AC-conflict-resolution-finishes-2
func TestOfflineConflicts_AReservedStopRegistersThePageOfALaterCommit(t *testing.T) {
	t.Parallel()
	const mapFile, page = "data/ops/_map.md", "data/ops/runbook.md"
	mapText := func(title string) string {
		return "---\ntype: Map\nkind: map\ntitle: " + title + "\n---\n# ops\n"
	}
	d := newOffline(t,
		map[string]string{mapFile: mapText("ops"), page: pageText("base")},
		map[string]string{mapFile: mapText("remote"), page: pageText("remote")},
		map[string]string{mapFile: mapText("local")},
		map[string]string{page: pageText("local")})
	d.detect(t)
	if got := d.open(t); got != page {
		t.Fatalf("registry = %q, want %q", got, page)
	}
	d.apply(t, page, "ours")
	if got := d.open(t); got != "" {
		t.Fatalf("still open: %s", got)
	}
	d.pushed(t, page, "local")
}

// The registry survives a restart, and the remote may move between the two
// resolutions.
func TestOfflineConflicts_RestartAndAMovingRemote(t *testing.T) {
	t.Parallel()
	d := newOffline(t, pages("base", alphaFile, betaFile), pages("remote", alphaFile, betaFile),
		pages("local", alphaFile), pages("local", betaFile))
	d.detect(t)
	d.apply(t, alphaFile, "ours")
	k, err := kb.Open(d.k.Root)
	if err != nil {
		t.Fatal(err)
	}
	k.SyncInWindow = 0
	d.k = k
	pushRemoteFile(t, d.bare, d.branch, betaFile, pageText("remote two"), "remote moves beta")
	// The sync before the merge finds the newer beta and asks it again.
	if answer := d.apply(t, betaFile, "ours"); !strings.Contains(answer, "was dropped because one of its versions changed") {
		t.Fatalf("answer = %q", answer)
	}
	if answer := d.apply(t, betaFile, "ours"); !strings.Contains(answer, "Resolved and merged 2") {
		t.Fatalf("answer = %q", answer)
	}
	d.pushed(t, alphaFile, "local")
}

// A git with no merge-tree: the second file is registered when the merge meets
// it, the recorded resolution stands. Not parallel: it changes PATH.
func TestOfflineConflicts_WithoutMergeTreeTheFinalizeRegisters(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	shim := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = merge-tree ] && exit 129; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := newOffline(t, pages("base", alphaFile, betaFile), pages("remote", alphaFile, betaFile),
		pages("local", alphaFile), pages("local", betaFile))
	d.detect(t)
	if got := d.open(t); got != alphaFile {
		t.Fatalf("registry = %q", got)
	}
	answer := d.apply(t, alphaFile, "ours")
	for _, want := range []string{"Nothing is merged yet", betaFile, "1 conflict(s) still pending"} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer = %q, want %q", answer, want)
		}
	}
	d.detect(t) // the registered pages keep their entries across a sync
	if got := d.open(t); got != alphaFile+" "+betaFile {
		t.Fatalf("registry = %q", got)
	}
	d.apply(t, betaFile, "theirs")
	d.pushed(t, alphaFile, "local")
	d.pushed(t, betaFile, "remote")
}

// #2925: a resolution that ends with the page gone left its line in the curated
// index, which the merge puts back from the other side.
func TestOfflineConflicts_ADeletedPageLeavesTheCuratedIndex(t *testing.T) {
	t.Parallel()
	const index, gone, added, mapFile = "data/notes/index.md", "data/notes/delme.md", "data/notes/new.md", "data/notes/_map.md"
	head := "---\ntype: Index\ntitle: notes\n---\n# notes\n\n"
	a, del, n, filler := "- [A](alpha.md)\n", "- [D](delme.md)\n", "- [N](new.md)\n", "\nprose\n\nmore prose\n\n"
	base := func(idx string) map[string]string {
		m := pages("base", alphaFile, gone)
		m[index] = head + idx
		m[mapFile] = "---\ntype: Map\nkind: map\ntitle: notes\n---\n# notes\n"
		return m
	}
	for name, tc := range map[string]struct {
		base, ourIndex, theirIndex, strategy string
	}{
		// The two sides touch the same lines: the index is reconciled by union.
		"ours, index reconciled":   {a + del, a, a + del + n, "ours"},
		"theirs, index reconciled": {a + del, a + del + n, a, "theirs"},
		// Only the other side touches the index, which merges by itself and
		// still lists the page the deleting side removed without unlisting it.
		"ours, index merged":   {del + filler + a, del + filler + a, del + filler + a + n, "ours"},
		"theirs, index merged": {del + filler + a, del + filler + a + n, del + filler + a, "theirs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deleting := map[string]string{gone: "", index: head + tc.ourIndex}
			changing := map[string]string{gone: pageText("changed"), index: head + tc.theirIndex, added: pageText("new")}
			local, remote := deleting, changing
			if tc.strategy == "theirs" {
				local, remote = changing, deleting
			}
			d := newOffline(t, base(tc.base), remote, local)
			d.detect(t)
			answer := d.apply(t, gone, tc.strategy)
			if strings.Contains(answer, "broken_link") {
				t.Fatalf("answer = %q", answer)
			}
			idx, err := gitx.ShowFile(d.bare, d.branch, index)
			if err != nil || strings.Contains(idx, "delme") || !strings.Contains(idx, "new.md") {
				t.Fatalf("index = %q, %v", idx, err)
			}
			d.clean(t)
		})
	}
}

const (
	expFile, idxFile, delFile, mapDesc = "data/notes/alpha/index.md", "data/notes/index.md", "data/notes/delme.md", "data/notes/_map.md"

	notesMap   = "---\ntype: Map\nkind: map\ntitle: notes\n---\n# notes\n"
	notesIndex = "---\ntype: Index\ntitle: notes\n---\n# notes\n\n"
)

// A page expanded here and edited there, resolved as the deletion of the flat
// file, still exists: its index line stays and no marker is left on it.
func TestOfflineConflicts_AnExpandedPageIsStillThere(t *testing.T) {
	t.Parallel()
	expanded := "---\ntype: Note\ntitle: Q\n---\nsomething\n\nentirely\n\ndifferent\n\nfrom\n\nbefore\n"
	d := newOffline(t,
		map[string]string{alphaFile: pageText("base"), mapDesc: notesMap, idxFile: notesIndex + "- [A](alpha.md)\n"},
		map[string]string{alphaFile: pageText("remote")},
		map[string]string{alphaFile: "", expFile: expanded})
	d.detect(t)
	d.apply(t, alphaFile, "ours")
	if idx := d.read(t, idxFile); !strings.Contains(idx, "alpha.md") {
		t.Fatalf("index = %q", idx)
	}
	if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v", res)
	}
	flushPendingPush(d.k, "test")
	for _, ref := range []string{"HEAD"} {
		got, err := gitx.ShowFile(d.k.Root, ref, expFile)
		if err != nil || strings.Contains(got, "degraded") {
			t.Fatalf("%s %s = %q, %v", ref, expFile, got, err)
		}
	}
	d.clean(t)
}

// A curated index the operator wrote and git does not track is left alone.
func TestOfflineConflicts_AnUntrackedIndexIsNotCommitted(t *testing.T) {
	t.Parallel()
	d := newOffline(t,
		map[string]string{delFile: pageText("base"), mapDesc: notesMap},
		map[string]string{delFile: pageText("remote")},
		map[string]string{delFile: ""})
	d.detect(t)
	hand := notesIndex + "- [D](delme.md)\nby hand\n"
	d.put(t, d.k.Root, idxFile, hand)
	answer := d.apply(t, delFile, "ours")
	if !strings.Contains(answer, "not tracked by git") {
		t.Fatalf("answer = %q", answer)
	}
	if _, exists, err := gitx.ShowFileIfExists(d.bare, d.branch, idxFile); err != nil || exists {
		t.Fatalf("the index was pushed: %v, %v", exists, err)
	}
	if got := d.read(t, idxFile); got != hand {
		t.Fatalf("index = %q", got)
	}
}

// A file/directory conflict has no entry: the answer's own steps, run as
// printed, end it.
func TestOfflineConflicts_TheOperatorStepsWork(t *testing.T) {
	t.Parallel()
	d := newOffline(t, pages("base", alphaFile), map[string]string{alphaFile: pageText("remote"), "thing/inner.txt": "remote\n"},
		pages("local", alphaFile), map[string]string{"thing": "local\n"})
	d.detect(t)
	raw, _ := json.Marshal(map[string]string{"concept_id": "notes/alpha", "strategy": "ours"})
	r, err := toolGitConflictResolve(d.k).Handler(authLocalContext(), raw)
	if err != nil || !r.IsError {
		t.Fatalf("result = %+v, %v", r, err)
	}
	answer := r.Content[0].Text
	step := regexp.MustCompile("`git merge ([0-9a-f]+)`").FindStringSubmatch(answer)
	if step == nil {
		t.Fatalf("answer = %q", answer)
	}
	// "git merge" as printed: it stops on the conflicts, not on local changes.
	out, err := exec.Command("git", "-C", d.k.Root, "-c", "user.name=op", "-c", "user.email=op@example.com", "merge", step[1]).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	// A write meanwhile is refused and leaves the operator's merge alone.
	if res := writeWrappedTool(t, d.k, "test_write", nil); !res.IsError {
		t.Fatalf("write = %+v", res)
	}
	unmerged, err := gitx.UnmergedFiles(d.k.Root)
	if err != nil || len(unmerged) == 0 {
		t.Fatalf("unmerged = %v, %v", unmerged, err)
	}
	for _, f := range unmerged {
		if f != alphaFile && f != "data/log.md" {
			d.git(t, d.k.Root, "rm", "-q", "-f", "--", f)
		}
	}
	d.put(t, d.k.Root, alphaFile, pageText("by the operator"))
	d.git(t, d.k.Root, "add", "-A")
	// A sync between "git add" and "git commit" leaves the merge open.
	d.k.SyncInWindow = 0
	if res := writeWrappedTool(t, d.k, "test_write", nil); !res.IsError || !strings.Contains(res.Content[0].Text, "merge is in progress") || strings.Contains(res.Content[0].Text, d.k.Root) {
		t.Fatalf("write = %+v", res)
	}
	if st := d.k.GitStatusSnapshot(); !strings.Contains(st.LastError, "merge is in progress") {
		t.Fatalf("status = %+v", st)
	}
	d.git(t, d.k.Root, "commit", "-q", "--no-edit")
	if res := writeWrappedTool(t, d.k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v", res)
	}
	if got := d.open(t); got != "" {
		t.Fatalf("still open: %s", got)
	}
	flushPendingPush(d.k, "test")
	d.pushed(t, alphaFile, "by the operator")
}

// A server killed while it was taking a line off an index leaves a KB that
// resolves. It changes PATH: not parallel.
func TestOfflineConflicts_AKillWhileUnlisting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	d := newOffline(t,
		map[string]string{delFile: pageText("base"), mapDesc: notesMap, idxFile: notesIndex + "- [D](delme.md)\n"},
		map[string]string{delFile: pageText("remote")},
		map[string]string{delFile: ""})
	d.detect(t)
	bare := filepath.Join(t.TempDir(), "remote.git")
	d.git(t, d.bare, "clone", "-q", "--bare", d.bare, bare)
	dir, snap := t.TempDir(), filepath.Join(t.TempDir(), "kb")
	// The disk as it is when git is first asked to stage the index.
	shim := "#!/bin/sh\ncase \"$*\" in *' add '*notes/index.md*|*update-index*--cacheinfo*notes/index.md*) [ -e '" + snap + "' ] || cp -R '" + d.k.Root + "' '" + snap + "';; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	d.apply(t, delFile, "ours")

	k, err := kb.Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	k.SyncInWindow = 0
	d.git(t, snap, "remote", "set-url", "origin", bare)
	raw, _ := json.Marshal(map[string]string{"concept_id": "notes/delme", "strategy": "ours"})
	r, err := toolGitConflictResolve(k).Handler(authLocalContext(), raw)
	if err != nil || r.IsError || !strings.Contains(r.Content[0].Text, "Resolved and merged") {
		t.Fatalf("result = %+v, %v", r, err)
	}
	if idx, err := gitx.ShowFile(bare, d.branch, idxFile); err != nil || strings.Contains(idx, "delme") {
		t.Fatalf("index = %q, %v", idx, err)
	}
}

// A server killed during its own merge of a reserved file aborts it itself. It
// changes PATH: not parallel.
func TestOfflineConflicts_AKillWhileMergingAReservedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	d := newOffline(t,
		map[string]string{mapDesc: notesMap, idxFile: notesIndex},
		map[string]string{idxFile: notesIndex + "- remote\n"},
		map[string]string{idxFile: notesIndex + "- local\n"})
	bare := filepath.Join(t.TempDir(), "remote.git")
	d.git(t, d.bare, "clone", "-q", "--bare", d.bare, bare)
	dir, snap := t.TempDir(), filepath.Join(t.TempDir(), "kb")
	shim := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in 'auto-resolve reserved'*) [ -e '" + snap + "' ] || cp -R '" + d.k.Root + "' '" + snap + "';; esac; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	d.k.SyncInWindow = 0
	if _, err := d.k.SyncIn(); err != nil {
		t.Fatal(err)
	}

	k, err := kb.Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	k.SyncInWindow = 0
	d.git(t, snap, "remote", "set-url", "origin", bare)
	if res := writeWrappedTool(t, k, "test_write", nil); res.IsError {
		t.Fatalf("write = %+v", res)
	}
	flushPendingPush(k, "test")
	idx, err := gitx.ShowFile(bare, d.branch, idxFile)
	if err != nil || !strings.Contains(idx, "- local") || !strings.Contains(idx, "- remote") {
		t.Fatalf("index = %q, %v", idx, err)
	}
}
