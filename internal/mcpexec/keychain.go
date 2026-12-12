package mcpexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/procattr"
)

// KeychainReader is implemented by a Deps that reads a personal secret from the
// OS keychain of this machine (`${keychain:<service>/<account>}`). A Deps that
// does not implement it gets osKeychain, so existing fakes keep compiling.
type KeychainReader interface {
	Read(ctx context.Context, service, account string) (string, error)
}

// keychainTimeout (a var for the tests only) bounds one read: the reader is killed past it, no orphan.
var keychainTimeout = 10 * time.Second

// Seams for the tests. keychainGOOS is runtime.GOOS; keychainRun runs the
// reader with exactly the environment it is given and answers its stdout and
// exit status (an error only when it could not be run or was killed).
var (
	keychainGOOS = runtime.GOOS
	keychainRun  = runKeychainTool
	keychainStat = os.Stat
)

// keychainMaxValue caps what a reader may print (64 KiB).
const keychainMaxValue = 64 << 10

var errKeychainTooLong = errors.New("the reader printed more than 64 KiB")

// keychainToolDirs is where the Linux reader is looked for, and nowhere else:
// never PATH, which a descriptor's environment or a user shell can bend. A
// tool installed elsewhere (a nix profile, ~/.local/bin) is not found: the
// documented limit.
var keychainToolDirs = []string{"/usr/bin", "/usr/local/bin", "/bin"}

// keychainEnvNames is every variable a reader inherits, on any system. The
// Cartographer token variable and everything else the launcher holds stay out.
var keychainEnvNames = []string{"HOME", "USER", "LOGNAME", "LANG"}

// keychainLinuxEnvNames are the extra ones secret-tool needs to reach the
// session bus of the user's keyring.
var keychainLinuxEnvNames = []string{"DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR"}

// osKeychain reads the keychain with the system tool: `security` on macOS,
// `secret-tool` on Linux. Nothing here writes the keychain, and a value is
// never put in an argv or in an error. Windows is not supported yet.
type osKeychain struct{}

// keychainSupported reports whether this OS has a reader. It is asked before a
// launch reads anything, so an unsupported machine fails first.
func keychainSupported() error {
	switch keychainGOOS {
	case "darwin", "linux":
		return nil
	}
	return fmt.Errorf("keychain references are not supported on %s yet; use a ${secret:...} reference or a ${VAR}", keychainGOOS)
}

func (osKeychain) Read(ctx context.Context, service, account string) (string, error) {
	id := service + "/" + account
	if err := keychainSupported(); err != nil {
		return "", err
	}
	var tool string
	var argv, names []string
	switch keychainGOOS {
	case "darwin":
		tool = "/usr/bin/security"
		argv = []string{"find-generic-password", "-s", service, "-a", account, "-w"}
		names = keychainEnvNames
	default:
		path, ok := findKeychainTool("secret-tool")
		if !ok {
			return "", fmt.Errorf("keychain %s: secret-tool was not found in /usr/bin, /usr/local/bin or /bin (libsecret-tools provides it)", id)
		}
		tool = path
		argv = []string{"lookup", "service", service, "account", account}
		names = append(append([]string{}, keychainEnvNames...), keychainLinuxEnvNames...)
	}
	if keychainGOOS == "darwin" {
		if _, err := keychainStat(tool); err != nil {
			return "", fmt.Errorf("keychain %s: %s was not found", id, tool)
		}
	}
	env := make([]string, 0, len(names))
	for _, n := range names {
		if v, ok := os.LookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, keychainTimeout)
	defer cancel()
	out, status, err := keychainRun(ctx, tool, argv, env)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("keychain %s: the reader did not answer in %s and was stopped", id, keychainTimeout)
		}
		if errors.Is(err, errKeychainTooLong) {
			return "", fmt.Errorf("keychain %s: the item is longer than 64 KiB", id)
		}
		return "", fmt.Errorf("keychain %s: the reader could not be run", id)
	}
	if status != 0 {
		return "", fmt.Errorf("keychain %s: %s", id, keychainStatusPhrase(keychainGOOS, status))
	}
	val := strings.TrimSuffix(string(out), "\n")
	if val == "" {
		return "", fmt.Errorf("keychain %s: the item is empty", id)
	}
	return val, nil
}

// keychainStatusPhrase is a fixed sentence per exit status: the reader's stderr
// is never echoed, so a value it might print cannot reach an error.
func keychainStatusPhrase(goos string, status int) string {
	switch {
	case goos == "darwin" && status == 44:
		return "no such item in the keychain"
	case goos == "darwin" && (status == 36 || status == 51):
		return "the keychain is locked or access was denied"
	case goos == "linux" && status == 1:
		return "no such item, or the keyring is locked or not running"
	}
	return fmt.Sprintf("the reader failed (exit %d)", status)
}

func findKeychainTool(name string) (string, bool) {
	for _, dir := range keychainToolDirs {
		p := filepath.Join(dir, name)
		if fi, err := keychainStat(p); err == nil && fi.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// runKeychainTool runs the reader with exactly env, stdout captured, stderr
// dropped (never read, never printed), and the context's deadline killing it.
func runKeychainTool(ctx context.Context, path string, argv, env []string) ([]byte, int, error) {
	cmd := procattr.Hide(exec.CommandContext(ctx, path, argv...))
	cmd.Env = env
	if len(env) == 0 {
		cmd.Env = []string{}
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	// A value is a line, never megabytes: past the cap the reader is stopped
	// and the error names no value.
	out, rerr := io.ReadAll(io.LimitReader(pipe, keychainMaxValue+1))
	if len(out) > keychainMaxValue {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, 0, errKeychainTooLong
	}
	err = cmd.Wait()
	if err == nil && rerr != nil {
		err = rerr
	}
	if err == nil {
		return out, 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ctx.Err() == nil {
		return nil, ee.ExitCode(), nil
	}
	return nil, 0, err
}
