package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpbridge"
)

// The streams are variables so tests can drive the bridge over their own pipes.
var (
	mcpStdin  io.Reader = os.Stdin
	mcpStdout io.Writer = os.Stdout
)

const mcpUsage = `usage: cartographer mcp --provider <name> [--dir <path>]
       cartographer mcp --url <url> [--token-env <VAR>] [--kb <kb>[,<kb>]]
       cartographer mcp exec <kb>/<slug>
       cartographer mcp probe [--json] <kb>/<slug>

Runs the local stdio MCP bridge a client starts for a provider with a workspace
binding (D737). It serves the KBs bound to the folder it was started in and
proxies the session to the server. The exec form starts one approved MCP descriptor with
its secrets resolved into the child's environment; the probe form diagnoses one
(cartographer mcp probe -h). The bridge is not meant to be run by hand.

With --url (or CARTOGRAPHER_SERVER_URL when no client config file exists) the
bridge needs no client config and no --provider: it serves --kb (else every KB
the token reads), loads no plugin and sends the server's guide at initialize.
--token-env names the variable that holds the bearer token (the only way one is
sent there); --ca-file and --allow-insecure-http are as for connect. With a
client config, --kb only narrows the folder's KBs. Nothing is written.`

// cmdMCP is `cartographer mcp`: the stdio bridge. Everything on stdout is
// protocol; diagnostics go to stderr.
func cmdMCP(args []string) int {
	if len(args) > 0 && args[0] == "exec" {
		return cmdMCPExec(args[1:])
	}
	if len(args) > 0 && args[0] == "probe" {
		return cmdMCPProbe(args[1:])
	}
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	provider := fs.String("provider", "", "provider whose bindings apply (required)")
	dir := fs.String("dir", "", "folder to resolve (default: the working directory)")
	direct := addDirectFlags(fs)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, mcpUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if (*provider == "" && !fixedRun(direct)) || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	var err error
	if *dir == "" {
		// The process working directory, never $PWD: OpenCode starts its MCP
		// children with $PWD set to $HOME.
		if *dir, err = os.Getwd(); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	}
	// A bad flag or an unreachable server is a usage or configuration error
	// (exit 2), before the first protocol line.
	tgt, err := resolveTarget(direct, *provider, *dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		var cl *configLoadError
		if errors.As(err, &cl) {
			return 1 // as before: a client config that does not load
		}
		return 2
	}
	b := &mcpbridge.Bridge{
		Cfg: tgt.Cfg, Provider: *provider, Dir: *dir,
		Token: tgt.Token, Version: version,
		Fixed: tgt.Fixed, Narrow: tgt.Narrow,
		// A fixed-scope run has no managed instructions block, so the server's
		// guide goes in initialize (no provisioned marker, D1097).
		Guide: tgt.Fixed != nil,
		In:    mcpStdin, Out: mcpStdout, Log: os.Stderr,
	}
	if tgt.Fixed == nil {
		b.Tokens = serverTokens(tgt.Cfg)
	}
	if tgt.Plugins {
		b.Plugins = bridgePluginTools(tgt.Cfg, os.Stderr)
	}
	ctx, stop := notifyInterrupt(os.Interrupt)
	defer stop()
	if err := b.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	return 0
}

// serverTokens is each server's own token and the registration of its CA; nil
// with one server, which the bridge's Token serves.
func serverTokens(cfg *clientconfig.Config) map[string]string {
	if len(cfg.ServerNames()) < 2 {
		return nil
	}
	tokens := map[string]string{}
	for _, name := range cfg.ServerNames() {
		view, err := cfg.ForServer(name)
		if err != nil {
			continue
		}
		// As for one server: an unusable token file or CA shows on each request.
		tokens[name] = resolveToken(view)
		if err := registerServerCA(view); err != nil {
			fmt.Fprintf(os.Stderr, "warning: [%s] %v\n", name, err)
		}
	}
	return tokens
}
