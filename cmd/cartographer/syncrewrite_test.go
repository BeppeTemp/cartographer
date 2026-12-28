package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// #3065: the first sync after an upgrade rewrites a file as 0.33.1 wrote it;
// with the server off the second one finds nothing to rewrite.
func TestSync_SingleServerRewriteIsDoneOnce(t *testing.T) {
	dir := t.TempDir()
	setHome(t, dir)
	old, err := os.ReadFile(filepath.Join("testdata", "client-0.33.1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.Path(dir), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientconfig.StatePath(dir), []byte(`{"agents":["claude"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sync := func() string {
		var code int
		withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
		if code == 0 {
			t.Fatal("sync against a server that does not answer succeeded")
		}
		data, err := os.ReadFile(clientconfig.Path(dir))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first := sync()
	if second := sync(); second != first {
		t.Errorf("the second sync rewrote the file:\n--- first\n%s\n--- second\n%s", first, second)
	}
	baks, err := filepath.Glob(clientconfig.Path(dir) + ".bak-*")
	if err != nil || len(baks) != 1 {
		t.Errorf("backups = %v (%v), want one", baks, err)
	}
	// Each block of the old file is there once, without the keys of server:.
	for text, want := range map[string]int{"Manual name-to-directory": 1, "allow_insecure_http: false": 0, `ca_file: ""`: 0} {
		if got := strings.Count(first, text); got != want {
			t.Errorf("%q written %d times, want %d:\n%s", text, got, want, first)
		}
	}
}
