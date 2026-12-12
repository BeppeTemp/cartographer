package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

const secretListSentinel = "SENTINEL-secret-list-value"

type secretListOut struct {
	Concepts []secretListRow `json:"concepts"`
	Legacy   []secretListRow `json:"legacy"`
}

type secretListRow struct {
	ID          string            `json:"id"`
	Invalid     bool              `json:"invalid"`
	Names       []string          `json:"names"`
	Targets     map[string]string `json:"targets"`
	Source      string            `json:"source"`
	Authority   *bool             `json:"authority"`
	Decryptable *bool             `json:"decryptable"`
}

func (o secretListOut) concept(id string) (secretListRow, bool) {
	for _, r := range o.Concepts {
		if r.ID == id {
			return r, true
		}
	}
	return secretListRow{}, false
}

func (o secretListOut) legacy(id string) (secretListRow, bool) {
	for _, r := range o.Legacy {
		if r.ID == id {
			return r, true
		}
	}
	return secretListRow{}, false
}

func sopsFileFor(recipient string) string {
	return "a: ENC[AES256_GCM,data:" + secretListSentinel + ",type:str]\nsops:\n  age:\n    - recipient: " + recipient + "\n      enc: x\n  mac: x\n"
}

// secretListHarness builds a KB whose key file holds the public key age1server,
// four sops files (one the key opens, one it does not, a symlink and an over-cap
// file), and one concept of each shape secret_list reports.
func secretListHarness(t *testing.T) *resolverHarness {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "kb-a.age")
	if err := os.WriteFile(keyFile, []byte("# public key: age1server\nAGE-SECRET-KEY-1X\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := resolverServer(t, keyFile)
	secrets := filepath.Join(h.k.Root, "secrets")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("open.sops.yaml", sopsFileFor("age1server"))
	write("other.sops.yaml", sopsFileFor("age1someoneelse"))
	write("big.sops.yaml", sopsFileFor("age1server")+"# "+strings.Repeat("x", 1<<20)+"\n")
	if err := os.Symlink("open.sops.yaml", filepath.Join(secrets, "link.sops.yaml")); err != nil {
		t.Logf("no symlinks here: %v", err)
	}
	writeSecretConcept(t, h.k.Root, "refs-open", "type: Service\nsecret_refs:\n  - B=secrets/open.sops.yaml#/b\n  - A=secrets/open.sops.yaml#/a\n")
	writeSecretConcept(t, h.k.Root, "refs-other", "type: Service\nsecret_refs:\n  - A=secrets/other.sops.yaml#/a\n")
	writeSecretConcept(t, h.k.Root, "refs-link", "type: Service\nsecret_refs:\n  - A=secrets/link.sops.yaml#/a\n")
	writeSecretConcept(t, h.k.Root, "refs-big", "type: Service\nsecret_refs:\n  - A=secrets/big.sops.yaml#/a\n")
	writeSecretConcept(t, h.k.Root, "refs-absent", "type: Service\nsecret_refs:\n  - A=secrets/absent.sops.yaml#/a\n")
	writeSecretConcept(t, h.k.Root, "refs-bad", "type: Service\nsecret_refs:\n  - A=secrets/open.sops.yaml#/a\n  - not-an-entry\n")
	writeSecretConcept(t, h.k.Root, "refs-dup", "type: Service\nsecret_refs:\n  - A=secrets/open.sops.yaml#/a\n  - A=secrets/open.sops.yaml#/b\n")
	writeSecretConcept(t, h.k.Root, "refs-nohook", "type: Service\nsecret_refs:\n  - A=hook:nobody/none#k\n")
	writeSecretConcept(t, h.k.Root, "refs-hook", "type: Service\nsecret_refs:\n  - H=hook:acme/vault#prod/api\n  - F=secrets/open.sops.yaml#/f\n")
	writeSecretConcept(t, h.k.Root, "legacy-open", "type: Service\nsecrets_source: secrets/open.sops.yaml\n")
	writeSecretConcept(t, h.k.Root, "legacy-bad", "type: Service\nsecrets_source: ../outside.sops.yaml\n")
	writeSecretConcept(t, h.k.Root, "plain", "type: Note\n")
	return h
}

func (h *resolverHarness) secretList(t *testing.T, p auth.Principal) (secretListOut, string) {
	t.Helper()
	res := h.call(p, "secret_list", map[string]any{})
	text := resultText(res)
	if res.IsError {
		t.Fatalf("secret_list: %s", text)
	}
	var out secretListOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("secret_list: %v: %s", err, text)
	}
	return out, text
}

