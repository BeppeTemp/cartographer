// Package service manages the cartographer MCP server as a native per-user
// service: a launchd agent on macOS, a systemd user unit on Linux, a per-user
// Scheduled Task on Windows (D217). It replaces local Docker deployment (D73).
//
// The package separates pure file generation (Render*, DefaultServerYAML,
// the path functions) from platform command execution (Manager, which runs
// launchctl/systemctl/PowerShell through an injectable runner) so the
// generation half is trivially unit-testable and the execution half is
// testable via a stubbed runner.
package service

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// packageManagerPrefixes are the directories a service's PATH must include
// beyond the platform default, in this order: the package managers that install
// the external binaries Cartographer shells out to (sops for secret
// resolution, git). Curated and fixed rather than copied from the installing
// user's shell, which would bake that user's whole environment into a service
// definition.
var packageManagerPrefixes = []string{"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"}

// platformDefaultPath is the minimal PATH a launchd job or a systemd user unit
// gets when the definition sets none.
var platformDefaultPath = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// servicePATH is the PATH written into the generated service definitions. A
// launchd job inherits a minimal PATH and a systemd user unit an equally short
// one, so a Homebrew-installed sops sits outside both and every secret
// resolution fails with "sops binary not found in PATH" — from the definition
// `service install` itself generated. The binary's own directory comes first:
// whatever installed Cartographer is the most likely place to hold its
// companions.
func servicePATH(binPath string) string { return buildPATH(binPath, nil) }

// syncServicePATH is the PATH of the scheduled sync unit. The sync probes the
// provider binaries (`opencode` lives in $HOME/.opencode/bin), which sit in the
// installing user's shell PATH and in no default one: the binary's directory
// first, then the absolute directories of the PATH of the shell that ran
// `service sync-timer install`, then the same curated ones as the server unit.
func syncServicePATH(binPath string) string {
	var shell []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.HasPrefix(d, "/") && !strings.ContainsAny(d, ":\n\r\t %\"'\\$") {
			shell = append(shell, d)
		}
	}
	return buildPATH(binPath, shell)
}

func buildPATH(binPath string, extra []string) string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || d == "." || seen[d] {
			return
		}
		seen[d] = true
		dirs = append(dirs, d)
	}
	if binPath != "" {
		// The result is the PATH of a launchd job or a systemd user unit, so it
		// is a unix path list whatever host renders it: splitting the binary's
		// directory off with the host's separator would spell it with
		// backslashes when the definition is generated from Windows.
		dir := path.Dir(filepath.ToSlash(binPath))
		add(dir)
		// A Homebrew opt link (<prefix>/opt/cartographer/bin): the prefix's own
		// bin follows, so sops and git installed with Homebrew are found.
		if path.Base(dir) == "bin" && path.Base(path.Dir(dir)) == "cartographer" && path.Base(path.Dir(path.Dir(dir))) == "opt" {
			prefix := path.Dir(path.Dir(path.Dir(dir)))
			if trustedLinkDir(filepath.FromSlash(prefix)) && trustedLinkDir(filepath.FromSlash(path.Join(prefix, "bin"))) {
				add(path.Join(prefix, "bin"))
			}
		}
	}
	for _, d := range extra {
		add(d)
	}
	for _, d := range packageManagerPrefixes {
		add(d)
	}
	for _, d := range platformDefaultPath {
		add(d)
	}
	return strings.Join(dirs, ":")
}

// RenderLaunchdPlist renders the launchd agent plist that runs
// `<binPath> serve --config <configPath>`, logging stdout/stderr to logPath.
// env are the proxy variables to record next to PATH (ProxyEnv).
func RenderLaunchdPlist(binPath, configPath, logPath string, env ...EnvVar) string {
	var extra strings.Builder
	for _, e := range env {
		fmt.Fprintf(&extra, "\n\t\t<key>%s</key>\n\t\t<string>%s</string>", xmlEscape(e.Name), xmlEscape(e.Value))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.cartographer.serve</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>serve</string>
		<string>--config</string>
		<string>%s</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>%s</string>
		<key>CARTOGRAPHER_SUPERVISED</key>
		<string>1</string>%s
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, xmlEscape(binPath), xmlEscape(configPath), xmlEscape(servicePATH(binPath)), extra.String(), xmlEscape(logPath), xmlEscape(logPath))
}

