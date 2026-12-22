package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// #2935: a hand edit of a file the remote changed too made the last resolution
// fail with git's own words.
func TestGitConflictResolve_AnEditOutsideTheServerInTheWay(t *testing.T) {
	t.Parallel()
	const logFile, indexFile = "data/log.md", "data/notes/index.md"
	for _, tc := range []struct {
		name, file, strategy    string
		discard, restart, added bool
	}{
		{name: "log committed", file: logFile, strategy: "ours"},
		{name: "log removed after a restart", file: logFile, strategy: "theirs", discard: true, restart: true},
		{name: "index committed after a restart", file: indexFile, strategy: "theirs", restart: true},
		{name: "index removed", file: indexFile, strategy: "ours", discard: true},
		{name: "untracked index removed", file: indexFile, strategy: "ours", discard: true, added: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t)
			abs := filepath.Join(d.k.Root, filepath.FromSlash(tc.file))
			if !tc.added {
				// Both sides start from the same file.
				content := "# Title\n\nfirst\n"
				pushRemoteFile(t, d.bare, d.branch, tc.file, content, "remote adds")
				d.put(t, d.k.Root, tc.file, content)
				xferCommit(t, d.k)
			}
			pushRemoteFile(t, d.bare, d.branch, tc.file, "# Title\n\nremote line\n", "remote changes")
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			committed, _ := os.ReadFile(abs)
			d.put(t, d.k.Root, tc.file, "# Title\n\nhand edit\n")
			head, _ := gitx.HeadSHA(d.k.Root)

			last := map[string]string{"concept_id": "notes/beta", "strategy": tc.strategy}
			res := d.call(t, last)
			text := res.Content[0].Text
			for _, want := range []string{tc.file, "edited outside the server", "nothing was merged", "resolutions are kept", "operator"} {
				if !res.IsError || !strings.Contains(text, want) {
					t.Fatalf("answer = %q, want %q", text, want)
				}
			}
			for _, leak := range []string{"stash", "git merge", "overwritten", d.k.Root} {
				if strings.Contains(text, leak) {
					t.Fatalf("answer = %q, holds %q", text, leak)
				}
			}
			if now, _ := gitx.HeadSHA(d.k.Root); now != head {
				t.Fatalf("HEAD moved: %s -> %s", head, now)
			}
			if _, err := gitx.ResolveCommit(d.k.Root, "MERGE_HEAD"); err == nil {
				t.Fatal("a merge is left open")
			}
			// Git may write it back with CRLF on a Windows clone (autocrlf).
			if got := strings.ReplaceAll(d.read(t, tc.file), "\r\n", "\n"); got != "# Title\n\nhand edit\n" {
				t.Fatalf("edit = %q", got)
			}
			cs, err := d.k.ListConflicts()
			if err != nil || len(cs) != 2 || cs[0].ResolutionStrategy == "" || cs[1].ResolutionStrategy == "" {
				t.Fatalf("conflicts = %+v, %v", cs, err)
			}
			for _, f := range []string{alphaFile, betaFile} {
				if !strings.Contains(d.read(t, f), "degraded") {
					t.Fatalf("%s lost its marker", f)
				}
			}

			switch {
			case !tc.discard:
				d.git(t, d.k.Root, "commit", "-m", "operator", "--", tc.file)
			case tc.added:
				if err := os.Remove(abs); err != nil {
					t.Fatal(err)
				}
			default:
				d.put(t, d.k.Root, tc.file, string(committed))
			}
			if tc.restart {
				k, err := kb.Open(d.k.Root)
				if err != nil {
					t.Fatal(err)
				}
				k.SyncInWindow = 0
				k.GitEnv = d.k.GitEnv
				d.k = k
			}
			res = d.call(t, last)
			if res.IsError || !strings.Contains(res.Content[0].Text, "Resolved and merged 2 concept(s)") {
				t.Fatalf("retry = %+v", res)
			}
			want := "remote line"
			if !tc.discard {
				// The operator's commit meets the remote's on a reserved file.
				want = "hand edit"
			}
			d.pushed(t, tc.file, want)
		})
	}
}

