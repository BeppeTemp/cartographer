package contract

import "testing"

// AC-secrets-run-1: every interpreter, path spelling, flag and wrapper.
func TestMCPShellCommand_Detected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, command string
		args          []string
		interp, flag  string
	}{
		{"sh", "sh", []string{"-c", "x"}, "sh", "-c"},
		{"bash abs", "/bin/bash", []string{"-c", "x"}, "bash", "-c"},
		{"zsh", "zsh", []string{"-c", "x"}, "zsh", "-c"},
		{"dash", "dash", []string{"-c", "x"}, "dash", "-c"},
		{"ksh", "ksh", []string{"-c", "x"}, "ksh", "-c"},
		{"fish", "/usr/bin/fish", []string{"-c", "x"}, "fish", "-c"},
		{"ash", "ash", []string{"-c", "x"}, "ash", "-c"},
		{"csh", "csh", []string{"-c", "x"}, "csh", "-c"},
		{"tcsh", "tcsh", []string{"-c", "x"}, "tcsh", "-c"},
		{"mksh", "mksh", []string{"-c", "x"}, "mksh", "-c"},
		{"version suffix", "bash5", []string{"-c", "x"}, "bash", "-c"},
		{"dotted version", "/usr/bin/bash-5.2", []string{"-c", "x"}, "bash", "-c"},
		{"combined -lc", "bash", []string{"-lc", "x"}, "bash", "-lc"},
		{"combined -ec", "sh", []string{"-ec", "x"}, "sh", "-ec"},
		{"combined -xc", "sh", []string{"-xc", "x"}, "sh", "-xc"},
		{"login then -c", "bash", []string{"--login", "-c", "x"}, "bash", "-c"},
		{"-o takes a value", "bash", []string{"-o", "pipefail", "-c", "x"}, "bash", "-c"},
		{"cmd /c", "cmd", []string{"/c", "dir"}, "cmd", "/c"},
		{"cmd.exe windows path", `C:\Windows\System32\cmd.exe`, []string{"/C", "dir"}, "cmd", "/C"},
		{"cmd /s /c", "cmd.exe", []string{"/s", "/c", "dir"}, "cmd", "/c"},
		{"cmd /k", "cmd", []string{"/k", "dir"}, "cmd", "/k"},
		{"powershell -Command", "powershell", []string{"-Command", "x"}, "powershell", "-Command"},
		{"PWSH.EXE", "PWSH.EXE", []string{"-EncodedCommand", "eA=="}, "pwsh", "-EncodedCommand"},
		{"pwsh after options", "pwsh", []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-command", "x"}, "pwsh", "-command"},
		{"cluster ending in o takes a value", "bash", []string{"-euo", "pipefail", "-c", "x"}, "bash", "-c"},
		{"-eo", "bash", []string{"-eo", "pipefail", "-c", "x"}, "bash", "-c"},
		{"-uo", "sh", []string{"-uo", "pipefail", "-c", "x"}, "sh", "-c"},
		{"-xo", "sh", []string{"-xo", "pipefail", "-c", "x"}, "sh", "-c"},
		{"+eo", "bash", []string{"+eo", "pipefail", "-c", "x"}, "bash", "-c"},
		{"-co: c then o", "bash", []string{"-co", "pipefail", "x"}, "bash", "-co"},
		{"env -S", "env", []string{"-S", "bash -c 'x'"}, "bash", "-c"},
		{"env -S attached", "env", []string{"-Sbash -c x"}, "bash", "-c"},
		{"env --split-string=", "env", []string{"--split-string=FOO=1 sh -c x"}, "sh", "-c"},
		{"env --split-string value", "env", []string{"--split-string", "sh -c x"}, "sh", "-c"},
		{"env -iS cluster", "env", []string{"-iS", "bash -c x"}, "bash", "-c"},
		{"env -vS cluster", "env", []string{"-vS", "sh -c x"}, "sh", "-c"},
		{"env -vS attached", "env", []string{"-vSsh -c x"}, "sh", "-c"},
		{"env -a value", "env", []string{"-a", "name", "sh", "-c", "x"}, "sh", "-c"},
		{"env --argv0 value", "env", []string{"--argv0", "name", "sh", "-c", "x"}, "sh", "-c"},
		{"env -P value", "env", []string{"-P", "/usr/bin", "sh", "-c", "x"}, "sh", "-c"},
		{"env -uNAME attached", "env", []string{"-uNAME", "sh", "-c", "x"}, "sh", "-c"},
		{"cmd /d/c", "cmd", []string{"/d/c", "calc"}, "cmd", "/d/c"},
		{"cmd /d/s/c", "cmd.exe", []string{"/d/s/c", "calc"}, "cmd", "/d/s/c"},
		{"env --", "env", []string{"--", "bash", "-c", "x"}, "bash", "-c"},
		{"pwsh option values", "pwsh", []string{"-ExecutionPolicy", "Bypass", "-c", "x"}, "pwsh", "-c"},
		{"powershell option values", "powershell.exe", []string{"-WindowStyle", "Hidden", "-WorkingDirectory", "C:\\x", "-Command", "x"}, "powershell", "-Command"},
		{"quoted windows path", `"C:\Windows\System32\cmd.exe"`, []string{"/c", "dir"}, "cmd", "/c"},
		{"trailing dot", "cmd.exe.", []string{"/c", "dir"}, "cmd", "/c"},
		{"rbash", "rbash", []string{"-c", "x"}, "rbash", "-c"},
		{"yash", "yash", []string{"-c", "x"}, "yash", "-c"},
		{"xonsh", "xonsh", []string{"-c", "x"}, "xonsh", "-c"},
		{"nu", "nu", []string{"-c", "x"}, "nu", "-c"},
		{"env sh", "env", []string{"sh", "-c", "x"}, "sh", "-c"},
		{"env with options", "/usr/bin/env", []string{"-i", "A=b", "-u", "C", "bash", "-c", "x"}, "bash", "-c"},
		{"busybox sh", "busybox", []string{"sh", "-c", "x"}, "sh", "-c"},
		{"placeholder command", "{{repo:tools}}/sh", []string{"-c", "x"}, "sh", "-c"},
	} {
		interp, flag, ok := MCPShellCommand(tc.command, tc.args)
		if !ok || interp != tc.interp || flag != tc.flag {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q, true)", tc.name, interp, flag, ok, tc.interp, tc.flag)
		}
	}
}

