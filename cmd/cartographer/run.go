package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

const runUsage = `usage: cartographer run [<server>/]<kb>/<skill>/<script> [args...]

Runs a script of an approved skill of <kb> with the environment its run_env
declares, secret and keychain references resolved on this machine, and masks
those values in the script's stdout and stderr (<redacted>). Everything after
the reference is the script's own arguments, passed verbatim; arguments and
stdin are yours and are not part of the approval.

The script must be a file of the skill with the execute bit, and the skill
approved (cartographer approve skill <skill> --kb <kb>), as it is on the
bytes that run. Exit status: the script's own; 125 a refusal (a line starting
"cartographer run:" on stderr, nothing started); 126 the script cannot start;
127 it or its interpreter is missing; 128+n it was killed by signal n.
Not supported on Windows. Names of the secrets a skill can cite: the
secret_list tool.`

// runDepsFn is the seam of the tests: the production dependencies of a run.
var runDepsFn = productionRunDeps

// productionRunDeps wires mcpexec.RunDeps: the user's token and routed
// endpoint (the same Deps `mcp exec` uses), the merged manifest the client
// approves against, and provisioning.ApprovalStands over the stored approvals.
func productionRunDeps() (mcpexec.RunDeps, error) {
	_, cfg, err := loadWorkspaceConfig()
	if err != nil {
		return mcpexec.RunDeps{}, err
	}
	deps, err := productionMCPExecDeps()
	if err != nil {
		return mcpexec.RunDeps{}, err
	}
	// Set with the manifest: which approvals hold depends on who served it.
	var approved map[string]string
	return mcpexec.RunDeps{
		Deps:    deps,
		Server:  func(name string) bool { return namesServerOnly(cfg, name) },
		RunName: withMergedKnown(cfg).RunName,
		Manifest: func(_ context.Context, kb string) ([]contract.Artifact, error) {
			m, err := approveManifest(cfg, kb)
			if err != nil {
				return nil, err
			}
			approved = approvedForManifest(cfg, m)
			return m.Artifacts, nil
		},
		ApprovalStands: func(a contract.Artifact) bool {
			return provisioning.ApprovalStands(a, provisioning.ApplyOptions{ApprovedMCP: approved})
		},
	}, nil
}

// namesServerOnly says that name is a server of the list and no server has a KB
// of that name, listed or handed down: only then it can open a reference.
func namesServerOnly(cfg *clientconfig.Config, name string) bool {
	servers := cfg.ServerNames()
	return slices.Contains(servers, name) && !slices.ContainsFunc(servers, func(s string) bool {
		return slices.Contains(cfg.KnownOf(s), name) || slices.Contains(cfg.AncestorsOf(s), name)
	})
}

// cmdRun is `cartographer run [<server>/]<kb>/<skill>/<script> [args...]`.
func cmdRun(args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(os.Stderr, runUsage)
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, runUsage)
		return 2
	}
	rd, err := runDepsFn()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cartographer run:", escapeText(err.Error()))
		return mcpexec.RunRefusedStatus
	}
	ctx := context.Background()
	p, err := mcpexec.PrepareRun(ctx, rd, args[0])
	if err != nil {
		return runFailure(0, err)
	}
	// RunScript removes the private directory on every path out.
	status, err := mcpexec.RunScript(ctx, rd, p, args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		return runFailure(status, err)
	}
	return status
}

// runFailure prints a refusal or start failure (the text is already free of a
// secret value and of control characters) and returns its status.
func runFailure(status int, err error) int {
	var ref *mcpexec.RunRefusal
	if errors.As(err, &ref) {
		fmt.Fprintln(os.Stderr, ref.Error())
		return ref.Status()
	}
	fmt.Fprintln(os.Stderr, escapeText(err.Error()))
	if status == 0 {
		return mcpexec.RunRefusedStatus
	}
	return status
}
