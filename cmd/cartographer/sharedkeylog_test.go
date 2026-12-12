package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func sharedKeyServer(t *testing.T, withSecrets map[string]bool, keys map[string]string) (string, *kbBootstrap) {
	t.Helper()
	data, cred := t.TempDir(), t.TempDir()
	for name, has := range withSecrets {
		root := filepath.Join(data, name)
		if _, err := kb.Init(root); err != nil {
			t.Fatal(err)
		}
		if has {
			if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "secrets", "s.yaml"), []byte("token: ENC[x]\nsops:\n  version: 3.9.0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for f, pub := range keys {
		body := "# public key: " + pub + "\nAGE-SECRET-KEY-NOTREAL\n"
		if err := os.WriteFile(filepath.Join(cred, f), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Data = data
	cfg.CredentialsDir = cred
	cfg.HTTP = "127.0.0.1:0"
	t.Setenv("K_SERVICE", "")
	bs := bootstrapKBs(cfg, func(string) {})
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	return cred, &bs
}

// AC-ops-warnings-4 and AC-ops-warnings-5
func TestServeStartLogsSharedAgeKey(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	cred, bs := sharedKeyServer(t,
		map[string]bool{"kb-a": true, "kb-b": true, "kb-c": false},
		map[string]string{"kb-a.age": "age1same", "kb-b.age": "age1same", "kb-c.age": "age1same"})
	out := buf.String()
	if len(bs.names) != 3 {
		t.Fatalf("mounted %v", bs.names)
	}
	if !strings.Contains(out, "warning: KBs kb-a, kb-b have their own key files") {
		t.Errorf("no warning for kb-a, kb-b:\n%s", out)
	}
	if strings.Contains(out, "kb-c,") || strings.Contains(out, ", kb-c") || strings.Contains(out, cred) || strings.Contains(out, "AGE-SECRET-KEY-") {
		t.Errorf("kb-c without secrets counted, or a path leaked:\n%s", out)
	}
}

// AC-ops-warnings-4
func TestServeStartLogsDefaultAgeKeyNote(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	_, bs := sharedKeyServer(t,
		map[string]bool{"kb-a": true, "kb-b": true},
		map[string]string{"default.age": "age1def"})
	if len(bs.names) != 2 {
		t.Fatalf("mounted %v", bs.names)
	}
	if !strings.Contains(buf.String(), "note: KBs kb-a, kb-b open their secrets with default.age") {
		t.Errorf("no note:\n%s", buf.String())
	}
}
