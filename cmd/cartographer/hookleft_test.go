package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
)

// #2938: `doctor` reports the entry a hook moved to a workspace left in the
// home, and a sync and a disconnect each remove it, leaving the user's own.
func TestLeftHookEntry_DoctorSyncAndDisconnect(t *testing.T) {
	for _, way := range []string{"sync", "disconnect"} {
		t.Run(way, func(t *testing.T) {
			provider := string(configurator.ProviderClaudeCode)
			// Only under such a path did v0.33.0 leave entries.
			dir := filepath.Join(t.TempDir(), "sp stable d'u")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			setupDisconnectFixtureIn(t, dir, provider)
			ws := t.TempDir()
			lock, err := provisioning.ReadLockFile(lockFilePath(dir))
			if err != nil {
				t.Fatal(err)
			}
			rel := ".claude/hooks/e-hook/run.sh"
			lock.SetProjection(provisioning.Projection{Provider: provider, Workspace: ws}, provisioning.Lock{
				BaseDir: ws,
				Managed: []provisioning.ManagedFile{{Kind: "hook", Name: "e-hook", Path: rel}},
			})
			for name, content := range map[string]string{"hook.json": `{"event":"Stop","command":"./run.sh"}`, "run.sh": "#!/bin/sh\n"} {
				file := filepath.Join(ws, ".claude", "hooks", "e-hook", name)
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := provisioning.WriteLockFile(lockFilePath(dir), lock); err != nil {
				t.Fatal(err)
			}
			settings := filepath.Join(dir, ".claude", "settings.json")
			// As v0.33.0 wrote it on each host, and an entry of the user's.
			script := filepath.ToSlash(filepath.Join(dir, filepath.FromSlash(rel)))
			ours := `'` + strings.ReplaceAll(script, `'`, `'\''`) + `'`
			if runtime.GOOS == "windows" {
				ours = `"` + script + `"`
			}
			theirs := ours + " --mine"
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				t.Fatal(err)
			}
			group := func(command string) any {
				return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command}}}
			}
			body, err := json.Marshal(map[string]any{"hooks": map[string]any{"Stop": []any{group(ours), group(theirs)}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, body, 0o644); err != nil {
				t.Fatal(err)
			}

			// The error names ours, the warning the user's: its script is gone too.
			findings := checkHookRegistrations(dir, []string{provider}, lock)
			if len(findings) != 2 || findings[0].Severity != doctorError || findings[0].Fix != "cartographer sync" ||
				findings[1].Severity != doctorWarning || findings[1].Fix != "remove it by hand" {
				t.Fatalf("doctor = %+v", findings)
			}

			if way == "sync" {
				// The binding is gone too: its record was read before the prune.
				if _, err := materializeForProviders(nil, nil, dir, "", false, false, portabilityOptions{Streams: syncStreams{Out: io.Discard, Err: io.Discard}}, nil); err != nil {
					t.Fatal(err)
				}
			} else if _, err := doDisconnect(disconnectOptions{Providers: []string{provider}, Dir: dir}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(settings)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Hooks map[string][]struct {
					Hooks []struct{ Command string }
				}
			}
			if err := json.Unmarshal(got, &doc); err != nil {
				t.Fatal(err)
			}
			if stop := doc.Hooks["Stop"]; len(stop) != 1 || stop[0].Hooks[0].Command != theirs {
				t.Fatalf("settings.json = %s", got)
			}
		})
	}
}
