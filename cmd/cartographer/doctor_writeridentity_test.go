package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

func writerIdentityEnv(t *testing.T, withRemote ...string) {
	t.Helper()
	dataDir := t.TempDir()
	for _, name := range []string{"kb-a", "kb-b"} {
		root := filepath.Join(dataDir, name)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		reauthorGit(t, root, "init", "-q")
	}
	for _, name := range withRemote {
		reauthorGit(t, filepath.Join(dataDir, name), "remote", "add", "origin", "https://gitlab.example.com/team/"+name+".git")
	}
	orig := doctorServerDirsFn
	doctorServerDirsFn = func() (string, string) { return dataDir, "" }
	t.Cleanup(func() { doctorServerDirsFn = orig })
}

func stubGlobalIdent(t *testing.T, id string, perFolder bool) {
	t.Helper()
	orig := doctorGlobalIdentFn
	doctorGlobalIdentFn = func() (string, bool) { return id, perFolder }
	t.Cleanup(func() { doctorGlobalIdentFn = orig })
}

func TestWriterIdentityFinding(t *testing.T) {
	facts := serverFacts{Names: []string{"kb-a", "kb-b"}}
	cfg := func(ids map[string]string) *clientconfig.Config {
		return &clientconfig.Config{ServerURL: "http://127.0.0.1:39273/mcp", Identities: ids}
	}
	t.Run("no identity anywhere, one KB with a remote", func(t *testing.T) {
		writerIdentityEnv(t, "kb-a")
		stubGlobalIdent(t, "", false)
		got := checkWriterIdentity(cfg(nil), facts, nil)
		if len(got) != 1 || got[0].Severity != doctorWarning || got[0].Check != "writer-identity" ||
			!strings.Contains(got[0].Message, "kb-a") || strings.Contains(got[0].Message, "kb-b") ||
			!strings.Contains(got[0].Fix, "knowledge_bases.default.identity") || !strings.Contains(got[0].Fix, "git.identities.default") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a global git identity", func(t *testing.T) {
		writerIdentityEnv(t, "kb-a")
		stubGlobalIdent(t, "Ada Example <ada@example.test>", false)
		if got := checkWriterIdentity(cfg(nil), facts, nil); len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("per-folder git identity is not judged", func(t *testing.T) {
		writerIdentityEnv(t, "kb-a")
		stubGlobalIdent(t, "", true)
		if got := checkWriterIdentity(cfg(nil), facts, nil); len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("an identities entry decides", func(t *testing.T) {
		writerIdentityEnv(t, "kb-a", "kb-b")
		stubGlobalIdent(t, "", false)
		got := checkWriterIdentity(cfg(map[string]string{"kb-a": "Ada Example <ada@example.test>"}), facts, nil)
		if len(got) != 1 || strings.Contains(got[0].Message, "kb-a") || !strings.Contains(got[0].Message, "kb-b") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("an empty entry sends no author", func(t *testing.T) {
		writerIdentityEnv(t, "kb-a")
		stubGlobalIdent(t, "Ada Example <ada@example.test>", false)
		got := checkWriterIdentity(cfg(map[string]string{"default": ""}), facts, nil)
		if len(got) != 1 || !strings.Contains(got[0].Message, "kb-a") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("no remote, remote server, unanswered server", func(t *testing.T) {
		writerIdentityEnv(t)
		stubGlobalIdent(t, "", false)
		if got := checkWriterIdentity(cfg(nil), facts, nil); len(got) != 0 {
			t.Fatalf("no remote: %+v", got)
		}
		writerIdentityEnv(t, "kb-a")
		remote := &clientconfig.Config{ServerURL: "https://example.com/mcp"}
		if got := checkWriterIdentity(remote, facts, nil); len(got) != 0 {
			t.Fatalf("remote server: %+v", got)
		}
		if got := checkWriterIdentity(cfg(nil), facts, os.ErrDeadlineExceeded); len(got) != 0 {
			t.Fatalf("unanswered: %+v", got)
		}
	})
}
