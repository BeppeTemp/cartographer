package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/sops"
)

// echoSOPS puts a fake sops on PATH that prints its stdin and its arguments on
// stderr and exits 1: what a hostile or broken binary does with the value.
func echoSOPS(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ncat >&2\necho \"$@\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// captureLog collects what the server logs while the test runs.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// AC-secrets-discovery-1: a sentinel passed through the failure paths of the
// secret tools is in none of the caller's error, the audit resources, the
// commit history and the server log.
// AC-secrets-discovery-3: a sops failure reaches the caller as a text without
// the stderr of sops, and the write path logs nothing of it.
func TestSecretValuesNeverEchoed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	echoSOPS(t)
	logs := captureLog(t)
	sentinel := fmt.Sprintf("SENTINEL-%d", time.Now().UnixNano())
	// A name the path and pointer grammars accept, so the sops layer is reached.
	pathSentinel := "secrets/" + strings.ReplaceAll(sentinel, "-", "") + ".sops.yaml"

	k := secretRefsKB(t)
	k.AuthName = "kb-a"
	if err := os.WriteFile(filepath.Join(k.Root, pathSentinel), []byte("a: ENC[x]\nsops:\n  mac: x\n  age: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	check := func(what string, res ToolResult) {
		t.Helper()
		text := resultText(res)
		if strings.Contains(text, sentinel) || strings.Contains(text, strings.ReplaceAll(sentinel, "-", "")) {
			t.Errorf("%s: the answer repeats the sentinel: %q", what, text)
		}
	}

	// Row 1: secret_set with the sentinel as path, key and value.
	for name, args := range map[string]map[string]any{
		"bad path":          {"path": sentinel, "key": "/k", "value": "v"},
		"bad pointer":       {"path": "secrets/app.sops.yaml", "key": sentinel, "value": "v"},
		"existing file":     {"path": pathSentinel, "key": "/" + sentinel, "value": sentinel},
		"new file":          {"path": "secrets/" + strings.ReplaceAll(sentinel, "-", "") + "n.sops.yaml", "key": "/" + sentinel, "value": sentinel},
		"value as sentinel": {"path": "secrets/app.sops.yaml", "key": "/k", "value": sentinel},
	} {
		res := callSecretTool(t, toolSecretSet(k), args)
		check("secret_set "+name, res)
		for _, v := range res.AuditResources {
			if strings.Contains(v, sentinel) && args["path"] == sentinel {
				t.Errorf("secret_set %s: the audit holds a refused path", name)
			}
		}
		if raw, _ := json.Marshal(args); len(extractResources("secret_set", raw)) != 0 {
			t.Errorf("secret_set %s: the audit reads the raw call", name)
		}
	}
	k.SetSopsAgeKeyFile("")
	check("secret_set without a key", callSecretTool(t, toolSecretSet(k), map[string]any{"path": sentinel, "key": sentinel, "value": sentinel}))

	// Row 1, the package: the key and the value never reach an error.
	if err := sops.Set(k.Root, "secrets/app.sops.yaml", "/"+sentinel, sentinel); err != nil {
		for _, s := range []string{err.Error(), sops.Detail(err)} {
			if strings.Contains(s, sentinel) {
				t.Errorf("sops.Set repeats the sentinel: %q", s)
			}
		}
	}

	// Row 2: secret_resolve with the sentinel as concept_id and as a name.
	k = secretRefsKB(t)
	k.AuthName = "kb-a"
	check("resolve concept_id", callSecretTool(t, toolSecretResolve(k), map[string]any{"concept_id": sentinel}))
	check("resolve concept_id, path form", callSecretTool(t, toolSecretResolve(k), map[string]any{"concept_id": "../" + sentinel}))
	// AC-secrets-discovery-4: the answer to an undeclared name lists the declared ones.
	res := callSecretTool(t, toolSecretResolve(k), map[string]any{"concept_id": "svc-refs", "names": []string{sentinel}})
	check("resolve names[0]", res)
	if !res.IsError || !strings.Contains(resultText(res), "unknown name; the concept declares: PW, X") {
		t.Errorf("unknown name = %q", resultText(res))
	}
	writeSecretConcept(t, k.Root, "svc-legacy", "type: Service\nsecrets_source: secrets/app.sops.yaml\n")
	check("resolve legacy names[0]", callSecretTool(t, toolSecretResolve(k), map[string]any{"concept_id": "svc-legacy", "names": []string{sentinel}}))

	// Row 3: secret_refs entries.
	for _, entry := range []string{"NAME=" + sentinel, sentinel, sentinel + "=secrets/f.sops.yaml#/k", "A=hook:" + sentinel + "#k", "A=hook:acme/x#" + sentinel} {
		_, _, err := parseSecretRefs([]string{entry}, nil)
		if err == nil {
			continue
		}
		if strings.Contains(err.Error(), sentinel) {
			t.Errorf("parseSecretRefs(%q) repeats the sentinel: %q", entry, err)
		}
	}
	// AC-secrets-discovery-2: a refused entry is told by position and form.
	_, _, err := parseSecretRefs([]string{"A=secrets/a.sops.yaml#/a", "NAME=" + sentinel}, nil)
	if err == nil || !strings.Contains(err.Error(), "entry 2") || !strings.Contains(err.Error(), "NAME=secrets/file.sops.yaml#/json-pointer") || strings.Contains(err.Error(), sentinel) {
		t.Errorf("a bad entry is refused with %v", err)
	}

	if strings.Contains(logs.String(), sentinel) {
		t.Errorf("the server log holds the sentinel: %q", logs.String())
	}
	if out := gitOut(t, k, "log", "--all", "--format=%B"); strings.Contains(out, sentinel) {
		t.Errorf("the history holds the sentinel")
	}
}
