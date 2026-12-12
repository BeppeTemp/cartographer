package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/lint"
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
		// The audit resources of every row, whatever the argument that carried it.
		for key, v := range res.AuditResources {
			// A path that passed isSecretsPath is recorded on purpose (the
			// validated one); the test names its file with the sentinel to reach sops.
			if key == "path" && isSecretsPath(v) {
				continue
			}
			if strings.Contains(v, sentinel) || strings.Contains(v, strings.ReplaceAll(sentinel, "-", "")) {
				t.Errorf("%s: the audit resource %s holds the sentinel: %q", what, key, v)
			}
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

	// Row 1, a pointer with a quote and a non-ASCII letter: no escaped form of
	// the key comes back either (the tool-side mask misses a %q-escaped text).
	odd := "/" + sentinel + "\"\u00e9"
	check("secret_set quote and non-ASCII pointer", callSecretTool(t, toolSecretSet(k), map[string]any{"path": "secrets/app.sops.yaml", "key": odd, "value": sentinel}))
	if err := sops.Set(k.Root, "secrets/app.sops.yaml", odd, sentinel); err != nil {
		for _, s := range []string{err.Error(), sops.Detail(err)} {
			if strings.Contains(s, sentinel) || strings.Contains(s, "\u00e9") {
				t.Errorf("sops.Set repeats the key: %q", s)
			}
		}
	}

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
	// Rows 4, 5 and the tool-level rows 3 and 6, with the audit file, the log and
	// the commit history, are TestSecretValuesNeverEchoed_ThroughTheServer: the
	// handlers called here commit nothing, so no history is read in this test.
}

// Row 5 (closed set of WP1), read and settled rather than tested: a plugin tool
// is a Starlark script that cannot call a secrets tool (plugintools.go refuses
// secret_resolve, secret_set and service_get with resolve_secrets), so no secret
// value reaches its error text; a plugin hook receives the call's arguments,
// never a value (the resolver is row 4); `plugin test` maps a recipe's declared
// variable NAME to CARTOGRAPHER_PLUGIN_TEST_<NAME> and the surveyor's envValue
// names the variable, never its value, in an error. None of the three paths can
// see a secret, so there is no sentinel to carry and no row.

