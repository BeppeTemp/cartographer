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

func (h *resolverHarness) usedBy(p auth.Principal, target string) ToolResult {
	return h.call(p, "secret_list", map[string]any{"used_by": target})
}

func usedByIDs(t *testing.T, res ToolResult) []string {
	t.Helper()
	if res.IsError {
		t.Fatalf("used_by: %s", resultText(res))
	}
	var out struct {
		UsedBy   string   `json:"used_by"`
		Concepts []string `json:"concepts"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatal(err)
	}
	return out.Concepts
}

// AC-secrets-discovery-11: a file gives every concept citing any of its
// pointers and every secrets_source naming it; file#/pointer only the exact
// citations; the hook form works.
// AC-secrets-discovery-14: a target no concept cites is an empty list, a
// malformed one an error.
func TestSecretListUsedBy_Lookup(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	join := func(ids []string) string { return strings.Join(ids, ",") }
	if got := join(usedByIDs(t, h.usedBy(resolverAdmin, "secrets/open.sops.yaml"))); got != "legacy-open,refs-hook,refs-open" {
		t.Errorf("file = %q (refs-bad and refs-dup do not parse)", got)
	}
	if got := join(usedByIDs(t, h.usedBy(resolverAdmin, "secrets/open.sops.yaml#/a"))); got != "refs-open" {
		t.Errorf("pointer = %q", got)
	}
	if got := join(usedByIDs(t, h.usedBy(resolverAdmin, "hook:acme/vault#prod/api"))); got != "refs-hook" {
		t.Errorf("hook = %q", got)
	}
	for _, target := range []string{"secrets/nobody.sops.yaml", "secrets/open.sops.yaml#/nope", "hook:acme/vault#other"} {
		if got := usedByIDs(t, h.usedBy(resolverAdmin, target)); len(got) != 0 {
			t.Errorf("%s = %v, want empty", target, got)
		}
	}
	for _, bad := range []string{"", "x", "secrets/x.sops.yaml#nopointer", "secrets/x.txt", "hook:acme#k", "hook:acme/vault", "hook:acme/vault#", "../secrets/x.sops.yaml"} {
		res := h.usedBy(resolverAdmin, bad)
		if !res.IsError || resultText(res) != errUsedByTarget {
			t.Errorf("%q: %q", bad, resultText(res))
		}
	}
}

// AC-secrets-discovery-12: the audit holds the validated target; a refused one
// is in neither the result, the audit nor the log.
func TestSecretListUsedBy_Audit(t *testing.T) {
	h := secretListHarness(t)
	logs := captureLog(t)
	usedByIDs(t, h.usedBy(resolverAdmin, "secrets/open.sops.yaml#/a"))
	for _, bad := range []string{secretListSentinel, "secrets/x.sops.yaml#" + secretListSentinel, "hook:" + secretListSentinel} {
		res := h.usedBy(resolverAdmin, bad)
		if !res.IsError || strings.Contains(resultText(res), secretListSentinel) {
			t.Errorf("%q: %q", bad, resultText(res))
		}
	}
	b, err := os.ReadFile(h.audit)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"used_by":"secrets/open.sops.yaml#/a"`) {
		t.Errorf("the audit holds no validated target:\n%s", b)
	}
	if strings.Contains(string(b), secretListSentinel) || strings.Contains(logs.String(), secretListSentinel) {
		t.Errorf("a refused target reached the audit or the log:\n%s\n%s", b, logs)
	}
	if _, ok := auditResourceFields["secret_list"]; ok {
		t.Error("used_by must be audited through withResultAudit, not auditResourceFields")
	}
}

// AC-secrets-discovery-13: three queries answer the same empty list, and the
// lookup neither runs sops nor opens a file under secrets/.
func TestSecretListUsedBy_NeverTouchesSecretsFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	marker := filepath.Join(t.TempDir(), "sops-ran")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte("#!/bin/sh\necho ran > '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := secretListHarness(t)
	// A file the lookup could not open: an unreadable directory (a no-op for root).
	secrets := filepath.Join(h.k.Root, "secrets")
	if err := os.Chmod(secrets, 0); err == nil {
		t.Cleanup(func() { _ = os.Chmod(secrets, 0o755) })
	}
	var answers []string
	for _, target := range []string{"secrets/absent-file.sops.yaml", "secrets/other.sops.yaml#/x", "secrets/open.sops.yaml#/uncited"} {
		answers = append(answers, resultText(h.usedBy(resolverAdmin, target)))
	}
	for i, a := range answers {
		if !strings.Contains(a, `"concepts":[],`) {
			t.Errorf("answer %d = %s", i, a)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the lookup ran sops")
	}
}

// AC-secrets-discovery-5: the error of a concept with no declaration points at
// secret_list.
func TestSecretResolve_NoDeclarationNamesSecretList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake sops")
	}
	// The resolution checks for the sops binary before it reads the declaration.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := secretListHarness(t)
	res := h.call(resolverAdmin, "secret_resolve", map[string]any{"concept_id": "plain"})
	if !res.IsError || !strings.Contains(resultText(res), "secret_list shows which concepts declare secrets") {
		t.Errorf("error = %q", resultText(res))
	}
}

