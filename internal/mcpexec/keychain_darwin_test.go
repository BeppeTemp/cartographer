//go:build darwin

package mcpexec

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A real round trip through a temporary keychain, only where CI says it may
// touch the machine's keychain search list (the macOS job of main).
func TestKeychainRealRoundTrip(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("touches the keychain search list: CI only")
	}
	run := func(args ...string) string {
		out, err := exec.Command("/usr/bin/security", args...).Output()
		if err != nil {
			t.Fatalf("security %s: %v", args[0], err)
		}
		return string(out)
	}
	kc := filepath.Join(t.TempDir(), "cartographer-test.keychain-db")
	run("create-keychain", "-p", "pw", kc)
	list := strings.Fields(strings.ReplaceAll(run("list-keychains", "-d", "user"), "\"", ""))
	t.Cleanup(func() {
		run(append([]string{"list-keychains", "-d", "user", "-s"}, list...)...)
		run("delete-keychain", kc)
	})
	run("unlock-keychain", "-p", "pw", kc)
	run(append([]string{"list-keychains", "-d", "user", "-s", kc}, list...)...)
	run("add-generic-password", "-s", "kb-a-service", "-a", "user", "-w", "round-trip-value", "-A", kc)
	got, err := osKeychain{}.Read(context.Background(), "kb-a-service", "user")
	if err != nil || got != "round-trip-value" {
		t.Fatalf("%q %v", got, err)
	}
}
