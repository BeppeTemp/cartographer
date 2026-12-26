package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/lint"
)

// Exit codes of `kb repair` (D299). "Debt remains" is not an error: on a real
// KB judgement work almost always remains, so a scheduler must be able to tell
// it from a failure and from a clean KB.
const (
	kbRepairExitClean     = 0
	kbRepairExitError     = 2
	kbRepairExitJudgement = 3
)

// kbRepairExamples is how many planned fixes per check the report shows.
const kbRepairExamples = 5

// toolCaller is the slice of client.MCPClient kb repair uses, so tests can
// drive it without a server.
type toolCaller interface {
	Invoke(tool string, args any) (json.RawMessage, error)
}

// targetCaller qualifies tool names for one KB target (multikb.go).
type targetCaller struct {
	c      *client.MCPClient
	target kbTarget
}

func (t targetCaller) Invoke(tool string, args any) (json.RawMessage, error) {
	return callTool(t.c, t.target, tool, args)
}

// kbRepairCheck is one fixable check's line of the report.
type kbRepairCheck struct {
	Check    string   `json:"check"`
	Planned  int      `json:"planned"`
	Auto     bool     `json:"auto"`
	Applied  int      `json:"applied"`
	Skipped  int      `json:"skipped"`
	Examples []string `json:"examples,omitempty"`
	// HeldBack is the server's note on the fixes --apply left for a person.
	HeldBack string `json:"held_back,omitempty"`
}

type kbRepairReport struct {
	KB           string          `json:"kb"`
	Applied      bool            `json:"apply"`
	AutoRepair   []string        `json:"auto_repair"`
	Checks       []kbRepairCheck `json:"checks"`
	ReviewTotal  int             `json:"review_total"`
	ReviewByKind map[string]int  `json:"review_by_kind,omitempty"`
	Remaining    int             `json:"remaining"`
}

// cmdKBRepair implements `cartographer kb repair <kb> [--apply] [--json]`:
// the unattended half of the doctor loop (D299). It plans every mechanical
// repair, applies only the checks whose fix is safe to run unattended
// (lint.AutoRepairChecks, D907), and reports the judgement work left for a cartographer-kb-doctor
// session. It never writes the kb-doctor log marker: a mechanical pass is not
// a doctor session (D290), and writing it would silence the doctor proposal
// for a whole interval while the judgement work is still undone.
func cmdKBRepair(args []string) int {
	var name string
	fs := flag.NewFlagSet("kb repair", flag.ExitOnError)
	applyFlag := fs.Bool("apply", false, "Apply the checks that are safe to run unattended (default: plan only)")
	jsonFlag := fs.Bool("json", false, "Print the report as JSON")
	revertFlag := fs.String("revert", "", "Revert one auto-repair or kb_repair commit by SHA (as a new commit) instead of repairing")
	reasonFlag := fs.String("reason", "", "With --revert: why (recorded in the commit)")
	serverFlag := fs.String("server", "", "The server to act on, when the client file lists several")
	if code := bindPositionals("kb repair", parseFlagsAnywhere(fs, args), &name); code != 0 {
		return code
	}
	if name == "" || (*revertFlag != "" && *applyFlag) {
		fmt.Fprintln(os.Stderr, "Usage: cartographer kb repair <kb> [--server <name>] [--apply] [--json]\n       cartographer kb repair <kb> --revert <sha> [--reason <text>]")
		return kbRepairExitError
	}

	cfg, err := loadClientConfigOrDefault()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kb repair:", err)
		return kbRepairExitError
	}
	cfg, name, err = kbServer(cfg, *serverFlag, name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kb repair:", err)
		return kbRepairExitError
	}
	token := resolveToken(cfg)
	health, err := client.New(cfg.ServerURL, token).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).Health(probeTimeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kb repair:", err)
		return kbRepairExitError
	}
	targets, err := resolveTypedKBTargets(health, []string{name}, cfg.ServerURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kb repair:", err)
		return kbRepairExitError
	}
	dir, _ := os.Getwd()
	c := repairCaller(cfg, token, targets[0], dir, os.Stderr)
	if *revertFlag != "" {
		return runKBRepairRevert(c, *revertFlag, *reasonFlag, os.Stdout, os.Stderr)
	}
	return runKBRepair(c, *applyFlag, *jsonFlag, os.Stdout, os.Stderr)
}

