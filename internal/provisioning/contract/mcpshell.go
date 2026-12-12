// mcpshell.go (R133a) — says when a stdio descriptor starts a shell with a
// command string (`bash -c "..."`), which the write gate refuses to add, the
// approval preview shows and lint observes.
//
// It is deliberately NOT called from parseMCPServerSpec: a descriptor already
// in a KB (or written through git) keeps parsing and syncing, only a new or a
// changed one written through the server is refused (D71 shares the parser
// between the gate and the manifest builder, so the rule lives outside it).
//
// The detection is a cheap table, not a shell parser. What it does not see is
// listed as rows of TestMCPShellCommand_NotDetected so a later change is
// deliberate: attached cmd flags (`/c"..."`, `/cecho`), PowerShell
// abbreviations (`-com`, `-enc`), shells outside the table (`wsl`), a bare PowerShell string,,
// wrappers other than env and busybox (`xargs`), `sh script.sh` and `bash -s`
// (no command string, by design), a non-shell interpreter with an inline
// program (`python -c`, `node -e`) and a descriptor written by git.

package contract

import (
	"regexp"
	"strings"
)

// shellInterpreters are the base names (lower case, `.exe` and version
// suffix removed) judged a shell; the value says which flag family applies.
var shellInterpreters = map[string]shellFamily{
	"sh": posixShell, "bash": posixShell, "zsh": posixShell, "dash": posixShell,
	"ksh": posixShell, "fish": posixShell, "ash": posixShell, "csh": posixShell,
	"tcsh": posixShell, "mksh": posixShell, "rbash": posixShell, "yash": posixShell,
	"xonsh": posixShell, "nu": posixShell,
	"cmd":        cmdShell,
	"powershell": powerShell, "pwsh": powerShell,
}

type shellFamily int

const (
	posixShell shellFamily = iota
	cmdShell
	powerShell
)

// shellCommandFlags are the exact (case-folded for the Windows families)
// command-string flags; a POSIX shell also takes any combined short flag
// that holds a `c` (shellCombinedFlag).
var shellCommandFlags = map[shellFamily][]string{
	posixShell: {"-c"},
	cmdShell:   {"/c", "/k"},
	powerShell: {"-c", "-command", "-encodedcommand"},
}

var (
	shellCombinedFlag = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	// A short-option cluster ending in o or O (`-o`, `-euo`, `+eo`, `-O`) takes the
	// next argument as its value; one holding a `c` was judged before this.
	shellClusterTakesValue = regexp.MustCompile(`^[-+][A-Za-z]*[oO]$`)
	shellVersionTail       = regexp.MustCompile(`[-.0-9]+$`)
)

// shellBase is the interpreter name of a command: the part after the last
// `/` or `\`, lower-cased, without `.exe` and without a version suffix.
func shellBase(command string) string {
	command = strings.Trim(command, " \t\"'")
	if i := strings.LastIndexAny(command, `/\`); i >= 0 {
		command = command[i+1:]
	}
	command = strings.ToLower(strings.TrimRight(command, " .\"'"))
	command = strings.TrimSuffix(command, ".exe")
	if t := shellVersionTail.FindString(command); t != command {
		command = strings.TrimSuffix(command, t)
	}
	return command
}

// MCPShellCommand answers ok when command is a shell interpreter (directly or
// behind `env` or `busybox`) and args hold a command-string flag, and names
// both. A command that cites a placeholder is judged on the text as written.
func MCPShellCommand(command string, args []string) (interpreter, flag string, ok bool) {
	base := shellBase(command)
	for {
		switch base {
		case "env":
			rest, found := envWrapped(args)
			if !found {
				return "", "", false
			}
			base, args = shellBase(rest[0]), rest[1:]
			continue
		case "busybox":
			if len(args) == 0 {
				return "", "", false
			}
			base, args = shellBase(args[0]), args[1:]
			continue
		}
		break
	}
	fam, isShell := shellInterpreters[base]
	if !isShell {
		return "", "", false
	}
	if flag, ok := shellFlagIn(fam, args); ok {
		return base, flag, true
	}
	return "", "", false
}

// envWrapped skips the options and NAME=value words of an `env` call and
// returns the command with its arguments. `-S`/`--split-string` hands env one
// argument that it splits on whitespace itself: the words are judged as if
// they had been passed apart (quoting inside the string is not interpreted).
func envWrapped(args []string) ([]string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var split string
		switch {
		case a == "-S" || a == "--split-string":
			if i+1 >= len(args) {
				return nil, false
			}
			split, i = args[i+1], i+1
		case strings.HasPrefix(a, "--split-string="):
			split = strings.TrimPrefix(a, "--split-string=")
		case strings.HasPrefix(a, "-S") && !strings.HasPrefix(a, "--"):
			split = a[2:]
		case a == "-u" || a == "-C" || a == "--unset" || a == "--chdir":
			i++ // the option takes a value
			continue
		case strings.HasPrefix(a, "-") || strings.Contains(a, "="):
			continue
		default:
			return args[i:], true
		}
		return envWrapped(append(strings.Fields(split), args[i+1:]...))
	}
	return nil, false
}

// shellFlagIn looks for a command-string flag in the arguments that precede
// the script or the program: the flag of `bash run.sh -c x` belongs to the
// script, so a POSIX shell stops at its first non-option argument.
func shellFlagIn(fam shellFamily, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch fam {
		case posixShell:
			if a == "--" {
				return "", false
			}
			if a == "-c" || shellCombinedFlag.MatchString(a) {
				return a, true
			}
			switch a {
			case "--rcfile", "--init-file":
				i++ // the option takes a value
				continue
			}
			if shellClusterTakesValue.MatchString(a) {
				i++ // `-o`, `-euo`, `+eo`: the cluster ends in an option that takes a name
				continue
			}
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				return "", false
			}
		case cmdShell:
			if slicesContainsFold(shellCommandFlags[fam], a) {
				return a, true
			}
			if !strings.HasPrefix(a, "/") {
				return "", false
			}
		case powerShell:
			if slicesContainsFold(shellCommandFlags[fam], a) {
				return a, true
			}
			if strings.EqualFold(a, "-file") || strings.EqualFold(a, "-f") {
				return "", false // what follows belongs to the script
			}
			if slicesContainsFold(powerShellValueOptions, a) {
				i++ // the option takes a value
				continue
			}
			if !strings.HasPrefix(a, "-") {
				// pwsh reads a bare first word as a script file; powershell would
				// run it as a command: not detected, a documented limit.
				return "", false
			}
		}
	}
	return "", false
}

// powerShellValueOptions take the next argument as their value.
var powerShellValueOptions = []string{
	"-executionpolicy", "-ep", "-workingdirectory", "-wd", "-windowstyle", "-w",
	"-configurationname", "-config", "-outputformat", "-o", "-of", "-inputformat", "-in", "-if",
	"-version", "-v", "-settingsfile", "-settings", "-custompipename", "-configurationfile",
}

func slicesContainsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// ShellCommand is MCPShellCommand for a descriptor: only a stdio one starts a
// local command.
func (s MCPServerSpec) ShellCommand() (interpreter, flag string, ok bool) {
	if s.Type != "stdio" {
		return "", "", false
	}
	return MCPShellCommand(s.Command, s.Args)
}
