// Command cartographer is the single binary of the Agentic Wiki: both its sides,
// the MCP server (`serve`) and the multi-provider client that connects agent
// clients to it (`agents`, `connect`, `disconnect`, `reconnect`, `status`, `sync`).
// Run with no arguments on a TTY it prints a short status, then the usage;
// without a TTY it prints the usage. Subcommand dispatch lives here, one file
// per subcommand.
package main

import (
	"fmt"
	"io"
	"log"
	"os"
)

// version is the build version, normally overridden at link time via
// `-ldflags "-X main.version=..."` (see Makefile/Dockerfile). "dev" is used
// for local `go build`/`go run` without ldflags.
var version = "dev"

// subcommand describes one entry of `cartographer help`.
type subcommand struct {
	group string
	name  string
	desc  string
}

// subcommands lists every subcommand for the usage output.
var subcommands = []subcommand{
	{"Get started", "help", "Show this help"},
	{"Get started", "setup", "Set up this machine: service, first KB, agents"},
	{"Get started", "version", "Print the build version"},
	{"Get started", "update", "Check whether a newer release exists"},
	{"Get started", "docs", "Read this version's documentation: search it and read it by section"},
	{"Compass", "agents", "List local agent clients"},
	{"Compass", "connect", "Connect an agent client"},
	{"Compass", "disconnect", "Disconnect an agent client"},
	{"Compass", "status", "Show Compass sync status"},
	{"Compass", "sync", "Synchronize agent clients"},
	{"Compass", "reconnect", "Rebuild an agent client's configuration from scratch"},
	{"Compass", "approve", "Approve or revoke a third-party MCP descriptor"},
	{"Compass", "config", "Show every setting with its value and where it comes from"},
	{"Compass", "client", "Manage which KBs each agent client receives"},
	{"Compass", "workspace", "Bind a repository to the KBs a client receives there"},
	{"Compass", "call", "Call one MCP tool from the command line"},
	{"Compass", "watch", "Follow a KB live: one line per changed concept"},
	{"Compass", "run", "Run an approved skill script, its secrets masked"},
	{"Compass", "feedback", "Draft a bug or idea report with every real name removed"},
	{"Compass", "mcp", "Stdio bridge; exec starts an MCP descriptor, probe checks one"},
	{"Compass", "plugin", "Install, approve and manage plugins"},
	{"Meridian", "serve", "Run Meridian, the MCP server"},
	{"Meridian", "service", "Manage Meridian's native service"},
	{"Meridian", "upgrade-repair", "Repair the native service and provider sync after an upgrade"},
	{"Meridian", "tray", "Run the status icon in the notification area / menu bar"},
	{"Surveyor", "surveyor", "Run the Surveyor, a background process for one perimeter of KBs"},
	{"Knowledge base", "kb", "Create or mount local knowledge bases"},
	{"Knowledge base", "import", "Import an external markdown corpus"},
	{"Knowledge base", "resolve", "Resolve a configured path placeholder"},
	{"Knowledge base", "paths", "List placeholder keys and record where they live locally"},
	{"Diagnostics", "doctor", "Diagnose client configuration and residues"},
	{"Diagnostics", "reindex", "Reconcile search indexes"},
	{"Diagnostics", "audit", "Verify or export the compliance audit log"},
}

// serveFn/versionFn/agentsFn/connectFn/disconnectFn/statusFn/syncFn are
// indirected through package-level vars so tests can stub them out and
// exercise run()'s dispatch logic without actually starting the server or
// hitting the network.
var (
	serveFn         = cmdServe
	surveyorFn      = cmdSurveyor
	versionFn       = cmdVersion
	agentsFn        = cmdAgents
	connectFn       = cmdConnect
	disconnectFn    = cmdDisconnect
	reconnectFn     = cmdReconnect
	statusFn        = cmdStatus
	syncFn          = cmdSync
	approveFn       = cmdApprove
	serviceFn       = cmdService
	upgradeRepairFn = cmdUpgradeRepair
	bareFn          = runBare
	interactiveFn   = isInteractive
	importFn        = cmdImport
	resolveFn       = cmdResolve
	pathsFn         = cmdPaths
	kbFn            = cmdKB
	doctorFn        = cmdDoctor
	reindexFn       = cmdReindex
	auditFn         = cmdAudit
	clientFn        = cmdClient
	workspaceFn     = cmdWorkspace
	mcpFn           = cmdMCP
	runFn           = cmdRun
	callFn          = cmdCall
	watchFn         = cmdWatch
	docsFn          = cmdDocs
	feedbackFn      = cmdFeedback
	setupFn         = cmdSetup
	updateFn        = cmdUpdate
	hookFn          = cmdHook
	trayFn          = cmdTray
	pluginFn        = cmdPlugin
)

