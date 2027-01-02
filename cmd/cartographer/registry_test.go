package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// AC-kb-registry-2
func TestServeRefusesUnusableRegistry(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	data := "data: '" + filepath.ToSlash(t.TempDir()) + "'\n"
	const http = "http: \"127.0.0.1:0\"\n"
	const block = "registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com/projects\"]\n"
	for _, c := range []struct{ yaml, want string }{
		{data + http + "registry: {}\n", "registry: kb is required"},
		{data + http + "registry:\n", "registry: kb is required"},
		{data + http + "registry:\n  kb: \"bad name\"\n", `registry.kb: invalid KB name "bad name"`},
		{data + http + "registry:\n  kb: kb-a\n", "registry: remotes is required"},
		{data + http + "registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com\"]\n", "registry.remotes[0]: want a git URL down to a group or a repository"},
		{http + block, "registry requires data:"},
		{data + block, "registry needs the HTTP server (stdio serves one KB)"},
		{data + http + block, ""},
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(c.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadServeConfig(flag.NewFlagSet("serve", flag.ContinueOnError), config.FlagOverrides{}, path)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%q: %v", c.yaml, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\n")):
			t.Errorf("%q: got %v, want one line with %q", c.yaml, err, c.want)
		}
	}
}

// git.identities_only without a usable identity stops the start, in one line.
func TestServeRefusesGitIdentitiesOnlyWithoutIdentity(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	head := "data: '" + filepath.ToSlash(t.TempDir()) + "'\ngit:\n"
	const on = "  identities_only: true\n"
	const def = "  identities:\n    default: \"Service Account <service@example.com>\"\n"
	for _, c := range []struct{ yaml, want string }{
		// AC-git-identities-only-1
		{head + "  identities:\n    kb-a: \"\"\n", ""},
		{head + "  identities_only: false\n  identities:\n    kb-a: \"no email\"\n", ""},
		// AC-git-identities-only-2
		{head + on, "git.identities.default"},
		// AC-git-identities-only-3
		{head + on + def + "    kb-a: \"\"\n", "git.identities.kb-a"},
		{head + on + def + "    kb-a: \"no email\"\n", "git.identities.kb-a"},
		// AC-git-identities-only-4
		{head + on + def, ""},
		{head + on + "  identity: \"Ada <ada@example.com>\"\n", ""},
		{head + on + "  author_name: Ada\n  author_email: ada@example.com\n", ""},
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(c.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, path)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%q: %v", c.yaml, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), "git.identities_only") ||
			!strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "\n")):
			t.Errorf("%q: got %v, want one line with %q", c.yaml, err, c.want)
		}
	}
}

// A mistyped git.identities_only stops the start too, in one line: the key
// cannot be honoured, so the server must not run on the wrong reading of it.
func TestServeRefusesGitIdentitiesOnlyBadValue(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	head := "data: '" + filepath.ToSlash(t.TempDir()) + "'\ngit:\n"
	for _, bad := range []string{"  identities_only: \"true\"\n", "  identities_only: maybe\n", "  identities_only: [1]\n"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(head+bad), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, path)
		if err == nil || !strings.Contains(err.Error(), "git.identities_only") ||
			!strings.Contains(err.Error(), "true or false") || strings.Contains(err.Error(), "\n") {
			t.Errorf("%q: got %v, want one line naming git.identities_only", bad, err)
		}
	}
}

func TestReloadRevokesATokenDespiteABadRegistry(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	head := reloadBase + "    - {id: leaked, token: tok-leaked-0123456789, scopes: [\"kb:kb-a:rw\"]}\n"
	block := "data: '" + filepath.ToSlash(t.TempDir()) + "'\nregistry:\n  kb: kb-a\n  remotes: [\"https://git.example.com/projects\"]\n"
	for _, bad := range []string{"  interval: 2s\n", "  intreval: 30s\n", "  interval: [1]\n"} {
		r, store, path := reloadFixture(t, head+block)
		logs := reloadLog(t)
		if err := os.WriteFile(path, []byte(reloadBase+block+bad), 0o600); err != nil {
			t.Fatal(err)
		}
		r.Reload("test")
		if _, ok := store.Validate("tok-leaked-0123456789"); ok {
			t.Errorf("%q: the revoked token still validates", bad)
		}
		if _, ok := store.Validate("tok-aaaa-0123456789"); !ok {
			t.Errorf("%q: the kept token was refused", bad)
		}
		if !strings.Contains(logs.String(), "keeping the registry in force") {
			t.Errorf("%q: the block's error is not logged:\n%s", bad, logs)
		}
		if _, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, path); err == nil {
			t.Errorf("%q: the server starts", bad)
		}
	}
}

