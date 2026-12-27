package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// planted is built at run time so the file holds no secret-shaped literal (D1202).
var execPlanted = "tok" + "-" + strings.Repeat("Q7", 6)

type execFake struct {
	desc     string
	approved bool
	down     error
}

func (f execFake) Call(_ context.Context, tool string, _ map[string]any) (string, error) {
	if f.down != nil {
		return "", f.down
	}
	if tool == "secret_resolve" {
		return `{"TOKEN":{"target":"secrets/s.sops.yaml#/v","value":"` + execPlanted + `"}}`, nil
	}
	b, _ := json.Marshal(map[string]string{"content": f.desc})
	return string(b), nil
}

func (f execFake) Approved(_, slug string) (string, bool) {
	if !f.approved {
		return "", false
	}
	return contract.HashArtifactFiles([]contract.ArtifactFile{{Path: slug + ".json", Content: []byte(f.desc)}}), true
}

func (f execFake) ApprovedBinding(_, _ string) string {
	return contract.SecretBinding(map[string]string{"svc#TOKEN": "secrets/s.sops.yaml#/v"})
}

func (execFake) Environ() []string { return []string{"HOME=/h"} }

// runMCPExec runs cmdMCPExec against f and returns its exit code, its stderr
// and the launch handed to the process-replacing call (nil when none).
func runMCPExec(t *testing.T, f execFake, args ...string) (int, string, *mcpexec.Launch) {
	t.Helper()
	oldDeps, oldRun, oldErr := mcpExecDeps, mcpExecRun, os.Stderr
	var started *mcpexec.Launch
	mcpExecDeps = func() (mcpexec.Deps, error) { return f, nil }
	mcpExecRun = func(l *mcpexec.Launch) (int, error) { started = l; return 0, nil }
	r, w, _ := os.Pipe()
	os.Stderr = w
	code := cmdMCPExec(args)
	w.Close()
	os.Stderr = oldErr
	mcpExecDeps, mcpExecRun = oldDeps, oldRun
	out, _ := io.ReadAll(r)
	return code, string(out), started
}

const execDesc = `{"type":"stdio","command":"srv","env":{"API_TOKEN":"${secret:svc#TOKEN}"}}`

func TestMCPExecStartsApprovedDescriptor(t *testing.T) {
	code, stderr, l := runMCPExec(t, execFake{desc: execDesc, approved: true}, "kb-a/svc")
	if code != 0 || l == nil {
		t.Fatalf("code %d, launch %v, stderr %q", code, l, stderr)
	}
	if got := strings.Join(l.Env, "\n"); !strings.Contains(got, "API_TOKEN="+execPlanted) {
		t.Fatal("the child environment lacks the secret")
	}
	if strings.Contains(stderr, execPlanted) {
		t.Fatal("stderr carries the secret")
	}
}

func TestMCPExecRefusesWithoutStartingAnything(t *testing.T) {
	cases := map[string]struct {
		f    execFake
		args []string
		code int
		want string
	}{
		"not approved": {execFake{desc: execDesc}, []string{"kb-a/svc"}, 1, "not approved"},
		"unreachable":  {execFake{desc: execDesc, approved: true, down: errors.New("dial: refused")}, []string{"kb-a/svc"}, 1, "the MCP server was not started"},
		"bad ref":      {execFake{}, []string{"svc"}, 2, "not [<server>/]<kb>/<slug>"},
		"no argument":  {execFake{}, nil, 2, "usage"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			code, stderr, l := runMCPExec(t, c.f, c.args...)
			if code != c.code || l != nil || !strings.Contains(stderr, c.want) {
				t.Fatalf("code %d (want %d), started %v, stderr %q (want %q)", code, c.code, l != nil, stderr, c.want)
			}
		})
	}
}

