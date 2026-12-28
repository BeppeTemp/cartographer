package main

import (
	"os"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// #3064: sync, reconnect and doctor name the way out of a lockfile that cannot
// be read, and none of them moves or rewrites it.
func TestUnreadableLockfileNamesTheWayOut(t *testing.T) {
	for name, lock := range map[string]string{
		"cut short":  `{"providers":{"claude":`,
		"empty":      "",
		"wrong type": `{"providers":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
			defer srv.Close()
			dir := t.TempDir()
			setHome(t, dir)
			cfg := "servers:\n  - url: " + srv.URL + "/mcp\n    name: wiki\n"
			if err := os.WriteFile(clientconfig.Path(dir), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(clientconfig.StatePath(dir), []byte(`{"agents":["claude"]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			path := lockFilePath(dir)
			if err := os.WriteFile(path, []byte(lock), 0o644); err != nil {
				t.Fatal(err)
			}
			want := lockRecovery(path)
			for _, command := range []struct {
				name string
				run  func([]string) int
			}{{"sync", cmdSync}, {"reconnect", cmdReconnect}, {"doctor", cmdDoctor}} {
				var stdout string
				stderr := withStderr(t, func() { stdout = withStdout(t, func() { command.run(nil) }) })
				if out := stdout + stderr; !strings.Contains(out, want) {
					t.Errorf("%s does not say %q:\n%s", command.name, want, out)
				}
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != lock {
				t.Errorf("the lockfile was touched: %q (%v)", got, err)
			}
		})
	}
}