// AC-git-identities-only-5: a reload of a file the start would refuse for
// git.identities_only still revokes a token — for an unusable identity and for
// a value that is not a boolean, which must not fail the parse either (T9).
func TestReloadRevokesATokenDespiteUnusableGitIdentitiesOnly(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	for _, gitBlock := range []string{
		"git:\n  identities_only: true\n",     // on, but no default identity
		"git:\n  identities_only: \"true\"\n", // not a boolean
		"git:\n  identities_only: maybe\n",    // not a boolean
	} {
		r, store, path := reloadFixture(t, reloadBase+"    - {id: leaked, token: tok-leaked-0123456789, scopes: [\"kb:kb-a:rw\"]}\n")
		if err := os.WriteFile(path, []byte(reloadBase+gitBlock), 0o600); err != nil {
			t.Fatal(err)
		}
		r.Reload("test")
		if _, ok := store.Validate("tok-leaked-0123456789"); ok {
			t.Errorf("%q: the revoked token still validates", gitBlock)
		}
		if _, ok := store.Validate("tok-aaaa-0123456789"); !ok {
			t.Errorf("%q: the kept token was refused", gitBlock)
		}
		if _, err := loadServeConfig(serveFlagSet(), config.FlagOverrides{}, path); err == nil {
			t.Errorf("%q: the server starts", gitBlock)
		}
	}
}

func TestReloadLogsABadRegistryOncePerError(t *testing.T) {
	for _, name := range []string{"CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP", "CARTOGRAPHER_CONFIG"} {
		t.Setenv(name, "")
	}
	block := "data: '" + filepath.ToSlash(t.TempDir()) + "'\nregistry:\n  kb: kb-a\n  remotes: [\"https://git.example.com/projects\"]\n"
	r, _, path := reloadFixture(t, reloadBase+block)
	logs := reloadLog(t)
	// A changed auth.mode refuses the file, so every poll loads it again.
	refused := strings.Replace(reloadBase, "mode: on", "mode: auto", 1) + block
	for _, step := range []struct {
		tail string
		want int
	}{{"  interval: 2s\n", 1}, {"  intreval: 30s\n", 2}, {"", 2}, {"  intreval: 30s\n", 3}} {
		if err := os.WriteFile(path, []byte(refused+step.tail), 0o600); err != nil {
			t.Fatal(err)
		}
		r.poll()
		r.poll()
		if got := strings.Count(logs.String(), "keeping the registry in force"); got != step.want {
			t.Errorf("after %q: %d lines, want %d:\n%s", step.tail, got, step.want, logs)
		}
	}
	if !strings.Contains(logs.String(), "changing the mode needs a restart") {
		t.Errorf("the file was not refused:\n%s", logs)
	}
}

func TestKBRenameReportsTheRegistryKB(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dir := seedRenameKB(t, "kb-a")
	path := filepath.Join(dir, "config.yaml")
	body := "registry:\n  kb: kb-a\n  remotes: [\"https://git.example.com/projects\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := planKBRename("kb-a", "kb-b", dir, path)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	printRenamePreflight(&out, p)
	if want := "registry.kb in " + path + " → kb-a"; !strings.Contains(out.String(), want) {
		t.Errorf("the preflight is missing %q:\n%s", want, out.String())
	}
}

// A command that rewrites the server config refuses one serve would not start on.
func TestKBCommandsRefuseARefusedRegistry(t *testing.T) {
	if !hasGitBinary() {
		t.Skip("git not available")
	}
	dir := seedRenameKB(t, "kb-a")
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("registry: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, unmount := planKBUnmount("kb-a", dir, path, false)
	_, rename := planKBRename("kb-a", "kb-b", dir, path)
	for name, err := range map[string]error{"unmount": unmount, "rename": rename} {
		if err == nil || !strings.Contains(err.Error(), "registry: kb is required") {
			t.Errorf("%s: got %v, want the block's error", name, err)
		}
	}
}
