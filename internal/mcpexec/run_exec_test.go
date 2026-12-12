//go:build !windows

package mcpexec

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const execSkillMD = "---\nname: deploy\ndescription: Use when testing.\nrun_env:\n" +
	"  - \"API_TOKEN=${secret:services/svc#TOKEN}\"\n" +
	"  - \"MODE=fast\"\n---\nbody\n"

// execFixture prepares a skill whose script is body, over the run_env above.
type execFixture struct {
	t      *testing.T
	f      *runFixture
	d      *revealDeps
	rd     RunDeps
	p      *Prepared
	stdout bytes.Buffer
	stderr bytes.Buffer
}

func newExecFixture(t *testing.T, skillMD, body string) *execFixture {
	t.Helper()
	x := &execFixture{t: t, f: newRunFixture(t), d: runEnvDeps()}
	x.f.arts = []contract.Artifact{{
		Kind: "skill", Name: "deploy", Source: "kb:kb-a",
		Files: []contract.ArtifactFile{
			{Path: "SKILL.md", Content: []byte(skillMD)},
			{Path: "scripts/go.sh", Content: []byte(body), Executable: true},
		},
	}}
	x.rd = x.f.deps
	x.rd.Deps = x.d
	p, err := PrepareRun(context.Background(), x.rd, "kb-a/deploy/scripts/go.sh")
	if err != nil {
		t.Fatal(err)
	}
	x.p = p
	t.Cleanup(p.Cleanup)
	return x
}

func (x *execFixture) run(args ...string) (int, error) {
	x.t.Helper()
	x.stdout.Reset()
	x.stderr.Reset()
	return RunScript(context.Background(), x.rd, x.p, args, nil, &x.stdout, &x.stderr)
}

func (x *execFixture) removed() {
	x.t.Helper()
	if _, err := os.Stat(x.p.Dir); !os.IsNotExist(err) {
		x.t.Fatalf("the private directory is still there: %v", err)
	}
	assertNoRunDir(x.t, x.f)
}

