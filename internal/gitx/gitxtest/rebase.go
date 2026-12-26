package gitxtest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// HookRebase puts first in PATH a `git` that runs the real one and gives
// `rebase --autostash` the prepare-commit-msg hook (a shell script body), so a
// test can fail a rebase the server started: serverConfig empties
// core.hooksPath, and only a -c on the command line wins over it. With once,
// only the first rebase has the hook. after is shell run when that git ends.
// Not for a parallel test.
func HookRebase(t testing.TB, hook string, once bool, after string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the failing git is a shell script")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not in PATH")
	}
	dir := t.TempDir()
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	used := filepath.Join(dir, "used")
	guard := "true"
	if once {
		guard = fmt.Sprintf("[ ! -e '%s' ]", used)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
*"rebase --autostash"*)
	if %s; then
		: > '%s'
		'%s' -c core.hooksPath='%s' "$@"
		status=$?
		%s
		exit $status
	fi ;;
esac
exec '%s' "$@"
`, guard, used, real, hooks, after, real)
	for path, body := range map[string]string{
		filepath.Join(dir, "git"):                  script,
		filepath.Join(hooks, "prepare-commit-msg"): "#!/bin/sh\n" + hook + "\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