func main() {
	log.SetOutput(os.Stderr)
	log.SetFlags(log.Ltime | log.Lshortfile)
	// Before any command loads the client config, which drops the provider
	// names the registry does not know (D898).
	registerPluginProviders(os.Stderr)
	registerAllowedSymlinks()
	os.Exit(run(os.Args[1:]))
}

// run dispatches to the subcommand named by args[0] and returns the process
// exit code. Kept separate from main so the dispatch logic is testable
// without invoking os.Exit or starting the server.
func run(args []string) int {
	if len(args) < 1 {
		if !interactiveFn() {
			printUsage(os.Stdout)
			return 0
		}
		return bareFn()
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "serve":
		return serveFn(rest)
	case "surveyor":
		return surveyorFn(rest)
	case "setup":
		return setupFn(rest)
	case "kb":
		return kbFn(rest)
	case "version", "--version":
		return versionFn()
	case "update":
		return updateFn(rest)
	case "hook":
		// Internal (D353), not in printUsage: the client-generated hooks call it.
		return hookFn(rest)
	case "wsl":
		// Internal, not in printUsage: the WSL keep-alive task runs it.
		return cmdWsl(rest)
	case "help", "-h", "--help":
		printUsage(os.Stdout)
		return 0
	case "agents":
		return agentsFn(rest)
	case "connect":
		return connectFn(rest)
	case "disconnect":
		return disconnectFn(rest)
	case "reconnect":
		return reconnectFn(rest)
	case "status":
		return statusFn(rest)
	case "sync":
		return syncFn(rest)
	case "approve":
		return approveFn(rest)
	case "service":
		return serviceFn(rest)
	case "upgrade-repair":
		return upgradeRepairFn(rest)
	case "import":
		return importFn(rest)
	case "resolve":
		return resolveFn(rest)
	case "paths":
		return pathsFn(rest)
	case "audit":
		return auditFn(rest)
	case "doctor":
		return doctorFn(rest)
	case "reindex":
		return reindexFn(rest)
	case "config":
		return configFn(rest)
	case "client":
		return clientFn(rest)
	case "workspace":
		return workspaceFn(rest)
	case "tray":
		return trayFn(rest)
	case "plugin":
		return pluginFn(rest)
	case "mcp":
		return mcpFn(rest)
	case "run":
		return runFn(rest)
	case "call":
		return callFn(rest)
	case "watch":
		return watchFn(rest)
	case "docs":
		return docsFn(rest)
	case "feedback":
		return feedbackFn(rest)
	default:
		if code, handled := pluginCommandFn(cmd, rest); handled {
			return code
		}
		fmt.Fprintf(os.Stderr, "Error: unknown command %q", cmd)
		if suggestion := commandSuggestion(cmd); suggestion != "" {
			fmt.Fprintf(os.Stderr, "; did you mean %q", suggestion)
		}
		fmt.Fprintln(os.Stderr)
		fmt.Fprintln(os.Stderr)
		printUsage(os.Stderr)
		return 2
	}
}

func cmdVersion() int {
	fmt.Println(version)
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "cartographer: the Agentic Wiki platform")
	fmt.Fprintln(w, "  Meridian (server), Compass (client), Atlas (web UI),")
	fmt.Fprintln(w, "  Surveyor (maintenance agent)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  cartographer <command> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Get started:")
	fmt.Fprintf(w, "  %-10s %s\n", "(none)", "Short status, then this usage (TTY only)")
	group := ""
	for _, sc := range subcommands {
		if sc.group != group {
			if group != "" {
				fmt.Fprintln(w)
			}
			if sc.group != "Get started" {
				fmt.Fprintf(w, "%s:\n", sc.group)
			}
			group = sc.group
		}
		fmt.Fprintf(w, "  %-10s %s\n", sc.name, sc.desc)
	}
	if lines := pluginHelpLines(); len(lines) > 0 {
		fmt.Fprintln(w, "\nPlugins:")
		for _, l := range lines {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Run 'cartographer <command> -h' for flags of a specific command.")
}

// commandSuggestion returns the only close command. A distance of two keeps
// corrections useful ("agent" → "agents") without guessing unrelated input.
func commandSuggestion(input string) string {
	var match string
	for _, sc := range subcommands {
		if editDistance(input, sc.name) <= 2 {
			if match != "" {
				return ""
			}
			match = sc.name
		}
	}
	return match
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ra := range a {
		cur := make([]int, len(b)+1)
		cur[0] = i + 1
		for j, rb := range b {
			cost := 0
			if ra != rb {
				cost = 1
			}
			cur[j+1] = minInt(prev[j+1]+1, cur[j]+1, prev[j]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func minInt(values ...int) int {
	n := values[0]
	for _, v := range values[1:] {
		if v < n {
			n = v
		}
	}
	return n
}

// envFallback returns val if non-empty, else os.Getenv(envKey).
func envFallback(val, envKey string) string {
	if val != "" {
		return val
	}
	return os.Getenv(envKey)
}