func outEnv(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// AC-secrets-run-38
func TestRunScriptEnvironmentAndExitCodes(t *testing.T) {
	x := newExecFixture(t, execSkillMD, "#!/bin/sh\nenv\npwd\nexit \"${1:-0}\"\n")
	status, err := x.run("3")
	if err != nil || status != 3 {
		t.Fatalf("status %d, err %v", status, err)
	}
	env := outEnv(x.stdout.String())
	for _, k := range []string{"BASH_ENV", "ENV", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "CARTOGRAPHER_TOKENS", "HOST_VAR", "UNDECLARED"} {
		if _, has := env[k]; has {
			t.Fatalf("%s reached the script", k)
		}
	}
	if env["HOME"] != "/acct" || env["USER"] != "acct" || env["LOGNAME"] != "acct" || env["LC_ALL"] != "C" || env["PATH"] != runDefaultPath || env["MODE"] != "fast" {
		t.Fatalf("allow-list or entries wrong: %v", env)
	}
	if env["API_TOKEN"] != redactedText {
		t.Fatalf("the secret entry is not in the script's environment: %q", env["API_TOKEN"])
	}
	wd, _ := filepath.EvalSymlinks(x.p.Dir)
	if !strings.Contains(x.stdout.String(), filepath.Base(wd)) {
		t.Fatalf("the script did not start in the skill directory: %q", x.stdout.String())
	}
	x.removed()

	x = newExecFixture(t, execSkillMD, "#!/bin/sh\nexit 0\n")
	if status, err := x.run(); err != nil || status != 0 {
		t.Fatalf("status %d, err %v", status, err)
	}
	x.removed()
}

// AC-secrets-run-38
func TestRunScriptStatusOfASignalAndOfAStartFailure(t *testing.T) {
	x := newExecFixture(t, execSkillMD, "#!/bin/sh\nkill -TERM $$\nsleep 5\n")
	if status, err := x.run(); err != nil || status != 128+int(syscall.SIGTERM) {
		t.Fatalf("a signaled script: status %d, err %v", status, err)
	}
	x.removed()

	x = newExecFixture(t, execSkillMD, "#!/nonexistent-interpreter-dir/sh\necho hi\n")
	status, err := x.run()
	if err == nil || status != 127 {
		t.Fatalf("a missing interpreter: status %d, err %v", status, err)
	}
	if strings.Contains(err.Error(), planted) {
		t.Fatalf("a value in a message: %v", err)
	}
	x.removed()

	x = newExecFixture(t, execSkillMD, "\x00\x01\x02 not a program\n")
	status, err = x.run()
	if err == nil || status != 126 {
		t.Fatalf("a file that cannot be executed: status %d, err %v", status, err)
	}
	x.removed()
}

// A script's own 125 is its own: run prints no refusal line for it.
func TestRunScriptOwn125IsQuiet(t *testing.T) {
	x := newExecFixture(t, execSkillMD, "#!/bin/sh\nexit 125\n")
	status, err := x.run()
	if err != nil || status != 125 || x.stderr.Len() != 0 || strings.Contains(x.stdout.String(), "cartographer run:") {
		t.Fatalf("status %d, err %v, stderr %q", status, err, x.stderr.String())
	}
	x.removed()
}

// AC-secrets-run-39
func TestRunScriptMasksBothStreams(t *testing.T) {
	// One-byte writes through printf, the whole value, and the value with a
	// final newline removed by the shell.
	body := `#!/bin/sh
v="$API_TOKEN"
printf 'a:'; printf '%s' "$v"; printf '\n'
printf 'b:'; printf '%s' "$v" | fold -w1 | while IFS= read -r c || [ -n "$c" ]; do printf '%s' "$c"; done; printf '\n'
printf 'c:' >&2; printf '%s' "$v" >&2; printf '\n' >&2
printf 'd:' >&2; printf '%s' "$v" | fold -w1 | while IFS= read -r c || [ -n "$c" ]; do printf '%s' "$c" >&2; done; printf '\n' >&2
`
	x := newExecFixture(t, execSkillMD, body)
	status, err := x.run()
	if err != nil || status != 0 {
		t.Fatalf("status %d, err %v", status, err)
	}
	if got, want := x.stdout.String(), "a:<redacted>\nb:<redacted>\n"; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
	if got, want := x.stderr.String(), "c:<redacted>\nd:<redacted>\n"; got != want {
		t.Fatalf("stderr %q, want %q", got, want)
	}
	x.removed()
}

// Documented limit, pinned (see also AC-secrets-run-33 in mask_test.go): a value split between the two
// streams is not caught.
func TestRunScriptValueSplitBetweenStreamsPasses(t *testing.T) {
	body := "#!/bin/sh\nprintf '%s' \"" + planted[:8] + "\"\nprintf '%s' \"" + planted[8:] + "\" >&2\n"
	x := newExecFixture(t, execSkillMD, body)
	if _, err := x.run(); err != nil {
		t.Fatal(err)
	}
	if x.stdout.String() != planted[:8] || x.stderr.String() != planted[8:] {
		t.Fatalf("stdout %q stderr %q", x.stdout.String(), x.stderr.String())
	}
	x.removed()
}

// AC-secrets-run-40
func TestRunScriptHasNoControllingTerminal(t *testing.T) {
	x := newExecFixture(t, execSkillMD, "#!/bin/sh\nif (: </dev/tty) 2>/dev/null; then echo tty; else echo notty; fi\n")
	if status, err := x.run(); err != nil || status != 0 {
		t.Fatalf("status %d, err %v", status, err)
	}
	if x.stdout.String() != "notty\n" {
		t.Fatalf("the script has a terminal: %q", x.stdout.String())
	}
	x.removed()
}

// AC-secrets-run-40: a signal reaches the child's group and
// the held tail is dropped after it.
func TestRunScriptForwardsASignalAndDropsTheHeldTail(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	body := "#!/bin/sh\nprintf 'start\\n'\nprintf '%s' \"" + planted[:6] + "\"\n: > \"" + ready + "\"\nwhile :; do sleep 1; done\n"
	x := newExecFixture(t, execSkillMD, body)
	go func() {
		for i := 0; i < 500; i++ {
			if _, err := os.Stat(ready); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	status, err := x.run()
	if err != nil || status != 128+int(syscall.SIGTERM) {
		t.Fatalf("status %d, err %v", status, err)
	}
	if x.stdout.String() != "start\n" {
		t.Fatalf("the held tail was not dropped: %q", x.stdout.String())
	}
	x.removed()
}

// blockingDeps answers a secret call by raising SIGTERM against the process and
// then waiting for its context: a slow secret_resolve that only a signal ends.
type blockingDeps struct {
	*revealDeps
}

func (b *blockingDeps) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	if tool == "secret_resolve" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		<-ctx.Done()
		return "", ctx.Err()
	}
	return b.revealDeps.Call(ctx, tool, args)
}

// AC-secrets-run-40: a signal that arrives while the secrets are being read
// ends the read and the run, 128+n, with the directory removed.
func TestRunScriptSignalDuringTheSecretReadEndsTheRun(t *testing.T) {
	x := newExecFixture(t, execSkillMD, "#!/bin/sh\necho must-not-run\n")
	x.rd.Deps = &blockingDeps{revealDeps: x.d}
	done := make(chan struct{})
	var status int
	var err error
	go func() { status, err = x.run(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the signal did not end the secret read")
	}
	if err != nil || status != 128+int(syscall.SIGTERM) {
		t.Fatalf("status %d, err %v", status, err)
	}
	if x.stdout.Len() != 0 {
		t.Fatalf("the script ran: %q", x.stdout.String())
	}
	x.removed()
}

// processGone is true when pid no longer runs (a zombie nobody reaped is gone).
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(b), ") Z")
}