// repairCaller is the caller kb repair writes through: scoped to the KB, and
// naming who the repair and a revert are authored as (D904).
func repairCaller(cfg *clientconfig.Config, token string, target kbTarget, dir string, errOut io.Writer) targetCaller {
	c := client.New(cfg.ServerURL, token).WithInsecureHTTP(cfg.InsecureHTTPAllowed()).WithKB(target.Name).WithAuthor(cliAuthor(cfg, target.Name, dir, errOut))
	return targetCaller{c: c, target: target}
}

// clientKBName is the client file's name of the KB that cfg's server serves as
// kb, as the bridge's: <server>/<kb> when another server serves that name too.
func clientKBName(cfg *clientconfig.Config, kb string) string {
	if len(cfg.ServerNames()) < 2 {
		return kb
	}
	_, qualified := clientconfig.KBNames(cachedKBs(cfg), cachedAncestors(cfg))
	if q := clientconfig.QualifiedName(cfg.ServerName, kb); qualified[q] != "" {
		return q
	}
	return kb
}

// cliAuthor is who a command writes to kb as, by the bridge's rule: the KB's
// identities entry, else the default one, else what git resolves in dir, the
// folder the command runs in. A present entry always decides: an empty one sends
// no author, and an invalid one sends none with a warning.
func cliAuthor(cfg *clientconfig.Config, kb, dir string, errOut io.Writer) string {
	if v, found, problem := cfg.Identity(clientKBName(cfg, kb)); found {
		if problem != "" {
			fmt.Fprintf(errOut, "warning: the identity that applies to %s (knowledge_bases.<kb>.identity, else knowledge_bases.default.identity) is not a valid Name <email> (%s): the write is authored as the token\n", kb, problem)
		}
		return v
	}
	if dir == "" {
		return ""
	}
	return gitx.WorkTreeIdent(dir)
}

// runKBRepairRevert undoes one repair commit through the repair_revert tool,
// so the revert is a normal write: the KB lock, the sync and the audit trail
// apply, and the operator never runs git in the server's clone (D323).
func runKBRepairRevert(c toolCaller, sha, reason string, out, errOut io.Writer) int {
	args := map[string]any{"sha": sha}
	if reason != "" {
		args["reason"] = reason
	}
	var res struct {
		Reverted string `json:"reverted"`
		Commit   string `json:"commit"`
	}
	if err := callInto(c, "repair_revert", args, &res); err != nil {
		fmt.Fprintln(errOut, "kb repair --revert:", err)
		return kbRepairExitError
	}
	fmt.Fprintf(out, "reverted %s\n", res.Reverted)
	return kbRepairExitClean
}

// runKBRepair is cmdKBRepair once a caller for the KB exists.
func runKBRepair(c toolCaller, apply, asJSON bool, out, errOut io.Writer) int {
	var status struct {
		KB     string `json:"kb"`
		Review struct {
			Total  int            `json:"total"`
			ByKind map[string]int `json:"by_kind"`
		} `json:"review"`
	}
	if err := callInto(c, "kb_status", map[string]any{}, &status); err != nil {
		fmt.Fprintln(errOut, "kb repair: kb_status:", err)
		return kbRepairExitError
	}
	auto := map[string]bool{}
	for _, check := range lint.AutoRepairChecks() {
		auto[check] = true
	}

	rep := kbRepairReport{
		KB:           status.KB,
		Applied:      apply,
		AutoRepair:   lint.AutoRepairChecks(),
		ReviewTotal:  status.Review.Total,
		ReviewByKind: status.Review.ByKind,
		Remaining:    status.Review.Total,
	}
	for _, check := range lint.FixableChecks {
		dc, err := kbRepairRun(c, check, true)
		if err != nil {
			fmt.Fprintf(errOut, "kb repair: kb_repair %s: %v\n", check, err)
			return kbRepairExitError
		}
		dc.Auto = auto[check]
		if apply && dc.Auto && dc.Planned > 0 {
			done, err := kbRepairRun(c, check, false)
			if err != nil {
				fmt.Fprintf(errOut, "kb repair: kb_repair %s: %v\n", check, err)
				return kbRepairExitError
			}
			dc.Applied, dc.Skipped, dc.HeldBack = done.Applied, done.Skipped, done.HeldBack
		}
		rep.Remaining += dc.Planned - dc.Applied
		rep.Checks = append(rep.Checks, dc)
	}

	if asJSON {
		data, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(out, string(data))
	} else {
		printKBRepairReport(out, rep)
	}
	if rep.Remaining > 0 {
		return kbRepairExitJudgement
	}
	return kbRepairExitClean
}

