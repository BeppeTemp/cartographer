package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// AC-kb-registry-11: mountOne gives the reasons the start gave, none naming a
// server path.
func TestMountOneSkipReasons(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	data := t.TempDir()
	foreign := foreignRepo(t, data, "code-repo", "go.mod", false)
	profile, err := kb.Init(filepath.Join(data, "kb-profile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile.Root, kb.SettingsFile), []byte("git_profile: server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommitAll(t, profile)
	cfg := foreignCfg(data)

	for _, c := range []struct {
		name             string
		mount            kbMount
		want             string
		openErr, refused bool
	}{
		{"missing path", kbMount{Name: "kb-moved", Path: filepath.Join(data, "gone")},
			"path missing: moved? update kbs[].path", true, false},
		{"unopenable folder", kbMount{Name: "kb-empty", Path: t.TempDir()},
			"the path is not a KB: create it with `cartographer kb create`, or fix kbs[].path", true, false},
		{"foreign tree", kbMount{Name: "code-repo", Path: foreign, Judged: true},
			"foreign_tree: a code repository (go.mod)", false, false},
		{"refused settings", kbMount{Name: "kb-profile", Path: profile.Root},
			"unprotect the branch", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mounted, skip, fatal := mountOne(cfg, c.mount, "", false, mountOptions{})
			if fatal != nil || mounted.kb != nil || skip == nil {
				t.Fatalf("mounted=%v skip=%+v fatal=%v, want a skip", mounted.kb, skip, fatal)
			}
			if !strings.Contains(skip.reason, c.want) || (skip.openErr != nil) != c.openErr || skip.refused != c.refused {
				t.Errorf("skip = %+v, want reason %q openErr=%v refused=%v", skip, c.want, c.openErr, c.refused)
			}
			if strings.Contains(skip.reason, data) || strings.Contains(skip.reason, c.mount.Path) {
				t.Errorf("the reason names a server path: %q", skip.reason)
			}
		})
	}
}

// AC-git-identities-only-11: a KB with no entry of its own mounts with
// git.identities_only on and the default identity.
func TestMountOneGitIdentitiesOnly(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	k, err := kb.Init(filepath.Join(t.TempDir(), "kb-a"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.GitIdentitiesOnly = true
	cfg.GitIdentities = map[string]string{config.IdentityDefault: "Service Account <service@example.com>"}
	mounted, skip, fatal := mountOne(cfg, kbMount{Name: "kb-a", Path: k.Root}, "", false, mountOptions{})
	if mounted.kb == nil || skip != nil || fatal != nil {
		t.Fatalf("mounted=%+v skip=%+v fatal=%v", mounted, skip, fatal)
	}
	// Windows cannot delete the index file while it is open.
	mounted.index.Close()
	name, email, ok := mounted.kb.ConfiguredIdentity()
	if !mounted.kb.IdentitiesOnly() || !ok || name != "Service Account" || email != "service@example.com" {
		t.Errorf("identitiesOnly=%v identity=%q <%q> %v", mounted.kb.IdentitiesOnly(), name, email, ok)
	}
}

// A mount after the start indexes itself; one that is not admitted leaves
// nothing behind, and a bad signing seed is the caller's to judge.
func TestMountOneIndexAdmissionAndFatal(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	k, err := kb.Init(filepath.Join(t.TempDir(), "kb-a"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	m := kbMount{Name: "kb-a", Path: k.Root}

	mounted, skip, fatal := mountOne(cfg, m, "", false, mountOptions{admit: func() bool { return false }})
	if mounted.kb != nil || mounted.index != nil || skip != nil || fatal != nil {
		t.Fatalf("not admitted: mounted=%+v skip=%+v fatal=%v", mounted, skip, fatal)
	}

	mounted, skip, fatal = mountOne(cfg, m, "", false, mountOptions{})
	if mounted.kb == nil || mounted.index == nil || skip != nil || fatal != nil {
		t.Fatalf("mounted=%+v skip=%+v fatal=%v", mounted, skip, fatal)
	}
	// Windows cannot delete the index file while it is open.
	mounted.index.Close()

	credDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(credDir, "kb-a.signing"), []byte("not a seed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mounted, _, fatal = mountOne(cfg, m, credDir, false, mountOptions{})
	if mounted.kb != nil || fatal == nil || !strings.Contains(fatal.Error(), `KB "kb-a" artifact signing seed invalid`) {
		t.Fatalf("mounted=%v fatal=%v, want the signing seed error", mounted.kb, fatal)
	}
}
