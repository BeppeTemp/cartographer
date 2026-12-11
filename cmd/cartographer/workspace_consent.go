package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// workspace_consent.go — the operator's consent for a derived binding (D1019).
//
// A repository a KB declares in its paths.yaml is a candidate: nothing is
// projected into it until `workspace accept`. The consent is client state
// (clientconfig.DerivedConsent), exact on KB, path and remote.

// acceptCommand is the command that accepts the pending binding at path.
func acceptCommand(path string) string {
	return "cartographer workspace accept " + shellQuote(path)
}

// pendingDerivedLines describes one pending binding, for sync, status and list.
func pendingDerivedLines(p clientconfig.PendingDerived) []string {
	what := "not applied"
	if !p.Held() {
		what = "not applied for these KBs"
	}
	if len(p.KBs) == 0 {
		return []string{fmt.Sprintf("pending: %s: KBs accepted there gained dependencies, not applied until you accept them: %s", escapeControl(p.Path), escapeControl(strings.Join(p.Lineage, ", "))), "  accept with: " + acceptCommand(p.Path)}
	}
	lines := []string{fmt.Sprintf("pending: %s declared by %s (remote %s) is %s until you accept it", escapeControl(p.Path), escapeControl(strings.Join(p.KBs, ", ")), escapeControl(gitx.RedactRemoteURL(p.Remote)), what)}
	if len(p.Lineage) > 0 {
		lines = append(lines, "  KBs that would come along by lineage: "+escapeControl(strings.Join(p.Lineage, ", ")))
	}
	lines = append(lines, "  accept with: "+acceptCommand(p.Path))
	return lines
}

// printPendingDerived announces the pending bindings sync has not announced
// yet (all of them under dry-run). It writes nothing.
func printPendingDerived(out io.Writer, pending []clientconfig.PendingDerived, announced []clientconfig.DerivedConsent, dryRun bool) {
	prefix := ""
	if dryRun {
		prefix = "[dry-run] "
	}
	for _, p := range pending {
		// Fresh: nothing was announced for an entry, or its dependency KBs changed.
		fresh := dryRun
		for _, e := range p.Entries {
			if !slices.Contains(announced, e) {
				fresh = true
			}
		}
		if !fresh {
			continue
		}
		for _, l := range pendingDerivedLines(p) {
			fmt.Fprintln(out, prefix+l)
		}
		if p.Held() {
			fmt.Fprintf(out, "%s  files an earlier sync wrote there stay as they are and are no longer updated\n", prefix)
		}
	}
}

// flagsFirst moves the positional arguments of args after its flags, so a flag
// may follow the path (`accept <path> --kb kb-b`). valued names the flags that
// take a value.
func flagsFirst(args []string, valued ...string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if !strings.Contains(name, "=") && slices.Contains(valued, name) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, pos...)
}

// workspaceAcceptUsage is the usage of `workspace accept` alone: a usage error
// of this subcommand names its own forms, not the whole family (#2712).
const workspaceAcceptUsage = `usage: cartographer workspace accept <path> [--kb <name>[,<name>...]]
       cartographer workspace accept --all-pending`

