package sops

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fakeSOPS(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake sops script requires a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func kbWithSecret(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secrets", "app.sops.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// #1274: sops picks its store from the extension of the file it is given, so
// the temporary copy must keep the target's (a copy without one is read as
// JSON and every set on an existing YAML file failed).
func TestSetTemporaryCopyKeepsTheTargetExtension(t *testing.T) {
	// $3 is the file: set --value-stdin <file> <selector>.
	fakeSOPS(t, `case "$3" in *.yaml) ;; *) echo "bad store" >&2; exit 1;; esac
cat >/dev/null
printf 'pw: ENC[new]\nsops:\n  mac: x\n' > "$3"
`)
	root := kbWithSecret(t, "pw: ENC[old]\nsops:\n  mac: x\n")
	for i := 0; i < 2; i++ {
		if err := Set(root, "secrets/app.sops.yaml", "/pw", "v"); err != nil {
			t.Fatalf("set #%d: %v", i, err)
		}
	}
}

// The same with the real sops: a key set twice on an existing file.
func TestSetTwiceOnExistingFileRealSOPS(t *testing.T) {
	root := t.TempDir()
	realSOPSFixtureRun(t, root)
}

// realSOPSFixtureRun is the body of the test above, on root. It skips when
// sops or age-keygen is missing, so no caller can forget one of the two.
func realSOPSFixtureRun(t *testing.T, root string) {
	t.Helper()
	if !Available() {
		t.Skip("sops is not installed")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen is not installed")
	}
	keyFile := filepath.Join(t.TempDir(), "k.age")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen: %v: %s", err, out)
	}
	pub, err := exec.Command("age-keygen", "-y", keyFile).Output()
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, root, "creation_rules:\n  - path_regex: ^secrets/.*\\.sops\\.yaml$\n    age: "+strings.TrimSpace(string(pub))+"\n")
	env := AgeKeyEnv(keyFile)
	if err := Create(root, "secrets/app.sops.yaml", "/PW", "one", keyFile, env...); err != nil {
		t.Fatalf("create: %v\nsops stderr: %s", err, sopsStderr(root))
	}
	for _, v := range []string{"two", "three"} {
		if err := Set(root, "secrets/app.sops.yaml", "/PW", v, env...); err != nil {
			t.Fatalf("set %s: %v", v, err)
		}
	}
	sf, err := Decrypt(root, "secrets/app.sops.yaml", env...)
	if err != nil || sf.Values["PW"] != "three" {
		t.Fatalf("decrypt: %v %v", err, sf)
	}
}

// #1337: the server drops sops stderr (it may echo a value), so a failure of
// the real-sops tests re-runs the same encrypt on a dummy document to show why.
func sopsStderr(root string) string {
	cmd := exec.Command("sops", "--config", filepath.Join(root, ".sops.yaml"), "encrypt", "--filename-override", "secrets/app.sops.yaml", "--input-type", "yaml", "--output-type", "yaml")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader("dummy: x\n")
	out, _ := cmd.CombinedOutput()
	return strings.TrimSpace(string(out))
}

// #1337: sops matches the creation rules against the path relative to the
// config and reads its cwd from the OS, so a KB reached through a symlink
// (macOS t.TempDir is /var -> /private/var) matched no rule and every create
// failed with "sops encrypt failed".
func TestCreateThroughASymlinkedKBRootRealSOPS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "kb-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	realSOPSFixtureRun(t, link)
}

func TestSetFailureNamesTheStepWithoutSOPSOutput(t *testing.T) {
	fakeSOPS(t, "echo 'secret-diagnostic /srv/private/path' >&2; exit 1\n")
	root := kbWithSecret(t, "pw: ENC[old]\nsops:\n  mac: x\n")
	err := Set(root, "secrets/app.sops.yaml", "/pw", "v")
	if err == nil || err.Error() != "sops set failed on secrets/app.sops.yaml" {
		t.Fatalf("err = %v", err)
	}
}

// #2847: a sops older than 3.11 rejects `set --value-stdin`; secret_set names
// the cause and the floor like decrypt does (#2826), without sops's output.
func TestSetOldSOPSNamesTheMinimumVersion(t *testing.T) {
	fakeSOPS(t, "echo 'Error: unknown flag: --value-stdin secret-diagnostic' >&2; exit 1\n")
	root := kbWithSecret(t, "pw: ENC[old]\nsops:\n  mac: x\n")
	err := Set(root, "secrets/app.sops.yaml", "/pw", "v")
	if !errors.Is(err, ErrUsage) || !strings.Contains(err.Error(), MinVersion) || strings.Contains(err.Error(), "secret-diagnostic") {
		t.Fatalf("err = %v", err)
	}
	// The detail reaches the server log: the marker is in no error of the chain.
	if d := Detail(err); strings.Contains(d, "secret-diagnostic") || strings.Contains(fmt.Sprintf("%+v", err), "secret-diagnostic") {
		t.Fatalf("detail holds sops output: %q", d)
	}
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), "secret-diagnostic") {
			t.Fatalf("chain holds sops output: %q", e.Error())
		}
	}
}