// AC-secrets-run-40: the signal reaches the child's whole group, not only the
// script's pid: a background child that outlives sh is gone after it.
func TestRunScriptSignalReachesAChildOfTheScript(t *testing.T) {
	dir := t.TempDir()
	pidFile, ready := filepath.Join(dir, "pid"), filepath.Join(dir, "ready")
	body := "#!/bin/sh\nsleep 300 &\necho $! > \"" + pidFile + ".tmp\"\nmv \"" + pidFile + ".tmp\" \"" + pidFile + "\"\n: > \"" + ready + "\"\nwait\n"
	x := newExecFixture(t, execSkillMD, body)
	go func() {
		for i := 0; i < 500; i++ {
			if _, err := os.Stat(ready); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	status, err := x.run()
	raw, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err != nil || status != 128+int(syscall.SIGTERM) {
		t.Fatalf("status %d, err %v", status, err)
	}
	for i := 0; i < 100 && !processGone(pid); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !processGone(pid) {
		t.Fatalf("the background child %d outlived the signal", pid)
	}
}

// AC-secrets-run-40: a background process that keeps the pipe open does not
// hold run.
func TestRunScriptBackgroundHolderDoesNotHang(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	body := "#!/bin/sh\nsleep 30 &\necho $! > \"" + pidFile + "\"\necho done\n"
	x := newExecFixture(t, execSkillMD, body)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	start := time.Now()
	status, err := x.run()
	if err != nil || status != 0 || x.stdout.String() != "done\n" {
		t.Fatalf("status %d, err %v, stdout %q", status, err, x.stdout.String())
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("run waited for the background process: %v", time.Since(start))
	}
	x.removed()
}

// AC-secrets-run-41: a refusal before the start prints no value and starts
// nothing; the directory goes with it.
func TestRunScriptRefusalsHoldNoValue(t *testing.T) {
	short := "xq7Zk"
	cases := map[string]func(x *execFixture){
		"value too short": func(x *execFixture) { x.d.fakeDeps.secrets["services/svc#TOKEN"] = short },
		"target moved":    func(x *execFixture) { x.d.moveOnFirst = true },
		"no approval binding": func(x *execFixture) {
			x.d.fakeDeps.binding = ""
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "started")
			x := newExecFixture(t, execSkillMD, "#!/bin/sh\n: > \""+marker+"\"\n")
			mutate(x)
			status, err := x.run()
			var r *RunRefusal
			if !errors.As(err, &r) || status != RunRefusedStatus || !strings.HasPrefix(err.Error(), "cartographer run: ") {
				t.Fatalf("status %d, err %v", status, err)
			}
			for _, v := range []string{planted, short} {
				if strings.Contains(err.Error(), v) || strings.Contains(x.stdout.String()+x.stderr.String(), v) {
					t.Fatalf("a value in a message: %v", err)
				}
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the script was started")
			}
			x.removed()
		})
	}
	t.Run("bad run_env", func(t *testing.T) {
		x := newExecFixture(t, "---\nname: deploy\ndescription: Use when testing.\nrun_env: A=b\n---\nbody\n", "#!/bin/sh\nexit 0\n")
		status, err := x.run()
		if status != RunRefusedStatus || err == nil || x.d.calls != 0 {
			t.Fatalf("status %d, err %v, secret calls %d", status, err, x.d.calls)
		}
		x.removed()
	})
	t.Run("windows seam", func(t *testing.T) {
		x := newExecFixture(t, execSkillMD, "#!/bin/sh\nexit 0\n")
		x.rd.GOOS = "windows"
		status, err := x.run()
		if status != RunRefusedStatus || err == nil {
			t.Fatalf("status %d, err %v", status, err)
		}
		x.removed()
	})
}
