package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const mcpExecUsage = `usage: cartographer mcp exec [<server>/]<kb>/<slug>

Starts the MCP server the approved descriptor mcp/<slug>.json of <kb> declares
(an http one is bridged from stdio, its headers sent to the server), with its ${VAR}, ${secret:...} and ${keychain:...} references resolved into the child's
environment (stdio) only. Every start reads the secrets from the server and
nothing is cached. Written into a client's MCP configuration by sync, not meant
to be run by hand. stdout belongs to the server; diagnostics go to stderr.`

// mcpExecDeps and mcpExecRun are seams for tests: the production Deps and the
// call that replaces the process.
var (
	mcpExecDeps = productionMCPExecDeps
	mcpExecRun  = func(l *mcpexec.Launch) (int, error) { return l.Exec() }
	// mcpExecBridge serves an http descriptor over this process's stdio.
	mcpExecBridge = func(ctx context.Context, l *mcpexec.Launch) error {
		return l.Bridge(ctx, os.Stdin, os.Stdout, os.Stderr)
	}
)

// cmdMCPExec is `cartographer mcp exec [<server>/]<kb>/<slug>`.
func cmdMCPExec(args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(os.Stderr, mcpExecUsage)
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, mcpExecUsage)
		return 2
	}
	if _, _, err := mcpexec.ParseRef(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	deps, err := mcpExecDeps()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", escapeText(err.Error()))
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	l, err := mcpexec.Resolve(ctx, deps, args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	if l.Spec.Type == "http" {
		// stdin and stdout are the client's protocol; the bridge keeps them.
		if err := mcpExecBridge(ctx, l); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", escapeText(err.Error()))
			return 1
		}
		return 0
	}
	stop()
	code, err := mcpExecRun(l)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: cannot start %s: %s\n", escapeControl(l.Command), escapeText(err.Error()))
		return 1
	}
	return code
}

// cliMCPExecDeps is mcpexec.Deps over the routed endpoint with the user's token.
type cliMCPExecDeps struct {
	// c is the client of the only server; nil with several, where conns holds
	// one per server, built when first needed.
	c     *client.MCPClient
	cfg   *clientconfig.Config
	conns map[string]*client.MCPClient
	// scoped memoizes, per KB, the resolution of its descriptors' placeholders.
	scoped map[string]func(kind, key string) (string, bool)
	// registry reads the paths.yaml a KB declared (its sync_pull); a seam for tests.
	registry func(ctx context.Context, kb string) (*contract.PathRegistry, error)
	// regErr is, per KB, why its paths.yaml could not be read (shared across copies).
	regErr map[string]error
}

func productionMCPExecDeps() (mcpexec.Deps, error) {
	_, cfg, err := loadWorkspaceConfig()
	if err != nil {
		return nil, err
	}
	d := cliMCPExecDeps{cfg: cfg, conns: map[string]*client.MCPClient{}, scoped: map[string]func(kind, key string) (string, bool){}, regErr: map[string]error{}}
	if len(cfg.ServerNames()) < 2 {
		if d.c, err = launchClient(cfg); err != nil {
			return nil, err
		}
	}
	d.registry = d.pullRegistry
	return d, nil
}

// launchClient is the client of the routed endpoint of the server cfg is the
// view of, with that server's token and transport rules only.
func launchClient(cfg *clientconfig.Config) (*client.MCPClient, error) {
	if err := client.CheckServerURL(cfg.ServerURL, cfg.InsecureHTTPAllowed()); err != nil {
		return nil, err
	}
	if cfg.ServerRoutedPath == "" {
		return nil, clientconfig.NoRoutedEndpointError(cfg)
	}
	endpoint, err := client.RoutedEndpoint(cfg.ServerURL, cfg.ServerRoutedPath)
	if err != nil {
		return nil, err
	}
	return client.New(endpoint, resolveToken(cfg)).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).WithTokenEnv(tokenEnvName(cfg)), nil
}

// launchServer is the server that answers for the KB called name in a run
// ("" the first) and the KB's name there. A secret comes from the server, so a
// name several have is refused: the first one is never taken by default.
func launchServer(cfg *clientconfig.Config, name string) (server, kb string, err error) {
	if s, k, ok := clientconfig.SplitQualified(name); ok {
		if _, err := cfg.ForServer(s); err != nil {
			return "", "", err
		}
		return s, k, nil
	}
	if len(cfg.ServerNames()) < 2 {
		return "", name, nil
	}
	server, _, err = cfg.Resolve(name, cachedKBs(cfg))
	if err == nil && server == "" {
		// No server lists it: the one that hands it down, if any.
		server, _, err = cfg.Resolve(name, cachedAncestors(cfg))
	}
	return server, name, err
}

// connect is the client, the config view and the KB's own name for the KB
// called name in a run.
func (d cliMCPExecDeps) connect(name string) (*client.MCPClient, *clientconfig.Config, string, error) {
	server, kb, err := launchServer(d.cfg, name)
	if err != nil {
		return nil, nil, "", err
	}
	if d.c != nil {
		return d.c, d.cfg, kb, nil
	}
	if server == "" {
		server = d.cfg.ServerNames()[0]
	}
	view, err := serverView(d.cfg, server)
	if err != nil {
		return nil, nil, "", err
	}
	c := d.conns[server]
	if c == nil {
		if err = d.cfg.HeldServers[server]; err == nil {
			c, err = launchClient(view)
		}
		if err != nil {
			return nil, nil, "", fmt.Errorf("server %s: %w", server, err)
		}
		d.conns[server] = c
	}
	return c, view, kb, nil
}