// #2847: the create path of secret_set names the floor too, and keeps sops's
// stderr out of every error of the chain.
func TestCreateOldSOPSNamesTheMinimumVersion(t *testing.T) {
	root := t.TempDir()
	const pub = "age1examplepublickeyexamplepublickeyexamplepublickeyexamplepub"
	keyFile := filepath.Join(t.TempDir(), "k.age")
	if err := os.WriteFile(keyFile, []byte("# public key: "+pub+"\nAGE-SECRET-KEY-NOTREAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, root, "creation_rules:\n  - path_regex: ^secrets/.*\\.sops\\.yaml$\n    age: "+pub+"\n")
	fakeSOPS(t, "echo 'Error: unknown flag: --filename-override secret-diagnostic' >&2; exit 1\n")
	err := Create(root, "secrets/app.sops.yaml", "/PW", "v", keyFile)
	if !errors.Is(err, ErrUsage) || !strings.Contains(err.Error(), MinVersion) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(Detail(err), "secret-diagnostic") || strings.Contains(fmt.Sprintf("%+v", err), "secret-diagnostic") {
		t.Fatalf("detail holds sops output: %q", Detail(err))
	}
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), "secret-diagnostic") {
			t.Fatalf("chain holds sops output: %q", e.Error())
		}
	}
}

// #1278: names restricts resolution; a broken reference nobody asked for is
// not touched, and an undeclared name is "unknown name".
func TestResolveNamedRestrictsToTheNamedRefs(t *testing.T) {
	fakeSOPS(t, "echo 'pw: hunter2'\n")
	root := kbWithSecret(t, "sops: {}\n")
	refs := []SecretRef{
		{Name: "PW", SOPSFile: "secrets/app.sops.yaml", SOPSKey: "/pw"},
		{Name: "X", SOPSFile: "secrets/missing.sops.yaml", SOPSKey: "/x"},
	}
	got, err := ResolveNamed(root, refs, []string{"PW"})
	if err != nil || got["PW"] != "hunter2" || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := ResolveNamed(root, refs, []string{"ZZ"}); !errors.Is(err, ErrUnknownName) || strings.Contains(err.Error(), "ZZ") {
		t.Fatalf("undeclared name: %v", err)
	}
	// Without names every reference is resolved, so the broken one is found,
	// named, and carries no server path.
	_, err = ResolveNamed(root, refs, nil)
	if err == nil || err.Error() != "reference X: secrets/missing.sops.yaml not found" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(Detail(err), root) {
		t.Errorf("the detail for the log should keep the full path: %q", Detail(err))
	}
}

func TestDecryptFailureCarriesNoServerPath(t *testing.T) {
	fakeSOPS(t, "echo \"Failed to get the data key: $HOME/.config/sops/age/keys.txt\" >&2; exit 128\n")
	root := kbWithSecret(t, "sops: {}\n")
	_, err := Decrypt(root, "secrets/app.sops.yaml")
	if !errors.Is(err, ErrDecrypt) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "keys.txt") || strings.Contains(err.Error(), "Failed") || strings.Contains(err.Error(), os.TempDir()) {
		t.Errorf("leaks sops output or a path: %q", err)
	}
	if !strings.Contains(Detail(err), "keys.txt") {
		t.Errorf("the log detail lost the sops output: %q", Detail(err))
	}
}

// A name asked twice is resolved once, not reported as unknown.
func TestResolveNamedRepeatedNameIsResolvedOnce(t *testing.T) {
	fakeSOPS(t, "echo 'pw: hunter2'\n")
	root := kbWithSecret(t, "sops: {}\n")
	refs := []SecretRef{{Name: "PW", SOPSFile: "secrets/app.sops.yaml", SOPSKey: "/pw"}}
	got, err := ResolveNamed(root, refs, []string{"PW", "PW"})
	if err != nil || got["PW"] != "hunter2" {
		t.Fatalf("got %v, %v", got, err)
	}
}

// #2826: sops's own usage error is ErrUsage, never ErrDecrypt, and names the floor.
func TestDecryptUsageErrorIsNotADecryptFailure(t *testing.T) {
	fakeSOPS(t, "echo 'Error: no file specified' >&2; exit 1\n")
	root := kbWithSecret(t, "k: ENC[x]\nsops:\n  age:\n    - recipient: age1aaa\n      enc: x\n  lastmodified: now\n  mac: ENC[m]\n  version: 3.9.4\n")
	_, err := Decrypt(root, "secrets/app.sops.yaml")
	if !errors.Is(err, ErrUsage) || errors.Is(err, ErrDecrypt) || !strings.Contains(err.Error(), MinVersion) {
		t.Fatalf("err = %v", err)
	}
}