func isTrue(b *bool) bool  { return b != nil && *b }
func isFalse(b *bool) bool { return b != nil && !*b }

// AC-secrets-discovery-6: a concept's id, names, targets, authority and
// decryptable, and no secret value.
// AC-secrets-discovery-8: one malformed entry among valid ones is invalid with
// no names; a legacy concept is the file only.
// AC-secrets-discovery-9: decryptable is true only when the server's key is a
// recipient of the file; a symlink, an over-cap or an absent file is false.
func TestSecretList_ShapesAndDecryptable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	// A sops that records its invocation: the tool never runs it.
	marker := filepath.Join(t.TempDir(), "sops-ran")
	dir := t.TempDir()
	script := "#!/bin/sh\necho ran > " + "'" + marker + "'" + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := secretListHarness(t)

	out, text := h.secretList(t, resolverAdmin)
	if strings.Contains(text, secretListSentinel) || strings.Contains(text, h.k.Root) {
		t.Errorf("a value or a server path reached the result: %s", text)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("secret_list ran sops")
	}

	open, ok := out.concept("refs-open")
	if !ok || strings.Join(open.Names, ",") != "A,B" || open.Targets["A"] != "secrets/open.sops.yaml#/a" || !isTrue(open.Authority) || !isTrue(open.Decryptable) {
		t.Errorf("refs-open = %+v", open)
	}
	for _, id := range []string{"refs-other", "refs-big", "refs-absent"} {
		r, ok := out.concept(id)
		if !ok || !isFalse(r.Decryptable) || len(r.Names) != 1 {
			t.Errorf("%s = %+v, want decryptable false", id, r)
		}
	}
	if _, err := os.Lstat(filepath.Join(h.k.Root, "secrets", "link.sops.yaml")); err == nil {
		if r, ok := out.concept("refs-link"); !ok || !isFalse(r.Decryptable) {
			t.Errorf("refs-link = %+v, want decryptable false", r)
		}
	}
	for _, id := range []string{"refs-bad", "refs-dup", "refs-nohook"} {
		r, ok := out.concept(id)
		if !ok || !r.Invalid || len(r.Names) != 0 || r.Targets != nil || r.Authority != nil || r.Decryptable != nil {
			t.Errorf("%s = %+v, want invalid with no names", id, r)
		}
	}
	hook, ok := out.concept("refs-hook")
	if !ok || strings.Join(hook.Names, ",") != "F,H" || hook.Targets["H"] != "hook:acme/vault#prod/api" || !isTrue(hook.Decryptable) {
		t.Errorf("refs-hook = %+v", hook)
	}
	lo, ok := out.legacy("legacy-open")
	if !ok || lo.Source != "secrets/open.sops.yaml" || len(lo.Names) != 0 || !isTrue(lo.Decryptable) {
		t.Errorf("legacy-open = %+v", lo)
	}
	if lt, ok := out.legacy("svc-test"); !ok || !isFalse(lt.Decryptable) {
		t.Errorf("svc-test (no recipient in the file) = %+v", lt)
	}
	if r, ok := out.legacy("legacy-bad"); !ok || !r.Invalid {
		t.Errorf("legacy-bad = %+v", r)
	}
	for _, id := range []string{"plain"} {
		if _, ok := out.concept(id); ok {
			t.Errorf("%s is listed", id)
		}
	}
	for i := 1; i < len(out.Concepts); i++ {
		if out.Concepts[i-1].ID >= out.Concepts[i].ID {
			t.Errorf("concepts not sorted by id: %v", out.Concepts)
		}
	}
}

// With no key at all nothing is decryptable, and with no concept the answer is
// two empty lists, not null.
func TestSecretList_NoKeyAndEmpty(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	h.k.SetSopsAgeKeyFile("")
	out, _ := h.secretList(t, resolverAdmin)
	if r, _ := out.concept("refs-open"); !isFalse(r.Decryptable) {
		t.Errorf("no key: %+v", r)
	}
	k := setupTestKB(t)
	res, _ := toolSecretList(k).Handler(authLocalContext(), json.RawMessage(`{}`))
	if resultText(res) != `{"concepts":[],"legacy":[]}` {
		t.Errorf("empty = %s", resultText(res))
	}
}