// TestMCPExecReplacesTheProcess re-executes the test binary: the helper calls
// Launch.Exec on a child that prints its environment and exits with a code.
func TestMCPExecReplacesTheProcess(t *testing.T) {
	if os.Getenv("CARTO_EXEC_HELPER") == "parent" {
		l := &mcpexec.Launch{Command: os.Args[0], Args: []string{"-test.run=^TestMCPExecChild$"},
			Env: []string{"CARTO_EXEC_HELPER=child", "API_TOKEN=" + execPlanted}}
		code, err := l.Exec()
		if err != nil {
			os.Stderr.WriteString(err.Error())
		}
		os.Exit(code)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMCPExecReplacesTheProcess$")
	cmd.Env = append(os.Environ(), "CARTO_EXEC_HELPER=parent")
	out, err := cmd.Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("exit code did not propagate: %v", err)
	}
	if !strings.Contains(string(out), "child sees "+execPlanted) {
		t.Fatalf("the child did not see the secret: %q", out)
	}
	if strings.Contains(strings.Join(cmd.Args, " "), execPlanted) {
		t.Fatal("the secret is in the arguments")
	}
}

func TestMCPExecChild(t *testing.T) {
	if os.Getenv("CARTO_EXEC_HELPER") != "child" {
		t.Skip("helper")
	}
	os.Stdout.WriteString("child sees " + os.Getenv("API_TOKEN") + "\n")
	os.Exit(7)
}

