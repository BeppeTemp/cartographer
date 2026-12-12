package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// sharedKeyEnv builds a data directory with one KB per entry of kbs (kb ->
// key file name; "" means no sops files) and a credentials directory with
// the key files, each holding the public keys named in keys.
func sharedKeyEnv(t *testing.T, kbs map[string]string, keys map[string][]string) (names []string, dataDir, credDir string) {
	t.Helper()
	dataDir, credDir = t.TempDir(), filepath.Join(t.TempDir(), "credentials")
	if err := os.MkdirAll(credDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, pubs := range keys {
		var b strings.Builder
		for _, p := range pubs {
			b.WriteString("# public key: " + p + "\n")
		}
		b.WriteString("AGE-SECRET-KEY-NOTREAL\n")
		if err := os.WriteFile(filepath.Join(credDir, file), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for kb, key := range kbs {
		names = append(names, kb)
		if err := os.MkdirAll(filepath.Join(dataDir, kb, "secrets"), 0o755); err != nil {
			t.Fatal(err)
		}
		if key == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dataDir, kb, "secrets", "s.yaml"), []byte("a: ENC[x]\nsops:\n  mac: x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig := doctorServerDirsFn
	doctorServerDirsFn = func() (string, string) { return dataDir, credDir }
	t.Cleanup(func() { doctorServerDirsFn = orig })
	return names, dataDir, credDir
}

var localSharedCfg = &clientconfig.Config{ServerURL: "http://127.0.0.1:39273/mcp"}

// AC-ops-warnings-6
func TestSharedAgeKeyFindings(t *testing.T) {
	names, _, _ := sharedKeyEnv(t,
		map[string]string{"kb-a": "a", "kb-b": "b", "kb-c": "c"},
		map[string][]string{"kb-a.age": {"age1k1"}, "kb-b.age": {"age1k1", "age1k2"}, "kb-c.age": {"age1k9"}})
	got := checkSharedAgeKeys(localSharedCfg, serverFacts{Names: names}, nil)
	if len(got) != 1 || got[0].Severity != doctorWarning || got[0].Check != "shared-age-key" ||
		!strings.Contains(got[0].Message, "kb-a, kb-b") || strings.Contains(got[0].Message, "kb-c") {
		t.Fatalf("partial overlap: %+v", got)
	}

	names, _, _ = sharedKeyEnv(t,
		map[string]string{"kb-a": "a", "kb-b": "b"},
		map[string][]string{"default.age": {"age1d"}})
	got = checkSharedAgeKeys(localSharedCfg, serverFacts{Names: names}, nil)
	if len(got) != 1 || got[0].Severity != doctorInfo || !strings.Contains(got[0].Message, "default.age") {
		t.Fatalf("default: %+v", got)
	}
}

// AC-ops-warnings-7
func TestSharedAgeKeySilentAndPathFree(t *testing.T) {
	names, dataDir, credDir := sharedKeyEnv(t,
		map[string]string{"kb-a": "a", "kb-b": "b", "kb-none": ""},
		map[string][]string{"kb-a.age": {"age1k1"}, "kb-b.age": {"age1k1"}})
	if got := checkSharedAgeKeys(&clientconfig.Config{ServerURL: "https://example.com/mcp"}, serverFacts{Names: names}, nil); got != nil {
		t.Errorf("remote server: %+v", got)
	}
	if got := checkSharedAgeKeys(localSharedCfg, serverFacts{Names: names}, os.ErrDeadlineExceeded); got != nil {
		t.Errorf("health failed: %+v", got)
	}
	if got := checkSharedAgeKeys(localSharedCfg, serverFacts{Names: []string{"kb-none", "../escape"}}, nil); got != nil {
		t.Errorf("no KB with secrets: %+v", got)
	}
	got := checkSharedAgeKeys(localSharedCfg, serverFacts{Names: names}, nil)
	if len(got) != 1 {
		t.Fatalf("findings: %+v", got)
	}
	raw, _ := json.Marshal(got[0])
	for _, bad := range []string{dataDir, credDir, "AGE-SECRET-KEY-", `"path"`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("finding carries %q: %s", bad, raw)
		}
	}
	// AC-ops-warnings-8
	if !strings.Contains(string(raw), `"check":"shared-age-key"`) || !strings.Contains(string(raw), `"severity":"`+doctorWarning+`"`) {
		t.Errorf("json: %s", raw)
	}
}