func cmdWorkspaceAccept(args []string) int {
	args = flagsFirst(args, "kb")
	fs := flag.NewFlagSet("workspace accept", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	all := fs.Bool("all-pending", false, "accept every pending repository")
	kbFlag := fs.String("kb", "", "accept only these declaring KBs (comma separated)")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(os.Stderr, workspaceAcceptUsage)
		return 2
	}
	rest := fs.Args()
	if (*all && len(rest) != 0) || (!*all && len(rest) != 1) || (*all && *kbFlag != "") {
		fmt.Fprintln(os.Stderr, workspaceAcceptUsage)
		return 2
	}
	dir, cfg, release, err := loadWorkspaceConfigLocked()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	defer release()
	pending := cfg.PendingDerived()
	if !*all {
		canonical, err := clientconfig.CanonicalWorkspacePath(rest[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 2
		}
		pending = slices.DeleteFunc(pending, func(p clientconfig.PendingDerived) bool { return p.Path != canonical })
		if len(pending) == 0 {
			fmt.Fprintf(os.Stderr, "Error: no repository derived from a KB's paths.yaml is pending at %s (a sync lists them)\n", escapeControl(canonical))
			return 2
		}
	}
	var only []string
	if *kbFlag != "" {
		only = strings.Split(*kbFlag, ",")
	}
	accepted := 0
	for _, p := range pending {
		r := cfg.Accept(p, only)
		show := func(kb string) {
			if l := cfg.ConsentedLineage(kb, p.Path, p.Remote); len(l) > 0 {
				fmt.Printf("  KBs that come along by lineage with %s: %s\n", escapeControl(kb), escapeControl(strings.Join(l, ", ")))
			}
		}
		for _, kb := range r.Accepted {
			accepted++
			fmt.Printf("accepted %s for %s (remote %s)\n", escapeControl(p.Path), escapeControl(kb), escapeControl(gitx.RedactRemoteURL(p.Remote)))
			show(kb)
		}
		for _, kb := range r.DepsOnly {
			accepted++
			fmt.Printf("accepted the dependencies of %s at %s\n", escapeControl(kb), escapeControl(p.Path))
			show(kb)
		}
		for _, kb := range r.NotShown {
			fmt.Printf("not accepted: %s at %s is newly pending, a sync has not listed it to you yet; run `cartographer sync`, read it, then accept again\n", escapeControl(kb), escapeControl(p.Path))
		}
		if len(r.HeldDeps) > 0 {
			fmt.Printf("not accepted: %s at %s are newly pending dependencies, a sync has not listed them to you yet; run `cartographer sync`, read them, then accept again\n", escapeControl(strings.Join(r.HeldDeps, ", ")), escapeControl(p.Path))
		}
	}
	if accepted == 0 {
		fmt.Fprintln(os.Stderr, "Error: nothing matched: no pending KB was accepted")
		return 2
	}
	if err := clientconfig.SaveConsent(dir, cfg.Consent()); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	fmt.Println("run `cartographer sync` to apply")
	return 0
}

func cmdWorkspaceReject(args []string) int {
	args = flagsFirst(args)
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, workspaceUsage)
		return 2
	}
	dir, cfg, release, err := loadWorkspaceConfigLocked()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	defer release()
	canonical, err := clientconfig.CanonicalWorkspacePath(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	var kept []clientconfig.DerivedConsent
	dropped := 0
	for _, c := range cfg.Consent() {
		if c.Path == canonical {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	if dropped == 0 {
		fmt.Fprintf(os.Stderr, "Error: no consent is recorded for %s\n", escapeControl(canonical))
		return 2
	}
	if err := clientconfig.SaveConsent(dir, kept); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 2
	}
	fmt.Printf("forgot the consent for %s: the binding is pending again; files a sync already wrote there stay and are no longer updated\n", escapeControl(canonical))
	return 0
}

// pendingDerivedStatus is a pending derived binding in the status snapshot.
type pendingDerivedStatus struct {
	Path     string   `json:"path"`
	Remote   string   `json:"remote"`
	KBs      []string `json:"kbs"`
	Lineage  []string `json:"lineage,omitempty"`
	Accepted []string `json:"accepted,omitempty"`
	Accept   string   `json:"accept"`
}

func snapshotPendingDerived(cfg *clientconfig.Config) []pendingDerivedStatus {
	var out []pendingDerivedStatus
	for _, p := range cfg.PendingDerived() {
		out = append(out, pendingDerivedStatus{Path: p.Path, Remote: gitx.RedactRemoteURL(p.Remote), KBs: p.KBs, Lineage: p.Lineage, Accepted: p.Accepted, Accept: acceptCommand(p.Path)})
	}
	return out
}

func printPendingDerivedStatus(out io.Writer, list []pendingDerivedStatus) {
	for _, p := range list {
		fmt.Fprintf(out, "pending: %s declared by %s (remote %s): accept with %s\n", escapeControl(p.Path), escapeControl(strings.Join(p.KBs, ", ")), escapeControl(p.Remote), p.Accept)
		if len(p.Lineage) > 0 {
			fmt.Fprintf(out, "  KBs that would come along by lineage: %s\n", escapeControl(strings.Join(p.Lineage, ", ")))
		}
	}
}