// TestMCPExecBridgesHTTPDescriptor: an http descriptor goes to the bridge, not
// to the process-replacing call, and a bridge failure is exit 1 on stderr.
func TestMCPExecBridgesHTTPDescriptor(t *testing.T) {
	desc := `{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer ${secret:svc#TOKEN}"}}`
	old := mcpExecBridge
	defer func() { mcpExecBridge = old }()
	var got *mcpexec.Launch
	mcpExecBridge = func(_ context.Context, l *mcpexec.Launch) error { got = l; return nil }
	code, stderr, started := runMCPExec(t, execFake{desc: desc, approved: true}, "kb-a/svc")
	if code != 0 || got == nil || started != nil || got.Headers["Authorization"] != "Bearer "+execPlanted {
		t.Fatalf("code %d, bridged %v, exec'd %v, stderr %q", code, got != nil, started != nil, stderr)
	}
	mcpExecBridge = func(context.Context, *mcpexec.Launch) error { return errors.New("plain http refused") }
	code, stderr, _ = runMCPExec(t, execFake{desc: desc, approved: true}, "kb-a/svc")
	if code != 1 || !strings.Contains(stderr, "plain http refused") || strings.Contains(stderr, execPlanted) {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
}

// execPathFake adds to execFake what a launch of a descriptor citing
// placeholders needs: the approved binding and the resolution.
type execPathFake struct {
	execFake
	paths   map[string]string
	binding string
	targets map[string]string
}

func (f execPathFake) ResolvePlaceholder(_ context.Context, _, kind, key string) (string, bool) {
	v, ok := f.paths[kind+":"+key]
	return v, ok
}

func (f execPathFake) ApprovedPaths(_, _ string) (string, map[string]string) {
	return f.binding, f.targets
}

func runMCPExecPaths(t *testing.T, f execPathFake, args ...string) (int, string, *mcpexec.Launch) {
	t.Helper()
	oldDeps, oldRun, oldErr := mcpExecDeps, mcpExecRun, os.Stderr
	var started *mcpexec.Launch
	mcpExecDeps = func() (mcpexec.Deps, error) { return f, nil }
	mcpExecRun = func(l *mcpexec.Launch) (int, error) { started = l; return 0, nil }
	r, w, _ := os.Pipe()
	os.Stderr = w
	code := cmdMCPExec(args)
	w.Close()
	os.Stderr = oldErr
	mcpExecDeps, mcpExecRun = oldDeps, oldRun
	out, _ := io.ReadAll(r)
	return code, string(out), started
}

// `mcp exec` starts the descriptor with its placeholders resolved to the paths
// the approval bound, and refuses when they moved (#2493).
func TestMCPExecExpandsPlaceholdersOfTheApprovedPaths(t *testing.T) {
	root := t.TempDir()
	desc := `{"type":"stdio","command":"srv","args":["--directory","{{repo:tool-x}}"]}`
	entries := map[string]string{"repo:tool-x": root}
	f := execPathFake{execFake: execFake{desc: desc, approved: true}, paths: entries,
		binding: contract.PlaceholderBinding(entries), targets: entries}
	code, stderr, l := runMCPExecPaths(t, f, "kb-a/svc")
	if code != 0 || l == nil || len(l.Args) != 2 || l.Args[1] != root {
		t.Fatalf("code %d, launch %+v, stderr %q", code, l, stderr)
	}

	moved := execPathFake{execFake: f.execFake, paths: map[string]string{"repo:tool-x": t.TempDir()}, binding: f.binding, targets: entries}
	code, stderr, l = runMCPExecPaths(t, moved, "kb-a/svc")
	if code == 0 || l != nil || !strings.Contains(stderr, "cartographer approve mcp svc --kb kb-a") {
		t.Fatalf("a moved resolution: code %d, launch %v, stderr %q", code, l, stderr)
	}
	gone := execPathFake{execFake: f.execFake, paths: map[string]string{}, binding: f.binding, targets: entries}
	if code, stderr, l = runMCPExecPaths(t, gone, "kb-a/svc"); code == 0 || l != nil || !strings.Contains(stderr, "repo:tool-x") {
		t.Fatalf("an unresolved placeholder: code %d, launch %v, stderr %q", code, l, stderr)
	}
}

// The production Deps resolve through the descriptor's own KB: the operator's
// `paths:` entry first, then that KB's declaration, never another KB's.
func TestCLIMCPExecDepsResolveThroughTheDescriptorsKB(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	declared := filepath.Join(home, "own")
	if err := os.MkdirAll(declared, 0o755); err != nil {
		t.Fatal(err)
	}
	mapped := t.TempDir()
	cfg := &clientconfig.Config{Paths: map[string]string{"mapped": mapped}}
	regs := map[string]*contract.PathRegistry{
		"kb-a": {Paths: map[string]contract.PathDecl{"declared": {Default: "~/own"}}},
	}
	d := cliMCPExecDeps{cfg: cfg, scoped: map[string]func(kind, key string) (string, bool){},
		registry: func(_ context.Context, kb string) (*contract.PathRegistry, error) { return regs[kb], nil }}
	ctx := context.Background()
	if got, ok := d.ResolvePlaceholder(ctx, "kb-a", "path", "mapped"); !ok || got != mapped {
		t.Errorf("operator mapping = %q, %v", got, ok)
	}
	if got, ok := d.ResolvePlaceholder(ctx, "kb-a", "path", "declared"); !ok || got != declared {
		t.Errorf("own KB declaration = %q, %v", got, ok)
	}
	if got, ok := d.ResolvePlaceholder(ctx, "kb-b", "path", "declared"); ok {
		t.Errorf("another KB's declaration resolved: %q", got)
	}
}

// A sync_pull that fails is told apart from a key nobody declared.
func TestCLIMCPExecDepsReportAFailedRegistryPull(t *testing.T) {
	d := cliMCPExecDeps{cfg: &clientconfig.Config{}, scoped: map[string]func(kind, key string) (string, bool){}, regErr: map[string]error{},
		registry: func(context.Context, string) (*contract.PathRegistry, error) { return nil, errors.New("server down") }}
	if _, ok := d.ResolvePlaceholder(context.Background(), "kb-a", "path", "declared"); ok {
		t.Fatal("resolved with no registry")
	}
	if err := d.RegistryError("kb-a"); err == nil || !strings.Contains(err.Error(), "server down") {
		t.Fatalf("RegistryError = %v", err)
	}
}