// AC-secrets-run-2: what is not a hit, and every documented limit asserted as
// "not detected, documented": a later change that closes one is deliberate.
func TestMCPShellCommand_NotDetected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, command string
		args          []string
	}{
		{"node", "node", []string{"-c", "x"}},
		{"-C is not -c", "bash", []string{"-C", "x"}},
		{"flag belongs to the script", "bash", []string{"run.sh", "-c", "x"}},
		{"after --", "bash", []string{"--", "-c", "x"}},
		{"shell without a flag", "bash", nil},
		{"sh script", "sh", []string{"script.sh"}},
		{"bash -s", "bash", []string{"-s"}},
		{"powershell -File", "pwsh", []string{"-File", "x.ps1", "-Command"}},
		{"env alone", "env", nil},
		{"limit: 8.3 short name", "BASH~1.EXE", []string{"-c", "x"}},
		{"limit: .cmd suffix", "bash.cmd", []string{"-c", "x"}},
		{"limit: .com suffix", "cmd.com", []string{"/c", "x"}},
		{"cmd cluster without c or k", "cmd", []string{"/d/s", "calc"}},
		{"env of a program", "env", []string{"FOO=1", "srv", "-c", "x"}},
		{"busybox of a program", "busybox", []string{"ls", "-c"}},
		{"cmd args that are not flags", "cmd", []string{"echo", "/c"}},
		// Documented limits (R133a): not detected.
		{"limit: attached cmd flag", "cmd", []string{`/c"echo hi"`}},
		{"limit: cmd flag glued to the string", "cmd", []string{"/cecho"}},
		{"limit: powershell -com", "powershell", []string{"-com", "x"}},
		{"limit: powershell -enc", "powershell", []string{"-enc", "eA=="}},
		{"pwsh positional is a script file", "pwsh", []string{"script.ps1", "-c", "x"}},
		{"limit: powershell bare string is -Command", "powershell", []string{"echo hi"}},
		{"limit: powershell unknown option value", "pwsh", []string{"-NoSuchOption", "val", "-c", "x"}},
		{"limit: env -S with a split string with quoting", "env", []string{"-S", "'bash -c' x"}},
		{"limit: wsl", "wsl", []string{"-e", "sh", "-c", "x"}},
		{"limit: xargs", "xargs", []string{"sh", "-c", "x"}},
		{"limit: python -c", "python", []string{"-c", "print(1)"}},
		{"limit: node -e", "node", []string{"-e", "1"}},
		{"limit: perl -e", "perl", []string{"-e", "1"}},
		{"limit: ruby -e", "ruby", []string{"-e", "1"}},
	} {
		if interp, flag, ok := MCPShellCommand(tc.command, tc.args); ok {
			t.Errorf("%s: detected (%q, %q)", tc.name, interp, flag)
		}
	}
	// An http descriptor never starts a command.
	spec, err := ParseMCPServerSpec("srv", []byte(`{"type":"http","url":"https://example.com/mcp"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := spec.ShellCommand(); ok {
		t.Error("an http descriptor is a hit")
	}
}

// AC-secrets-run-3: the parser stays lenient, so a descriptor already in a KB
// keeps syncing; the refusal is the write gate's.
func TestParseMCPServerSpec_ShellStillParses(t *testing.T) {
	t.Parallel()
	spec, err := ParseMCPServerSpec("srv", []byte(`{"type":"stdio","command":"bash","args":["-c","srv | tee log"]}`))
	if err != nil {
		t.Fatalf("a shell descriptor must still parse: %v", err)
	}
	if interp, flag, ok := spec.ShellCommand(); !ok || interp != "bash" || flag != "-c" {
		t.Errorf("ShellCommand = (%q, %q, %v)", interp, flag, ok)
	}
}