// RenderSystemdUnit renders the systemd user unit that runs
// `<binPath> serve --config <configPath>`, restarting on failure. Logs go to
// journald (the systemd default), no explicit log path. PATH is set from the
// same servicePATH the launchd plist uses, so the two definitions cannot drift.
func RenderSystemdUnit(binPath, configPath string, env ...EnvVar) string {
	var extra strings.Builder
	for _, e := range env {
		extra.WriteString("\nEnvironment=" + systemdEnvQuote(e.Name+"="+e.Value))
	}
	return fmt.Sprintf(`[Unit]
Description=Cartographer MCP server

[Service]
Environment=PATH=%s
Environment=CARTOGRAPHER_SUPERVISED=1%s
ExecStart=%s serve --config %s
Restart=on-failure

[Install]
WantedBy=default.target
`, servicePATH(binPath), extra.String(), systemdQuote(binPath), systemdQuote(configPath))
}

// xmlEscape escapes the three characters that are not legal in XML element
// text. A path is user data — `C:\R&D\bin\cartographer.exe` is a legal path —
// and an unescaped ampersand makes the whole definition unparseable, which
// Register-ScheduledTask reports as a malformed task rather than as a bad path.
//
// Quotes are deliberately left alone. They need no escaping in element text, and
// every value rendered here goes into element text, never into an attribute. A
// `&quot;` in <Arguments> would be valid XML and would still be the opposite of
// what Task Scheduler's own export writes, which is what an operator compares
// against when a task misbehaves.
func xmlEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// systemdQuote renders one ExecStart word per systemd.syntax: a path with
// nothing special stays bare, any other is double-quoted, with backslash and
// quote escaped and % and $ doubled (a specifier and a variable otherwise), so
// a path with a space stays one word (#1336).
func systemdQuote(p string) string {
	if !strings.ContainsAny(p, " \t\"'\\%$") {
		return p
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(p) + `"`
}

// systemdEnvQuote quotes one Environment= assignment: backslash and quote
// escaped, % doubled (a specifier). Unlike an ExecStart word, `$` is literal
// there, so it is not doubled.
func systemdEnvQuote(kv string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(kv) + `"`
}

// quotePath wraps a path in double quotes so a path containing a space survives
// as one argument. It is unconditional rather than conditional on whitespace:
// the value goes into <Arguments>, which Task Scheduler hands to the process as
// a single command line, and a quoted path is correct whether or not it needs to
// be — while a conditionally quoted one makes the reader (EffectiveConfigPath)
// carry two cases instead of one.
func quotePath(p string) string { return `"` + p + `"` }

// WindowsTaskArguments is the command line of the serve task after the program:
// the one the previous stable wrote, so that a task survives a downgrade.
func WindowsTaskArguments(configPath, logPath string) string {
	return fmt.Sprintf("serve --config %s --log-file %s", quotePath(configPath), quotePath(logPath))
}

// RenderWindowsTaskXML renders the Task Scheduler definition of the server
// task: `<binPath> serve --config <configPath> --log-file <logPath>`, started
// at the user's logon and restarted on failure. Sibling of RenderLaunchdPlist
// and RenderSystemdUnit (D217).
//
// Four Task Scheduler defaults would each break a long-running server, so each
// is overridden explicitly and pinned by a test:
//
//   - ExecutionTimeLimit defaults to 3 days, after which the task is killed;
//     PT0S means no limit.
//   - StopIfGoingOnBatteries and DisallowStartIfOnBatteries default to true on
//     a laptop, which would stop the MCP server the moment the charger comes
//     out.
//   - IdleSettings/StopOnIdleEnd defaults to stopping the task when the machine
//     stops being idle.
//   - MultipleInstancesPolicy defaults to IgnoreNew only in recent exports; it
//     is declared so a second Start-ScheduledTask can never produce two servers
//     competing for the same port and the same KB lock.
//
// The command line stays the one the previous stable wrote (#2094, amends D217):
// a downgrade installs a binary that does not know a newer flag, and the task
// would exit 2 on it. The proxy variables (ProxyEnv) and the supervision marker
// reach the server through the env file beside the config (EnvFilePath), which
// `serve` reads by itself.
//
// There is deliberately **no PATH**: the format cannot express one (an Exec
// action has Command, Arguments and WorkingDirectory, and nothing else), and it
// does not need to. The D156 fix exists because a launchd job inherits a minimal
// PATH that excludes Homebrew, so a Homebrew `sops` was invisible; a Scheduled
// Task registered with an interactive token inherits the user's environment,
// where the machine and user PATH from the registry — which is where
// install.ps1 and package managers put their directories — is already present.
//
// The file is UTF-8 and its XML declaration names no encoding (#328). It is
// registered through Register-ScheduledTask -Xml with the definition as a
// *string*, and a .NET string is UTF-16 in memory: a declaration claiming
// encoding="UTF-8" then contradicts the buffer Task Scheduler parses, which
// rejects it ("switch from current encoding to specified encoding not
// supported") and leaves the service unregistered. With no encoding named, the
// string parses as what it is, and EffectiveConfigPath still reads the file back
// with an ordinary UTF-8 read. windowsTaskXMLDeclaration is the one place both
// task templates take it from.
const windowsTaskXMLDeclaration = `<?xml version="1.0"?>`

// The logon trigger names userID, the user installing the service. A
// LogonTrigger with no UserId fires at *any* user's logon, and registering one
// needs administrator rights: a standard user got "Access denied" and no
// service at all. Scoped to its owner, the task is one any user may register
// for themselves — which is also the only meaning a per-user service has.
// An empty userID (the account name could not be resolved) falls back to the
// unscoped trigger rather than to no trigger.
//
// The task belongs to its user (#1961, amends D217). Both elements below are
// omitted when their input is empty (userID, sid unresolved) or malformed (sid):
//
//   - <Principal><UserId> names the account the task runs as, as the logon
//     trigger does.
//   - <RegistrationInfo><SecurityDescriptor> grants the installing user's SID
//     full control, next to SYSTEM and Administrators. Without it a task
//     registered from an elevated shell belongs to Administrators, and a
//     non-elevated session of the same user (an agent terminal) can read it but
//     not Enable, Disable or Stop it.
func RenderWindowsTaskXML(binPath, configPath, logPath, userID, sid string) string {
	args := WindowsTaskArguments(configPath, logPath)
	userElem := taskUserElem(userID)
	principalUser, sddlElem := userElem, taskSDDLElem(sid)
	return fmt.Sprintf(windowsTaskXMLDeclaration+`
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Cartographer MCP server</Description>
    <URI>\%s\%s</URI>%s
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>%s
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">%s
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>3</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(windowsTaskFolder), xmlEscape(windowsServeTaskName), sddlElem, userElem, principalUser, xmlEscape(binPath), xmlEscape(args))
}

// sidPattern is the shape of a Windows SID; anything else never reaches the
// descriptor, which is a string the scheduler parses with the task's rights.
var sidPattern = regexp.MustCompile(`^S-1-[0-9]+(-[0-9]+)+$`)

// taskUserElem is the <UserId> line of a trigger or a principal, "" for an
// unresolved account. All three tasks (Serve, Sync, Tray) name their user and
// carry the same descriptor, so no path registers a task that belongs to
// Administrators (#1961).
func taskUserElem(userID string) string {
	if userID == "" {
		return ""
	}
	return "\n      <UserId>" + xmlEscape(userID) + "</UserId>"
}

// taskSDDLElem is the <SecurityDescriptor> line of RegistrationInfo, "" unless
// sid has the shape of a SID.
func taskSDDLElem(sid string) string {
	if !sidPattern.MatchString(sid) {
		return ""
	}
	return "\n    <SecurityDescriptor>" + xmlEscape(taskSDDL(sid)) + "</SecurityDescriptor>"
}

// taskSDDL is the DACL of the serve task: full control for the installing user,
// SYSTEM and Administrators. Dropping the last two would lock the machine's own
// administrators out of a task they must be able to remove.
func taskSDDL(sid string) string {
	return "D:(A;;FA;;;" + sid + ")(A;;FA;;;SY)(A;;FA;;;BA)"
}

// The two logon types of the WSL keep-alive task.
const (
	// WslLogonS4U runs the task in session 0, with no window and no password.
	WslLogonS4U = "S4U"
	// WslLogonInteractive runs it in the user's session through wslg.exe, which
	// opens no window either (wsl.exe would open a terminal).
	WslLogonInteractive = "Interactive"
)

// WslKeepAliveSpec is what RenderWslKeepAliveTaskXML needs.
type WslKeepAliveSpec struct {
	Distro string // WSL_DISTRO_NAME of the installing shell
	User   string // the Linux user the keep-alive runs as
	Binary string // absolute Linux path of cartographer
	// Account and SID are the Windows user's (DOMAIN\name, S-1-...).
	Account, SID string
	Logon        string // WslLogonS4U or WslLogonInteractive
	// Wslg is the Windows path of wslg.exe, needed by WslLogonInteractive.
	Wslg string
}

var (
	wslDistroPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	wslUserPattern   = regexp.MustCompile(`^[A-Za-z0-9._$-]+$`)
)

// wslKeepAliveArgs is the command line of the task: the distro and user are
// validated names, the binary single-quoted for the shell WSL runs it with.
// `--`, not `--exec`: wslg.exe accepts only the first, and both launchers then
// share one argument form.
func wslKeepAliveArgs(s WslKeepAliveSpec) string {
	return fmt.Sprintf("-d %s -u %s -- %s wsl keepalive", s.Distro, s.User, shQuote(s.Binary))
}

// RenderWslKeepAliveTaskXML renders `\Cartographer\WslKeepAlive`, the Windows
// task that holds a WSL distro up: WSL terminates an idle distro ~15 s after
// the last wsl.exe exits, and the server running inside would go with it. The
// task runs `cartographer wsl keepalive`, never `serve`: the server belongs to
// the Linux backend (systemd or cron).
//
// The settings are the serve task's (D217: no time limit, battery and idle
// overrides, IgnoreNew), the user and descriptor are #1961's helpers, and
// RestartOnFailure allows 999 restarts, because `wsl --shutdown` kills the
// keep-alive and it must come back every time.
func RenderWslKeepAliveTaskXML(s WslKeepAliveSpec) (string, error) {
	if !wslDistroPattern.MatchString(s.Distro) {
		return "", fmt.Errorf("service: WSL distro name %q is not one the keep-alive task can name (letters, digits, '.', '_', '-')", s.Distro)
	}
	if !wslUserPattern.MatchString(s.User) {
		return "", fmt.Errorf("service: Linux user name %q is not one the keep-alive task can name", s.User)
	}
	if !strings.HasPrefix(s.Binary, "/") || strings.ContainsAny(s.Binary, "\n\r\x00") {
		return "", fmt.Errorf("service: the keep-alive needs an absolute Linux binary path without line breaks, got %q", s.Binary)
	}
	if s.Account == "" {
		return "", fmt.Errorf("service: the keep-alive task needs the Windows account name")
	}
	var logon, command string
	switch s.Logon {
	case WslLogonS4U:
		logon, command = "S4U", "wsl.exe"
	case WslLogonInteractive:
		if s.Wslg == "" {
			return "", fmt.Errorf("service: an interactive keep-alive task needs the path of wslg.exe")
		}
		logon, command = "InteractiveToken", s.Wslg
	default:
		return "", fmt.Errorf("service: unknown keep-alive logon type %q", s.Logon)
	}
	userElem := taskUserElem(s.Account)
	return fmt.Sprintf(windowsTaskXMLDeclaration+`
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Cartographer: keeps the WSL distro %s running for its server</Description>
    <URI>\%s\%s</URI>%s
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>%s
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">%s
      <LogonType>%s</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(s.Distro), xmlEscape(windowsTaskFolder), xmlEscape(windowsWslKeepAliveTaskName), taskSDDLElem(s.SID), userElem, userElem, logon, xmlEscape(command), xmlEscape(wslKeepAliveArgs(s))), nil
}

// DefaultServerYAML renders the minimal `cartographer serve --config` YAML
// generated by `cartographer service install` when no config file exists yet
// at the target path. See config.example.yaml for the full set of options.
//
// A loopback listen address also gets an explicit `auth.mode: "off"` (D268).
// The clients `setup`/`connect` configure for a local server send no token,
// and with the default mode "auto" a CARTOGRAPHER_TOKENS that reaches the
// service's environment — typically exported for a remote server — turned
// authentication on and made every local call a 401. The mode is a separate
// setting from the tokens, so the explicit "off" holds whatever tokens the
// environment carries, while CARTOGRAPHER_AUTH (or editing the file) still
// turns authentication on deliberately. A non-loopback address keeps "auto":
// there an operator supplying tokens through the service environment is the
// protection, and an explicit "off" would silently expose the server.
func DefaultServerYAML(dataDir, httpAddr string) string {
	authBlock := ""
	if IsLoopbackListenAddr(httpAddr) {
		authBlock = `# Local server: its clients connect without a token. Explicit, so a
# CARTOGRAPHER_TOKENS exported for another server does not turn auth on here.
auth:
  mode: "off"
`
	}
	base := fmt.Sprintf(`# Generated by "cartographer service install".
# Every other setting is listed, documented and commented out, at the end of its
# section: uncomment one to set it. Also config.example.yaml in the repository.

http: %q
data: %q
%s`, httpAddr, dataDir, authBlock)
	// The settings schema documents the keys set above and lists the unset
	// ones (D747). A failure to render leaves the plain file, which loads the same.
	out, err := config.Schema.Format([]byte(base))
	if err != nil {
		return base
	}
	return string(out)
}

// IsLoopbackListenAddr reports whether a server `http:` address binds only
// the loopback interface. A bare port (":39273") or a wildcard host binds
// every interface, so it is not loopback.
func IsLoopbackListenAddr(addr string) bool { return config.IsLoopbackListenAddr(addr) }