// AC-secrets-discovery-7: a `secrets: none` caller gets authority false and the
// names and targets concept_read returns to it; a scoped caller is refused.
// AC-secrets-discovery-9 (hook part): decryptable of a hook reference is given
// only to a caller with authority.
func TestSecretList_Callers(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	caller := func(perm auth.Permission) auth.Principal {
		return auth.Principal{ID: "c", Policy: auth.Policy{Permissions: []auth.Permission{perm}}}
	}
	plain := caller(auth.Permission{KB: "kb-a", Write: true})
	none := caller(auth.Permission{KB: "kb-a", Write: true, NoSecrets: true})
	readOnly := caller(auth.Permission{KB: "kb-a"})

	for name, p := range map[string]auth.Principal{"plain": plain, "none": none, "read-only": readOnly} {
		out, _ := h.secretList(t, p)
		wantAuthority := name == "plain"
		open, ok := out.concept("refs-open")
		if !ok || isTrue(open.Authority) != wantAuthority || open.Authority == nil || len(open.Names) != 2 || open.Targets["B"] != "secrets/open.sops.yaml#/b" {
			t.Errorf("%s: refs-open = %+v", name, open)
		}
		hook, _ := out.concept("refs-hook")
		if wantAuthority != (hook.Decryptable != nil) || len(hook.Names) != 2 {
			t.Errorf("%s: refs-hook = %+v (decryptable only with authority)", name, hook)
		}
		// What concept_read shows this caller is what secret_list shows.
		read := h.call(p, "concept_read", map[string]any{"id": "refs-open"})
		for _, target := range open.Targets {
			if !strings.Contains(resultText(read), target) {
				t.Errorf("%s: concept_read does not show %s", name, target)
			}
		}
	}

	scoped := caller(auth.Permission{KB: "kb-a", Write: true, Maps: []string{"x"}})
	res := h.call(scoped, "secret_list", map[string]any{})
	if !res.IsError || !strings.Contains(resultText(res), "needs_whole_kb") {
		t.Errorf("scoped caller: %s", resultText(res))
	}
}

// AC-secrets-discovery-10: the description is short, the tool is a read, it is
// audited as one, and a call that is not an object is refused.
func TestSecretList_DescriptionAuditAndClass(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	tool := h.s.Tools()["secret_list"]
	if len(tool.Description) > 200 || !tool.ReadOnly {
		t.Errorf("tool = %q read-only %v", tool.Description, tool.ReadOnly)
	}
	if ToolRequiresWrite("secret_list") {
		t.Error("secret_list requires write")
	}
	h.secretList(t, resolverAdmin)
	b, err := os.ReadFile(h.audit)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"tool":"secret_list"`) || !strings.Contains(string(b), `"read_only":true`) {
		t.Errorf("the audit does not hold a read of secret_list:\n%s", b)
	}
	if res := h.call(resolverAdmin, "secret_list", map[string]any{"x": 1}); res.IsError && strings.Contains(resultText(res), secretListSentinel) {
		t.Error("an unexpected argument is echoed")
	}
}

// sops.FileRecipients answers nil for everything but a plain file with a clear
// sops block, and reads the key_groups form.
func TestFileRecipients_Shapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "secrets")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	groups := "a: ENC[x]\nsops:\n  key_groups:\n    - age:\n        - recipient: age1g1\n        - recipient: age1g2\n"
	for name, body := range map[string]string{"g.sops.yaml": groups, "plain.sops.yaml": "a: 1\n", "bad.sops.yaml": ": : :\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := sops.FileRecipients(root, "secrets/g.sops.yaml"); strings.Join(got, ",") != "age1g1,age1g2" {
		t.Errorf("key_groups recipients = %v", got)
	}
	for _, p := range []string{"secrets/plain.sops.yaml", "secrets/bad.sops.yaml", "secrets/missing.sops.yaml", "../x", "/abs"} {
		if got := sops.FileRecipients(root, p); got != nil {
			t.Errorf("%s: %v, want nil", p, got)
		}
	}
	if err := os.Symlink("g.sops.yaml", filepath.Join(dir, "l.sops.yaml")); err == nil {
		if got := sops.FileRecipients(root, "secrets/l.sops.yaml"); got != nil {
			t.Errorf("symlink: %v, want nil", got)
		}
	}
}
