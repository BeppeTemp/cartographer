package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// silentRemote is the URL of a loopback listener that accepts a connection,
// holds it and never answers.
func silentRemote(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	t.Cleanup(func() {
		l.Close()
		<-stopped
		for _, c := range held {
			c.Close()
		}
	})
	return "http://" + l.Addr().String() + "/kb-b.git"
}

// bootstrapForTest runs bootstrapKBs and closes its indexes at cleanup.
func bootstrapForTest(t *testing.T, cfg *config.Config) kbBootstrap {
	t.Helper()
	t.Setenv("K_SERVICE", "")
	bs := bootstrapKBs(cfg, func(string) {})
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	return bs
}

// AC-silent-remote-one-kb-1: with a remote that accepts and never answers, the
// KB on disk is mounted and the other is skipped and retried.
func TestBootstrapKBs_ARemoteThatNeverAnswersCostsItsOwnKBOnly(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	old := remoteAnswerLimit
	remoteAnswerLimit = time.Second
	t.Cleanup(func() { remoteAnswerLimit = old })
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")

	data := t.TempDir()
	if _, err := kb.Init(filepath.Join(data, "kb-a")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Data = data
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = []config.KBSpec{{Name: "kb-b", Remote: silentRemote(t)}}

	done := make(chan kbBootstrap, 1)
	go func() { done <- bootstrapKBs(cfg, func(string) {}) }()
	var bs kbBootstrap
	select {
	case bs = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the bootstrap is still waiting for the silent remote")
	}
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	if len(bs.names) != 1 || bs.names[0] != "kb-a" {
		t.Fatalf("mounted %v, want only kb-a", bs.names)
	}
	row, ok := bs.skipped.Lookup("kb-b")
	if !ok || !row.Retrying {
		t.Errorf("kb-b = %+v, %v; want skipped and retrying", row, ok)
	}
}

// AC-silent-remote-one-kb-4: a KB with refused settings and one with the
// reserved name are listed as skipped, and no reason names the data folder.
func TestBootstrapKBs_ARefusedKBIsReportedAsSkipped(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	data := t.TempDir()
	reserved := strings.TrimPrefix(mcpserver.RoutedMountPath, "/mcp/")
	for _, name := range []string{"kb-a", reserved} {
		if _, err := kb.Init(filepath.Join(data, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, "kb-a", kb.SettingsFile), []byte("git_profile: server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Init(filepath.Join(data, "kb-ok")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Data = data
	cfg.HTTP = "127.0.0.1:0"

	bs := bootstrapForTest(t, cfg)
	for _, name := range []string{"kb-a", reserved} {
		row, ok := bs.skipped.Lookup(name)
		if !ok || row.Reason == "" || row.Retrying {
			t.Errorf("%s = %+v, %v; want skipped with a reason, not retrying", name, row, ok)
		}
		if strings.Contains(row.Reason, data) {
			t.Errorf("the reason of %s names the data folder: %q", name, row.Reason)
		}
	}
}

// A name that another folder mounts is not listed as skipped, whichever of the
// two comes first.
func TestBootstrapKBs_ARefusedDuplicateIsNotListed(t *testing.T) {
	for _, refusedIsExplicit := range []bool{false, true} {
		data, other := t.TempDir(), filepath.Join(t.TempDir(), "kb-a")
		discovered := filepath.Join(data, "kb-a")
		for _, dir := range []string{discovered, other} {
			if _, err := kb.Init(dir); err != nil {
				t.Fatal(err)
			}
		}
		refused := discovered
		if refusedIsExplicit {
			refused = other
		}
		if err := os.WriteFile(filepath.Join(refused, kb.SettingsFile), []byte("git_profile: server\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.Data = data
		cfg.HTTP = "127.0.0.1:0"
		cfg.KBs = []config.KBSpec{{Name: "kb-a", Path: other}}

		bs := bootstrapForTest(t, cfg)
		if row, ok := bs.skipped.Lookup("kb-a"); ok || len(bs.names) != 1 {
			t.Errorf("refused explicit = %v: mounted %v, skipped %+v", refusedIsExplicit, bs.names, row)
		}
	}
}

// AC-silent-remote-one-kb-5: another repository in kbs[].remote is logged, the
// same one spelled for ssh is not, and no credential is shown.
func TestBootstrapKBs_AChangedRemoteIsSaid(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	for _, c := range []struct {
		name, remote string
		said, named  bool   // the line is logged; it shows the two remotes
		origin       string // of the clone; empty for the clean one
	}{
		{"another repository", "https://git.example.com/team/kb-new.git", true, true, ""},
		{"the same one for ssh", "git@git.example.com:team/kb-a.git", false, false, ""},
		{"the same one with a credential", "https://user:s3cr3t@git.example.com/team/kb-a.git", false, false, ""},
		// The redaction takes an "@" out, or cannot be trusted: no value shown.
		{"a credential", "https://user:s3cr3t@git.example.com/team/kb-new.git", true, false, ""},
		{"a token and no scheme", "user:s3cr3t@git.example.com/team/kb-new.git", true, false, ""},
		{"a question mark in a password, scp form", "bot:s3cr3t?s3cr3t@git.example.com:team/kb-new.git", true, false, ""},
		{"a question mark in a password, https", "https://bot:s3cr3t?s3cr3t@git.example.com/team/kb-new.git", true, false, ""},
		{"a one-letter user and no scheme", "x:s3cr3t@git.example.com/team/kb-new.git", true, false, ""},
		{"a one-letter user, scp form", "x:pa/s3cr3t@git.example.com:team/kb-new.git", true, false, ""},
		{"a slash in a password, scp form", "bot:pa/s3cr3t@git.example.com:team/kb-new.git", true, false, ""},
		{"a slash in a token, https", "https://tok/s3cr3t@git.example.com/team/kb-new.git", true, false, ""},
		{"a local path", "/srv/git/kb-new.git", false, false, ""},
		// The clone's origin is held to the same check.
		{"a question mark in the origin's password", "https://git.example.com/team/kb-new.git", true, false,
			"bot:s3cr3t?s3cr3t@git.example.com:team/kb-a.git"},
		{"the very same value, not shown", "bot:s3cr3t?s3cr3t@git.example.com:team/kb-a.git", false, false,
			"bot:s3cr3t?s3cr3t@git.example.com:team/kb-a.git"},
		{"a credential in the origin", "https://git.example.com/team/kb-new.git", true, false,
			"https://user:0ldt0k3n@git.example.com/team/kb-a.git"},
		{"the same one, a credential in the origin", "git@git.example.com:team/kb-a.git", false, false,
			"https://user:0ldt0k3n@git.example.com/team/kb-a.git"},
	} {
		t.Run(c.name, func(t *testing.T) {
			buf := captureLog(t)
			data := t.TempDir()
			dir := filepath.Join(data, "kb-a")
			if _, err := kb.Init(dir); err != nil {
				t.Fatal(err)
			}
			origin := c.origin
			if origin == "" {
				origin = "https://git.example.com/team/kb-a.git"
			}
			mustRunGit(t, dir, "remote", "add", "origin", origin)
			// The bootstrap only reads the origin: nothing here dials it.
			cfg := config.Default()
			cfg.Data = data
			cfg.HTTP = "127.0.0.1:0"
			cfg.KBs = []config.KBSpec{{Name: "kb-a", Remote: c.remote}}

			bootstrapForTest(t, cfg)
			out := buf.String()
			if got := strings.Contains(out, "WARN: KB \"kb-a\": kbs[].remote"); got != c.said {
				t.Errorf("changed remote said = %v, want %v:\n%s", got, c.said, out)
			}
			if c.named && (!strings.Contains(out, "git.example.com/team/kb-new") || !strings.Contains(out, "git.example.com/team/kb-a")) {
				t.Errorf("the line does not name both remotes:\n%s", out)
			}
			if c.said && !c.named {
				for _, v := range []string{"git.example.com", "kb-new", "bot", "tok/"} {
					if strings.Contains(out, v) {
						t.Errorf("the log shows %q of a remote:\n%s", v, out)
					}
				}
			}
			if strings.Contains(out, "s3cr3t") || strings.Contains(out, "0ldt0k3n") {
				t.Errorf("the log shows a credential:\n%s", out)
			}
		})
	}
}