// The rows that need the full dispatch (a resolver hook, concept_write and
// concept_batch, secret_list), so the audit file, the logs and the commits are
// real. It holds AC-secrets-discovery-4's hook-ref case.
func TestSecretValuesNeverEchoed_ThroughTheServer(t *testing.T) {
	logs := captureLog(t)
	sentinel := fmt.Sprintf("SENTINEL-%d", time.Now().UnixNano())
	bare := strings.ReplaceAll(sentinel, "-", "")

	denyReason := func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"version":1,"decision":"deny","reason":%q}`, "nope "+sentinel)
	}
	h := resolverServerAnswering(t, "", denyReason)
	writeSecretConcept(t, h.k.Root, "dossier", "type: Dossier\nsecret_refs:\n  - API=hook:acme/vault#prod/api\n  - B=hook:acme/vault#k\n")

	assertClean := func(what string, res ToolResult) {
		t.Helper()
		if strings.Contains(resultText(res), sentinel) || strings.Contains(resultText(res), bare) {
			t.Errorf("%s: the answer repeats the sentinel: %q", what, resultText(res))
		}
	}

	// Row 4: a resolver denying with a reason that carries the sentinel.
	res := h.call(resolverAdmin, "secret_resolve", map[string]any{"concept_id": "dossier", "reveal": true})
	if !res.IsError || !strings.Contains(resultText(res), "refused by the resolver") {
		t.Errorf("deny = %q", resultText(res))
	}
	assertClean("resolver deny", res)

	// AC-secrets-discovery-4, the hook-ref case: the undeclared name is listed
	// with the concept's declared names and nothing typed.
	res = h.call(resolverAdmin, "secret_resolve", map[string]any{"concept_id": "dossier", "names": []string{sentinel}})
	assertClean("hook unknown name", res)
	if !res.IsError || !strings.Contains(resultText(res), "unknown name; the concept declares: API, B") {
		t.Errorf("hook unknown name = %q", resultText(res))
	}

	// Row 4, a malformed answer (no value): a fixed sentence.
	h2 := resolverServerAnswering(t, "", func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"version":1,"junk":%q}`, sentinel)
	})
	writeSecretConcept(t, h2.k.Root, "dossier", "type: Dossier\nsecret_refs:\n  - API=hook:acme/vault#prod/api\n")
	res = h2.call(resolverAdmin, "secret_resolve", map[string]any{"concept_id": "dossier", "reveal": true})
	if !res.IsError {
		t.Errorf("a malformed answer resolved: %q", resultText(res))
	}
	assertClean("resolver malformed answer", res)

	// Row 2 for a hook concept: the sentinel as concept_id.
	assertClean("resolve concept_id on a hook KB", h.call(resolverAdmin, "secret_resolve", map[string]any{"concept_id": sentinel}))

	// Row 3: concept_write and concept_batch with secret_refs entries the
	// grammar refuses, a duplicate name and a non-list.
	entries := [][]any{
		{"NAME=" + sentinel}, {sentinel}, {sentinel + "=secrets/f.sops.yaml#/k"},
		{"A=hook:" + sentinel + "#k"}, {"A=hook:acme/x#" + sentinel},
		{"A=hook:acme/vault#k", "A=hook:acme/vault#" + sentinel},
		{"A=secrets/f.sops.yaml#/a", "A=secrets/f.sops.yaml#/" + sentinel},
	}
	for i, list := range entries {
		fm := map[string]any{"type": "Service", "title": "T", "secret_refs": list}
		id := fmt.Sprintf("row3-%d", i)
		assertClean("concept_write "+id, h.call(resolverAdmin, "concept_write", map[string]any{"id": id, "frontmatter": fm, "body": "b"}))
		bid := fmt.Sprintf("row3b-%d", i)
		assertClean("concept_batch "+bid, h.call(resolverAdmin, "concept_batch", map[string]any{"operations": []any{
			map[string]any{"op": "write", "id": bid, "frontmatter": fm, "body": "b"}}}))
	}
	for i, scalar := range []any{sentinel, map[string]any{"NAME": sentinel}} {
		fm := map[string]any{"type": "Service", "title": "T", "secret_refs": scalar}
		id := fmt.Sprintf("row3n-%d", i)
		assertClean("concept_write non-list "+id, h.call(resolverAdmin, "concept_write", map[string]any{"id": id, "frontmatter": fm, "body": "b"}))
		assertClean("concept_batch non-list "+id, h.call(resolverAdmin, "concept_batch", map[string]any{"operations": []any{
			map[string]any{"op": "write", "id": id + "b", "frontmatter": fm, "body": "b"}}}))
	}

	// Row 6: the lint findings of those pages, and secret_list and used_by over
	// them (an invalid concept is listed with no names).
	findings, err := lint.Run(h.k, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if strings.Contains(f.Message, sentinel) || strings.Contains(f.Message, bare) {
			t.Errorf("a lint finding repeats the sentinel: %q", f.Message)
		}
	}
	assertClean("secret_list", h.call(resolverAdmin, "secret_list", map[string]any{}))
	assertClean("used_by refused", h.call(resolverAdmin, "secret_list", map[string]any{"used_by": sentinel}))

	// Every surface at once: the audit file, the server log, the hook logs and
	// the commit history of the KB.
	auditBytes, err := os.ReadFile(h.audit)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	hookLogs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	// The audit records the concept_id of a secret_resolve as it was asked (a page
	// name, as for any read: tested in audit_test.go): that one field is left out.
	var auditText strings.Builder
	for _, line := range strings.Split(string(auditBytes), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["tool"] == "secret_resolve" {
			if res, ok := entry["resources"].(map[string]any); ok {
				delete(res, "concept_id")
			}
		}
		b, _ := json.Marshal(map[string]any{"line": line, "entry": entry})
		if entry != nil {
			b, _ = json.Marshal(entry)
		}
		auditText.Write(b)
		auditText.WriteByte('\n')
	}
	for what, text := range map[string]string{"audit": auditText.String(), "server log": logs.String(), "hook log": hookLogs, "history": gitOut(t, h.k, "log", "--all", "-p", "--format=%B")} {
		if strings.Contains(text, sentinel) || strings.Contains(text, bare) {
			t.Errorf("the %s holds the sentinel:\n%s", what, text)
		}
	}
	if strings.Count(gitOut(t, h.k, "log", "--all", "--format=%H"), "\n") < 1 {
		t.Error("nothing was committed: the history assertion would be vacuous")
	}
	if !strings.Contains(hookLogs, "refused") {
		t.Errorf("the refusal class is not logged: %q", hookLogs)
	}
}