// A caller without authority learns neither the state of a file nor which hook
// resolvers the server has: decryptable is absent for it, and a configured and
// an unconfigured hook read alike (list and used_by).
func TestSecretList_NoAuthorityLearnsNoServerState(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	none := auth.Principal{ID: "c", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true, NoSecrets: true}}}}

	out, text := h.secretList(t, none)
	if strings.Contains(text, `"decryptable"`) {
		t.Errorf("decryptable reached a caller without authority: %s", text)
	}
	for _, id := range []string{"refs-hook", "refs-nohook"} {
		row, ok := out.concept(id)
		if !ok || row.Invalid || len(row.Names) == 0 {
			t.Errorf("%s = %+v, want the same shape configured or not", id, row)
		}
	}
	if got := strings.Join(usedByIDs(t, h.usedBy(none, "hook:nobody/none#k")), ","); got != "refs-nohook" {
		t.Errorf("used_by an unconfigured hook = %q", got)
	}
	if got := strings.Join(usedByIDs(t, h.usedBy(none, "hook:acme/vault#prod/api")), ","); got != "refs-hook" {
		t.Errorf("used_by a configured hook = %q", got)
	}

	// With authority the same two differ, and decryptable is there.
	out, text = h.secretList(t, resolverAdmin)
	if row, _ := out.concept("refs-nohook"); !row.Invalid {
		t.Errorf("refs-nohook with authority = %+v, want invalid", row)
	}
	if row, _ := out.legacy("legacy-open"); row.Decryptable == nil {
		t.Errorf("legacy-open with authority has no decryptable: %s", text)
	}
}

// parseUsedBy applies the printable, bounded rules of a hook key to the pointer
// and to the hook segments, so nothing odd is echoed or audited.
func TestSecretListUsedBy_RefusesUnprintableAndOversized(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	long := strings.Repeat("a", maxSecretHookKey+1)
	for _, bad := range []string{
		"secrets/open.sops.yaml#/a\x01b",
		"secrets/open.sops.yaml#/a\u200bb",
		"secrets/open.sops.yaml#/" + long,
		"hook:acme/" + long + "#k",
		"hook:acme/vault\x07#k",
		"hook:acme/vault#" + long,
	} {
		res := h.usedBy(resolverAdmin, bad)
		if !res.IsError || resultText(res) != errUsedByTarget {
			t.Errorf("%q: %q", bad, resultText(res))
		}
	}
}

// used_by reads the frontmatter as written: a concept that also cites an
// unconfigured hook is found by its file pointer and by that hook, and an
// authority caller and one without get the same answer.
func TestSecretListUsedBy_IgnoresResolverStateAndCaller(t *testing.T) {
	t.Parallel()
	h := secretListHarness(t)
	writeSecretConcept(t, h.k.Root, "mixed", "type: Service\nsecret_refs:\n  - P=secrets/open.sops.yaml#/pw\n  - V=hook:nobody/none#kv/app\n")
	none := auth.Principal{ID: "c", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "kb-a", Write: true, NoSecrets: true}}}}
	for _, target := range []string{"secrets/open.sops.yaml#/pw", "hook:nobody/none#kv/app"} {
		admin := strings.Join(usedByIDs(t, h.usedBy(resolverAdmin, target)), ",")
		plain := strings.Join(usedByIDs(t, h.usedBy(none, target)), ",")
		if !strings.Contains(admin, "mixed") || admin != plain {
			t.Errorf("%s: authority %q, no authority %q", target, admin, plain)
		}
	}
	out, _ := h.secretList(t, resolverAdmin)
	if row, _ := out.concept("mixed"); !row.Invalid {
		t.Errorf("the listing for an authority caller keeps invalid: %+v", row)
	}
}
