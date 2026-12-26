package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/mcpexec"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// doctorSecretTargets asks the server where the secret references of a KB's
// descriptor point now: names and targets, never a value (mcpexec.Targets,
// `secret_resolve targets:true`, audited). A test replaces it; the production
// one builds the launcher's own dependencies once per call.
var doctorSecretTargets = func(kb string, refs []contract.SecretRef) (map[string]string, error) {
	deps, err := productionMCPExecDeps()
	if err != nil {
		return nil, err
	}
	return mcpexec.Targets(context.Background(), deps, kb, refs)
}

// checkMCPSecretBindings reports an approval whose secret targets moved since
// it was made: the launcher refuses such a descriptor at start (D2491), and
// doctor says so before a client shows "Connection closed". It covers every
// approval with a stored secret_binding whose descriptor is still in the
// manifest; an approval recorded before the binding existed (empty) and a
// rotated value (the binding hashes targets only) are never reported. Nothing
// is fetched and nothing is asked when no approval carries a binding. A server
// that cannot answer is one info finding, never a failure. `status` makes no
// such call: each doctor run makes audited secret_resolve targets:true calls.
func checkMCPSecretBindings(cfg *clientconfig.Config, fetch func(*clientconfig.Config) (contract.Manifest, error)) []doctorFinding {
	bound := false
	for _, entries := range cfg.MCPApprovals {
		for _, a := range entries {
			bound = bound || a.SecretBinding != ""
		}
	}
	if !bound {
		return nil
	}
	m, err := fetch(cfg)
	if err != nil {
		return []doctorFinding{{Check: "mcp-secret-binding", Severity: doctorInfo,
			Message: "the manifest could not be read, so whether the secret targets of the approved MCP descriptors moved is not checked: " + escapeControl(err.Error())}}
	}
	var out []doctorFinding
	for _, a := range m.Artifacts {
		kb, ok := approvalSource(a)
		if !ok || a.Kind != "mcp" || a.BuiltIn {
			continue
		}
		_, approval, ok := cfg.ApprovalFor(kb, provisioning.ApprovalName(a))
		// A descriptor that changed is a stale approval, which the gate reports.
		if !ok || approval.SecretBinding == "" || !provisioning.StoredApprovalStands(a, approval.ContentHash, approval.ApprovalHash) {
			continue
		}
		spec, ok := mcpSpecOf(a.Name, a)
		if !ok || !spec.HasSecretRef() {
			continue
		}
		current := spec.SecretRefList()
		targets, err := doctorSecretTargets(kb, current)
		if err != nil {
			return append(out, doctorFinding{Check: "mcp-secret-binding", Severity: doctorInfo,
				Message: "the secret targets of the approved MCP descriptors could not be read, so whether they moved is not checked: " + escapeControl(err.Error())})
		}
		if contract.SecretBinding(targets) == approval.SecretBinding {
			continue
		}
		ref := escapeControl(kb) + "/" + escapeControl(a.Name)
		fix := approveHint("mcp", a.Name, kb)
		if fix == "" {
			fix = noApproveCommand
		}
		out = append(out, doctorFinding{
			Check: "mcp-secret-binding", Severity: doctorWarning,
			Message: ref + ": the secret references now point elsewhere than when you approved it; the launcher will refuse until you approve again" + bindingDetail(targets, approval.Content, a.Name),
			Fix:     fix,
		})
	}
	return out
}

// mcpSpecOf parses the descriptor of a.
func mcpSpecOf(name string, a contract.Artifact) (contract.MCPServerSpec, bool) {
	files, err := contract.ReadArtifactFiles(a, nil, nil)
	if err != nil || len(files) != 1 {
		return contract.MCPServerSpec{}, false
	}
	spec, err := contract.ParseMCPServerSpec(name, files[0].Content)
	return spec, err == nil
}

// bindingDetail lists the current targets and, against the references of the
// approved descriptor text (the approval stores only the hash of the targets),
// the names that are new or gone.
func bindingDetail(targets map[string]string, approvedContent, name string) string {
	keys := make([]string, 0, len(targets))
	for k := range targets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = escapeControl(k) + " -> " + escapeControl(targets[k])
	}
	detail := "; current targets: " + strings.Join(parts, ", ")
	if approvedContent == "" {
		return detail
	}
	spec, err := contract.ParseMCPServerSpec(name, []byte(approvedContent))
	if err != nil {
		return detail
	}
	was := map[string]bool{}
	for _, r := range spec.SecretRefList() {
		was[r.Key()] = true
	}
	var added, gone []string
	for _, k := range keys {
		if !was[k] {
			added = append(added, escapeControl(k))
		}
		delete(was, k)
	}
	for k := range was {
		gone = append(gone, escapeControl(k))
	}
	sort.Strings(gone)
	if len(added) > 0 {
		detail += fmt.Sprintf("; new since the approval: %s", strings.Join(added, ", "))
	}
	if len(gone) > 0 {
		detail += fmt.Sprintf("; gone since the approval: %s", strings.Join(gone, ", "))
	}
	return detail
}
