package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/repodocs"
)

// runFakeDeps answers nothing: a skill without run_env asks the server for
// no value.
type runFakeDeps struct{}

func (runFakeDeps) Call(context.Context, string, map[string]any) (string, error) {
	return "", os.ErrInvalid
}
func (runFakeDeps) Approved(string, string) (string, bool) { return "", false }
func (runFakeDeps) ApprovedBinding(string, string) string  { return "" }
func (runFakeDeps) TokenEnv() string                       { return "CARTOGRAPHER_TOKENS" }
func (runFakeDeps) Environ() []string                      { return []string{"HOME=/h", "USER=user"} }

const runTestSkillMD = "---\nname: deploy\ndescription: Use when testing.\n---\nbody\n"

// stubRunDeps replaces the production wiring with a one-skill manifest.
func stubRunDeps(t *testing.T, script string, approved bool) {
	t.Helper()
	old := runDepsFn
	t.Cleanup(func() { runDepsFn = old })
	clientDir := t.TempDir()
	runDepsFn = func() (mcpexec.RunDeps, error) {
		return mcpexec.RunDeps{
			Deps: runFakeDeps{},
			Manifest: func(context.Context, string) ([]contract.Artifact, error) {
				return []contract.Artifact{{
					Kind: "skill", Name: "deploy", Source: "kb:kb-a",
					Files: []contract.ArtifactFile{
						{Path: "SKILL.md", Content: []byte(runTestSkillMD)},
						{Path: "scripts/go.sh", Content: []byte(script), Executable: true},
					},
				}}, nil
			},
			ApprovalStands: func(contract.Artifact) bool { return approved },
			ClientDir:      clientDir,
		}, nil
	}
}

func TestRunUsageAndHelp(t *testing.T) {
	var code int
	errOut := withStderr(t, func() { code = run([]string{"run", "-h"}) })
	if code != 0 || !strings.Contains(errOut, "usage: cartographer run [<server>/]<kb>/<skill>/<script>") {
		t.Fatalf("-h = %d, %q", code, errOut)
	}
	errOut = withStderr(t, func() { code = run([]string{"run"}) })
	if code != 2 || !strings.Contains(errOut, "usage:") {
		t.Fatalf("no argument = %d, %q", code, errOut)
	}
}

// AC-secrets-run-42: an unapproved or changed skill exits 125 with a
// `cartographer run:` line, and nothing runs.
func TestRunRefusesAnUnapprovedSkillWith125(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("run is refused on windows before the approval is read")
	}
	stubRunDeps(t, "#!/bin/sh\necho ran\n", false)
	var code int
	var errOut string
	out := withStdout(t, func() { errOut = withStderr(t, func() { code = run([]string{"run", "kb-a/deploy/scripts/go.sh"}) }) })
	if code != 125 || !strings.HasPrefix(errOut, "cartographer run: ") || !strings.Contains(errOut, "not approved") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if out != "" {
		t.Fatalf("something ran: %q", out)
	}
}

// AC-secrets-run-42: the arguments after the reference are the script's,
// verbatim (a later --help included), and its exit code is the command's.
func TestRunPassesArgumentsVerbatimAndExitsWithTheScriptCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("run is not supported on windows")
	}
	stubRunDeps(t, "#!/bin/sh\nfor a in \"$@\"; do echo \"[$a]\"; done\nexit 7\n", true)
	var code int
	var errOut string
	out := withStdout(t, func() {
		errOut = withStderr(t, func() { code = run([]string{"run", "kb-a/deploy/scripts/go.sh", "--help", "-x", "a b", "kb-a/x"}) })
	})
	if code != 7 {
		t.Fatalf("exit = %d, want the script's 7; stderr %q", code, errOut)
	}
	if want := "[--help]\n[-x]\n[a b]\n[kb-a/x]\n"; out != want {
		t.Fatalf("arguments = %q, want %q", out, want)
	}
}

func TestRunMissingScriptIs125(t *testing.T) {
	stubRunDeps(t, "#!/bin/sh\n", true)
	var code int
	errOut := withStderr(t, func() { code = run([]string{"run", "kb-a/deploy/scripts/nope.sh"}) })
	if code != 125 || !strings.Contains(errOut, "cartographer run:") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}

// AC-secrets-run-43: run is dispatched and listed (main_test.go compares the
// table, the switch and the docs), and the docs section and the bundled skill
// cite secret_list.
func TestRunDocsAndBundledSkillNameSecretList(t *testing.T) {
	root, err := repodocs.Root()
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"docs/configurator.md",
		"docs/skills-services-secrets.md",
		"internal/skillbundle/bundled/cartographer-cli/SKILL.md",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		if !strings.Contains(s, "cartographer run") {
			t.Errorf("%s does not document `cartographer run`", rel)
		}
		if !strings.Contains(s, "secret_list") {
			t.Errorf("%s does not cite `secret_list`", rel)
		}
	}
	found := false
	for _, c := range subcommands {
		if c.name == "run" {
			found = true
		}
	}
	if !found {
		t.Error("run is not in the usage table")
	}
}
