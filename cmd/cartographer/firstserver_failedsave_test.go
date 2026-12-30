package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// firstServerList is the client file of two or three servers in the given order.
func firstServerList(a, b *pullFixture, own bool, order ...string) string {
	tok := ""
	if own {
		tok = ", token: \"${OWN_S2}\""
	}
	rows := map[string]string{
		"s1": fmt.Sprintf("  - {name: s1, url: %q, auth: true}\n", a.url),
		"s2": fmt.Sprintf("  - {name: s2, url: %q, auth: true%s}\n", b.url, tok),
		"s3": "  - {name: s3, url: \"http://127.0.0.1:1/mcp\", auth: false}\n",
	}
	out := "servers:\n"
	for _, n := range order {
		out += rows[n]
	}
	return out + "providers:\n  claude: {}\n"
}

// failedSave is a client whose first server s1 cannot be removed: the file is a
// link into a folder nobody can write, while the state file beside it can.
type failedSave struct {
	dir, file, ro string
	a, b          *pullFixture
}

func newFailedSave(t *testing.T, order ...string) *failedSave {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that cannot be written")
	}
	f := &failedSave{a: newPullFixture(t, nil, "kb-a"), b: newPullFixture(t, nil, "kb-b")}
	f.a.url, f.b.url = f.a.url+"/mcp", f.b.url+"/mcp"
	f.dir, f.ro = t.TempDir(), filepath.Join(t.TempDir(), "dotfiles")
	t.Setenv("HOME", f.dir)
	t.Setenv("CARTOGRAPHER_TARGET", f.dir)
	t.Setenv(clientconfig.DefaultTokenEnv, "fake-token-of-s1")
	t.Setenv(clientconfig.DefaultTokenEnv+"_S2", "fake-token-of-s2")
	t.Setenv("OWN_S2", "fake-own-token-of-s2")
	if err := os.MkdirAll(f.ro, 0o755); err != nil {
		t.Fatal(err)
	}
	f.file = filepath.Join(f.ro, "client.yaml")
	f.write(t, false, order...)
	if err := os.Symlink(f.file, clientconfig.Path(f.dir)); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientconfig.Load(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(f.dir, cfg); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *failedSave) write(t *testing.T, own bool, order ...string) {
	t.Helper()
	if err := os.WriteFile(f.file, []byte(firstServerList(f.a, f.b, own, order...)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// disconnectFails runs `disconnect --server s1` over the unwritable folder.
func (f *failedSave) disconnectFails(t *testing.T) {
	t.Helper()
	if err := os.Chmod(f.ro, 0o555); err != nil {
		t.Fatal(err)
	}
	_, err := disconnectServer(f.dir, "s1", false)
	if cerr := os.Chmod(f.ro, 0o755); cerr != nil {
		t.Fatal(cerr)
	}
	if err == nil {
		t.Fatal("the client file was written")
	}
}

// The state file says s2 is first when the client file still lists s1: the token
// in $CARTOGRAPHER_TOKENS stays s1's until s2 has a variable of its own.
func TestFirstServer_FailedRemovalKeepsTheTokenWithItsServer(t *testing.T) {
	for name, c := range map[string]struct{ before, moved, removed []string }{
		"two servers":   {[]string{"s1", "s2"}, []string{"s2", "s1"}, []string{"s2"}},
		"three servers": {[]string{"s1", "s2", "s3"}, []string{"s2", "s1", "s3"}, []string{"s2", "s3"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFailedSave(t, c.before...)
			f.disconnectFails(t)
			if _, err := clientconfig.Load(f.dir); err != nil {
				t.Fatalf("the unchanged list is refused: %v", err)
			}
			for how, order := range map[string][]string{"s2 put first": c.moved, "s1 taken out": c.removed} {
				f.write(t, false, order...)
				_, err := clientconfig.Load(f.dir)
				if err == nil || !strings.Contains(err.Error(), "token of s1") || !strings.Contains(err.Error(), "its own token") {
					t.Errorf("%s: err = %v, want a refusal naming s1 as the owner", how, err)
				}
				f.write(t, true, order...)
				cfg, err := clientconfig.Load(f.dir)
				if err != nil {
					t.Fatalf("%s, s2 with its own variable: %v", how, err)
				}
				if _, _, err := pullServers(cfg, cfg.ServerNames(), nil, nil); err != nil {
					t.Logf("%s: pull: %v", how, err)
				}
				for _, line := range f.b.seen {
					if strings.Contains(line, "fake-token-of-s1") {
						t.Errorf("%s: s2 was sent the token of s1: %q", how, line)
					}
				}
			}
		})
	}
}

// The command that failed is run again once the file can be written: it is not
// refused, and s2 is left reading the variable of its own name.
func TestFirstServer_DisconnectAgainAfterAFailedSave(t *testing.T) {
	f := newFailedSave(t, "s1", "s2")
	f.disconnectFails(t)
	if _, err := disconnectServer(f.dir, "s1", false); err != nil {
		t.Fatalf("the same command again: %v", err)
	}
	cfg, err := clientconfig.Load(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerName != "s2" || cfg.TokenEnv() != clientconfig.DefaultTokenEnv+"_S2" {
		t.Errorf("first = %s reading %s, want s2 reading %s_S2", cfg.ServerName, cfg.TokenEnv(), clientconfig.DefaultTokenEnv)
	}
}

// After a removal that went through, the token file is s2's: s1 put first again
// by hand would read it.
func TestFirstServer_RemovedServerPutBackFirstWithTheTokenFile(t *testing.T) {
	f := newFailedSave(t, "s1", "s2")
	if _, err := disconnectServer(f.dir, "s1", false); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.WriteToken(f.dir, "fake-token-of-s2"); err != nil {
		t.Fatal(err)
	}
	f.write(t, false, "s1", "s2")
	if _, err := clientconfig.Load(f.dir); err == nil {
		t.Error("s1 put first again was accepted while the token file holds s2's")
	}
}

// With s1 put first again and no token file of its own, the later servers are
// still checked: s3 given the url of s2 would read the token file of its name.
func TestFirstServer_RemovedServerPutBackFirstStillChecksTheLaterOnes(t *testing.T) {
	f := newFailedSave(t, "s1", "s2", "s3")
	if _, err := disconnectServer(f.dir, "s1", false); err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.WriteServerToken(f.dir, "s3", "fake-token-of-s3"); err != nil {
		t.Fatal(err)
	}
	f.write(t, false, "s1", "s2", "s3")
	if _, err := clientconfig.Load(f.dir); err != nil {
		t.Fatalf("s1 put first again: %v", err)
	}
	list := fmt.Sprintf("servers:\n  - {name: s1, url: %q, auth: true}\n  - {name: s3, url: %q, auth: true}\nproviders:\n  claude: {}\n", f.a.url, f.b.url)
	if err := os.WriteFile(f.file, []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := clientconfig.Load(f.dir); err == nil || !strings.Contains(err.Error(), "[s3] has the url of another name") {
		t.Errorf("err = %v, want a refusal of s3 with the url of s2", err)
	}
}
