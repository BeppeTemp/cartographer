package repodocs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// #2932: scripts/helm-push.sh pushes the same package again only when the registry does not yet
// show the manifest helm is tagging, gives up after its last pause and retries no other failure.
func TestHelmPush(t *testing.T) {
	needBash(t)
	// The fake helm appends its arguments to FAKE_CALLS and fails with FAKE_ERROR for the first
	// FAKE_FAILURES calls, then answers as a push does, on stderr.
	helm := `#!/usr/bin/env bash
echo "$*" >>"$FAKE_CALLS"
if [ "$(grep -c . "$FAKE_CALLS")" -le "$FAKE_FAILURES" ]; then echo "$FAKE_ERROR" >&2; exit 1; fi
printf 'Pushed: example.test/charts/demo:1.0.0\nDigest: sha256:abc\n' >&2
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "helm"), []byte(helm), 0o755); err != nil {
		t.Fatal(err)
	}
	const notShown = `Error: failed to perform "Tag" on destination: sha256:abc: not found`
	cases := []struct {
		name, answer    string
		failures, calls int
		ok              bool
	}{
		{"succeeds after two such answers", notShown, 2, 3, true},
		{"gives up after the last pause", notShown, 99, 4, false},
		{"another error is not retried", `Error: failed to authorize: 403 Forbidden`, 99, 1, false},
		{"not found elsewhere is not retried", `Error: chart.tgz: not found`, 99, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			cmd := exec.Command("bash", filepath.Join(repoRoot(t), "scripts", "helm-push.sh"), "demo-1.0.0.tgz", "oci://example.test/charts")
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HELM_PUSH_PAUSES=0 0 0",
				"FAKE_CALLS="+calls, "FAKE_ERROR="+c.answer, "FAKE_FAILURES="+strconv.Itoa(c.failures))
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if (err == nil) != c.ok {
				t.Fatalf("err = %v, want success %v; stderr:\n%s", err, c.ok, stderr.String())
			}
			got, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Repeat("push demo-1.0.0.tgz oci://example.test/charts\n", c.calls); string(got) != want {
				t.Errorf("helm calls:\n%swant %d of the same push", got, c.calls)
			}
			if c.ok {
				if want := "Pushed: example.test/charts/demo:1.0.0\nDigest: sha256:abc\n"; stdout.String() != want {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
			} else if stdout.Len() != 0 || !strings.Contains(stderr.String(), c.answer) {
				t.Errorf("a failed push must print helm's answer on stderr only; stdout %q, stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}