// kbRepairRun runs kb_repair for one check and summarises its answer.
func kbRepairRun(c toolCaller, check string, dryRun bool) (kbRepairCheck, error) {
	var res struct {
		Planned []struct {
			Path string    `json:"path"`
			Fix  *lint.Fix `json:"fix"`
		} `json:"planned"`
		PlannedTotal int             `json:"planned_total"`
		Applied      int             `json:"applied"`
		Skipped      json.RawMessage `json:"skipped"`
		HeldBack     string          `json:"held_back"`
	}
	args := map[string]any{"check": check, "dry_run": dryRun}
	if !dryRun {
		// --apply runs with nobody watching: the server holds back the fixes
		// that need a person (a type an access rule selects by).
		args["unattended"] = true
	}
	err := callInto(c, "kb_repair", args, &res)
	// A server older than the argument refuses it (-32602). It has no fix
	// that needs holding back, so the call is repeated as such a server
	// expects it.
	if err != nil && strings.Contains(err.Error(), "unknown argument(s) unattended for tool") {
		delete(args, "unattended")
		err = callInto(c, "kb_repair", args, &res)
	}
	if err != nil {
		return kbRepairCheck{}, err
	}
	dc := kbRepairCheck{Check: check, Planned: res.PlannedTotal, Applied: res.Applied, HeldBack: res.HeldBack}
	var skipped []json.RawMessage
	if json.Unmarshal(res.Skipped, &skipped) == nil {
		dc.Skipped = len(skipped)
	}
	for _, p := range res.Planned {
		if len(dc.Examples) == kbRepairExamples {
			break
		}
		dc.Examples = append(dc.Examples, describeFix(p.Path, p.Fix))
	}
	return dc, nil
}

func describeFix(path string, f *lint.Fix) string {
	if f == nil {
		return path
	}
	s := path + ": " + f.Kind
	if f.Field != "" {
		s += " " + f.Field
	}
	if f.To != "" {
		s += " → " + f.To
	}
	return s
}

// callInto calls a tool and decodes its JSON answer. A server that appends
// a notice block (D299 nudge) makes client.Call return a JSON array of the
// blocks' texts: the answer is the first one.
func callInto(c toolCaller, tool string, args any, v any) error {
	raw, err := c.Invoke(tool, args)
	if err != nil {
		return err
	}
	var blocks []string
	if json.Unmarshal(raw, &blocks) == nil && len(blocks) > 0 {
		raw = json.RawMessage(blocks[0])
	}
	return json.Unmarshal(raw, v)
}

func printKBRepairReport(w io.Writer, rep kbRepairReport) {
	mode := "plan only"
	if rep.Applied {
		mode = "apply"
	}
	fmt.Fprintf(w, "KB %s — repair (%s)\n", displayKBName(rep.KB), mode)
	fmt.Fprintf(w, "--apply applies the %d checks that are safe to run unattended: %s.\n", len(rep.AutoRepair), strings.Join(rep.AutoRepair, ", "))
	fmt.Fprintln(w, "\nMechanical repairs:")
	for _, dc := range rep.Checks {
		tag := ""
		if dc.Auto {
			tag = " [auto]"
		}
		line := fmt.Sprintf("  %-20s %d planned%s", dc.Check, dc.Planned, tag)
		if dc.Applied > 0 || dc.Skipped > 0 {
			line += fmt.Sprintf(", %d applied, %d skipped", dc.Applied, dc.Skipped)
		}
		fmt.Fprintln(w, line)
		if dc.HeldBack != "" {
			fmt.Fprintln(w, "      "+dc.HeldBack)
		}
		if dc.Applied == 0 {
			for _, ex := range dc.Examples {
				fmt.Fprintln(w, "      "+ex)
			}
		}
	}
	fmt.Fprintf(w, "\nJudgement work: %d review item(s)", rep.ReviewTotal)
	if len(rep.ReviewByKind) > 0 {
		kinds := make([]string, 0, len(rep.ReviewByKind))
		for k, n := range rep.ReviewByKind {
			kinds = append(kinds, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(kinds)
		fmt.Fprintf(w, " (%s)", strings.Join(kinds, ", "))
	}
	fmt.Fprintln(w)
	if rep.Remaining > 0 {
		fmt.Fprintln(w, "Run a cartographer-kb-doctor session in an agent for what is left.")
	}
}