// The files are the ones git names: a rename, a renamed folder and a clash of
// a file with a folder are in the way too, a page deleted by hand is not.
func TestGitConflictResolve_NamesWhatGitWouldNotOverwrite(t *testing.T) {
	t.Parallel()
	body, changed := pageText("base"), pageText("remote")
	const page, gone = "data/old/é page.md", "data/notes/gone.md"
	for _, tc := range []struct {
		name        string
		remote      func(d divergedPages, t *testing.T, clone string)
		local, hand func(d divergedPages, t *testing.T)
		want        []string
		discard     func(d divergedPages, t *testing.T)
	}{
		{
			name:    "page renamed here",
			remote:  func(d divergedPages, t *testing.T, c string) { d.put(t, c, page, changed) },
			local:   func(d divergedPages, t *testing.T) { d.git(t, d.k.Root, "mv", page, "data/old/new.md") },
			hand:    func(d divergedPages, t *testing.T) { d.put(t, d.k.Root, "data/old/new.md", pageText("hand")) },
			want:    []string{"data/old/new.md"},
			discard: func(d divergedPages, t *testing.T) { d.git(t, d.k.Root, "checkout", "--", "data/old/new.md") },
		},
		{
			name:   "folder renamed by the remote",
			remote: func(d divergedPages, t *testing.T, c string) { d.git(t, c, "mv", "data/old", "data/new") },
			local:  func(d divergedPages, t *testing.T) { d.put(t, d.k.Root, "data/old/added.md", "local\n") },
			hand:   func(d divergedPages, t *testing.T) { d.put(t, d.k.Root, "data/old/added.md", "hand\n") },
			want:   []string{"data/old/added.md"},
		},
		{
			name:   "untracked file where the remote adds a folder",
			remote: func(d divergedPages, t *testing.T, c string) { d.put(t, c, "data/x/y.md", body) },
			hand:   func(d divergedPages, t *testing.T) { d.put(t, d.k.Root, "data/x", "hand\n") },
			want:   []string{"data/x:"},
		},
		{
			name:   "untracked folder where the remote adds a file",
			remote: func(d divergedPages, t *testing.T, c string) { d.put(t, c, "data/x.md", body) },
			hand:   func(d divergedPages, t *testing.T) { d.put(t, d.k.Root, "data/x.md/u", "hand\n") },
			want:   []string{"data/x.md:"},
		},
		{
			name: "both forms, beside a deleted page",
			remote: func(d divergedPages, t *testing.T, c string) {
				d.put(t, c, page, changed)
				d.put(t, c, gone, changed)
				d.put(t, c, "data/added.md", body)
			},
			hand: func(d divergedPages, t *testing.T) {
				d.put(t, d.k.Root, page, pageText("hand"))
				d.put(t, d.k.Root, "data/added.md", "hand\n")
				if err := os.Remove(filepath.Join(d.k.Root, filepath.FromSlash(gone))); err != nil {
					t.Fatal(err)
				}
			},
			// git may report one kind of clash at a time or both.
			want: []string{page},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDivergedPages(t, page, gone)
			d.remoteDo(t, func(c string) { tc.remote(d, t, c) })
			if tc.local != nil {
				tc.local(d, t)
				xferCommit(t, d.k)
			}
			d.detect(t)
			d.resolve(t, "notes/alpha", pageText("merged"))
			tc.hand(d, t)

			last := map[string]string{"concept_id": "notes/beta", "strategy": "ours"}
			res := d.call(t, last)
			text := res.Content[0].Text
			if !res.IsError || !strings.Contains(text, "edited outside the server") {
				t.Fatalf("answer = %q", text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("answer = %q, want %q", text, want)
				}
			}
			for _, leak := range []string{"gone.md", "stash", "overwritten", "untracked files", d.k.Root} {
				if strings.Contains(text, leak) {
					t.Fatalf("answer = %q, holds %q", text, leak)
				}
			}
			if tc.discard != nil {
				tc.discard(d, t)
				if res = d.call(t, last); res.IsError {
					t.Fatalf("retry = %+v", res)
				}
			}
		})
	}
}