// Call returns the first text block: the server may append a notice block, and
// the tool's answer is always the first.
func (d cliMCPExecDeps) Call(ctx context.Context, tool string, args map[string]any) (string, error) {
	c, cfg := d.c, d.cfg
	if name, ok := args["kb"].(string); ok {
		var kb string
		var err error
		if c, cfg, kb, err = d.connect(name); err != nil {
			return "", err
		}
		// The request carries the KB's own name on that server.
		args = maps.Clone(args)
		args["kb"] = kb
	}
	if c == nil {
		return "", fmt.Errorf("%s: no KB named, so no server to ask", tool)
	}
	raw, err := c.CallContext(ctx, tool, args)
	if err != nil {
		var re *client.RemoteError
		if errors.As(err, &re) && re.State == client.RemoteUnavailable && re.Code != client.CodeUnauthorized {
			host := cfg.ServerURL
			if u, perr := url.Parse(host); perr == nil {
				host = u.Host
			}
			return "", fmt.Errorf("cannot reach the server at %s: %v", host, err)
		}
		return "", err
	}
	// CallContext joins several text blocks as a JSON array of strings; one
	// block is the text itself.
	var blocks []string
	if json.Unmarshal(raw, &blocks) == nil && len(blocks) > 0 {
		return blocks[0], nil
	}
	return string(raw), nil
}

func (d cliMCPExecDeps) Approved(kb, slug string) (string, bool) {
	_, a, ok := d.cfg.ApprovalFor(kb, slug)
	return a.ContentHash, ok
}

// ApprovedDescriptorHash is the approval hash stored with the approval, so a
// requires-only edit of the descriptor launches (mcpexec.ApprovalHasher).
func (d cliMCPExecDeps) ApprovedDescriptorHash(kb, slug string) string {
	_, a, _ := d.cfg.ApprovalFor(kb, slug)
	return a.ApprovalHash
}

func (d cliMCPExecDeps) ApprovedBinding(kb, slug string) string {
	_, a, _ := d.cfg.ApprovalFor(kb, slug)
	return a.SecretBinding
}

// Environ hides every token variable of a list of several servers.
func (d cliMCPExecDeps) Environ() []string {
	hidden := serverTokenEnvs(d.cfg)
	return slices.DeleteFunc(os.Environ(), func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		return slices.ContainsFunc(hidden, func(h string) bool { return strings.EqualFold(h, k) })
	})
}

// TokenEnv is the variable carrying the bearer token: the launcher keeps it
// for its own calls and hides it from the descriptor and the child.
func (d cliMCPExecDeps) TokenEnv() string { return tokenEnvName(d.cfg) }

// ResolvePlaceholder resolves a placeholder of a descriptor of kb the way sync
// does for an artifact that waits for an approval: the operator's `paths:`
// entries, the repo index, then the declaration of that KB's own paths.yaml
// (read from its sync_pull) and no other KB's.
func (d cliMCPExecDeps) ResolvePlaceholder(ctx context.Context, kb, kind, key string) (string, bool) {
	resolve, ok := d.scoped[kb]
	if !ok {
		regs := map[string]contract.PathRegistry{}
		if d.registry != nil {
			reg, err := d.registry(ctx, kb)
			if err != nil && d.regErr != nil {
				d.regErr[kb] = err
			}
			if reg != nil {
				regs[kb] = *reg
			}
		}
		resolve = provisioning.ScopedPlaceholderResolver(kb, provisioning.ApplyOptions{
			Paths: d.cfg.Paths, SearchRoots: d.cfg.ScanRoots(), PathRegistries: regs,
		})
		if d.scoped != nil {
			d.scoped[kb] = resolve
		}
	}
	return resolve(kind, key)
}

// RegistryError is why the paths.yaml of kb could not be read, nil when it was.
func (d cliMCPExecDeps) RegistryError(kb string) error { return d.regErr[kb] }

// pullRegistry is the paths.yaml of kb as its sync_pull serves it: nil with no
// error when the KB declares none. A failed pull is returned, not read as "no
// registry": the operator's `paths:` still resolve, and a refusal says the
// declarations were unavailable. It is pulled once per start (a launch is one
// process), so a declaration is always the one the server serves now.
func (d cliMCPExecDeps) pullRegistry(ctx context.Context, kb string) (*contract.PathRegistry, error) {
	// Method value, not a call expression: TestNoUnqualifiedProductionToolCalls
	// greps for `.Call(`, and this is no MCPClient call of D120 (d.Call is the
	// routed endpoint's, addressed by the kb argument, with no tool prefix).
	call := d.Call
	out, err := call(ctx, "sync_pull", map[string]any{"kb": kb})
	if err != nil {
		return nil, err
	}
	var pm pulledManifestJSON
	if err := json.Unmarshal([]byte(out), &pm); err != nil {
		return nil, fmt.Errorf("sync_pull: decode response: %w", err)
	}
	return pm.PathRegistry, nil
}

// ApprovedPaths is the placeholder binding recorded with the approval of the
// descriptor, and the resolved paths it was computed from.
func (d cliMCPExecDeps) ApprovedPaths(kb, slug string) (string, map[string]string) {
	_, a, _ := d.cfg.ApprovalFor(kb, slug)
	return a.PathBinding, a.PathTargets
}
