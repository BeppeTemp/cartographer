package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"text/tabwriter"
	"time"

	"crypto/ed25519"

	"github.com/BeppeTemp/cartographer/internal/audit"
	"github.com/BeppeTemp/cartographer/internal/config"
)

// cmdAudit is the operator entry point to the compliance log (D119). It is
// deliberately offline: it reads the files on disk and never talks to a
// running server, so it still works when the server is down — which is when
// an audit trail is usually needed.
func cmdAudit(args []string) int {
	if len(args) == 0 {
		printAuditUsage(os.Stderr)
		return 2
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "verify":
		return cmdAuditVerify(rest)
	case "export":
		return cmdAuditExport(rest)
	case "last-use":
		return cmdAuditLastUse(rest)
	case "help", "-h", "--help":
		printAuditUsage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown audit subcommand %q\n\n", sub)
		printAuditUsage(os.Stderr)
		return 2
	}
}

func printAuditUsage(w *os.File) {
	fmt.Fprintln(w, "Usage: cartographer audit <verify|export|last-use> --log <path> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  verify   Validate the hash chain across the active log, the archived")
	fmt.Fprintln(w, "           segments and the signed checkpoint index.")
	fmt.Fprintln(w, "  export   Write the verified entries as JSON for an external reviewer.")
	fmt.Fprintln(w, "  last-use Print the last audited request of each principal id in the retained")
	fmt.Fprintln(w, "           log (no chain check; --config adds the configured ids never seen,")
	fmt.Fprintln(w, "           --json prints it as JSON).")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Flags:")
	fmt.Fprintln(w, "  --log <path>         Active audit log (required)")
	fmt.Fprintln(w, "  --archive <dir>      Archive directory, if not the default beside --log")
	fmt.Fprintln(w, "  --public-key <hex>   Ed25519 public key; required once the log is signed. With a key")
	fmt.Fprintln(w, "                       the log must be signed from a start (signing-required")
	fmt.Fprintln(w, "                       checkpoint, first signed entry or --signed-since)")
	fmt.Fprintln(w, "  --signed-since <t>   RFC3339 time from which every entry must be signed (needs --public-key)")
	fmt.Fprintln(w, "  --out <path>         export only: output file (default stdout)")
	fmt.Fprintln(w, "  --config <path>      last-use only: the server config.yaml, to list its token ids never seen")
	fmt.Fprintln(w, "  --json               last-use only: print JSON")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Exit codes: 0 verified; 1 chain broken or unreadable; 2 bad usage; 3 chain intact but")
	fmt.Fprintln(w, "attempts never completed (the server stopped during a write; the next start closes them).")
}

// auditFlags are shared by both subcommands so an operator does not have to
// remember which one takes which flag.
type auditFlags struct {
	log         string
	archive     string
	publicKey   string
	signedSince string
	out         string
}

func bindAuditFlags(fs *flag.FlagSet, f *auditFlags, withOut bool) {
	fs.StringVar(&f.log, "log", "", "Path to the active audit log")
	fs.StringVar(&f.archive, "archive", "", "Archive directory for rotated segments")
	fs.StringVar(&f.publicKey, "public-key", "", "Ed25519 public key in hex")
	fs.StringVar(&f.signedSince, "signed-since", "", "RFC3339 time from which every entry must be signed")
	if withOut {
		fs.StringVar(&f.out, "out", "", "Output file (default stdout)")
	}
}

// resolvePublicKey returns nil when no key is configured: VerifyAudit then
// checks the chain but not the signatures, and reports unsigned entries so the
// caller can tell the two situations apart.
func resolvePublicKey(hexKey string) (ed25519.PublicKey, error) {
	if hexKey == "" {
		return nil, nil
	}
	raw, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("invalid --public-key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid --public-key: got %d bytes, want %d", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// exitAuditIncomplete is the exit code of verify and export on a chain that is
// intact but holds attempts with no completion (docs/transport-auth.md).
const exitAuditIncomplete = 3

func cmdAuditVerify(args []string) int {
	fs := flag.NewFlagSet("audit verify", flag.ExitOnError)
	var f auditFlags
	bindAuditFlags(fs, &f, false)
	fs.Parse(args)

	summary, code := runAuditVerify(f)
	if code != 0 && code != exitAuditIncomplete {
		return code
	}

	fmt.Printf("valid:           %d\n", summary.Valid)
	fmt.Printf("unsigned:        %d\n", summary.Unsigned)
	fmt.Printf("incomplete:      %d\n", summary.Incomplete)
	fmt.Printf("interrupted:     %d (closed at a later start)\n", summary.Interrupted)
	fmt.Printf("segments:        %d retained, %d checkpoint-only\n", summary.Retained, summary.CheckpointOnly)
	fmt.Printf("corrupt:         %d\n", summary.Corrupt)
	if summary.Corrupt > 0 {
		fmt.Fprintln(os.Stderr, "audit: chain verification FAILED")
		return 1
	}
	if code == exitAuditIncomplete {
		fmt.Println("audit: chain verified, with incomplete attempts")
		return code
	}
	fmt.Println("audit: chain verified")
	return 0
}

func cmdAuditExport(args []string) int {
	fs := flag.NewFlagSet("audit export", flag.ExitOnError)
	var f auditFlags
	bindAuditFlags(fs, &f, true)
	fs.Parse(args)

	summary, code := runAuditVerify(f)
	if code != 0 {
		return code
	}
	// Exporting an unverified chain would produce a document that looks
	// authoritative without being one, so a corrupt chain refuses to export.
	if summary.Corrupt > 0 {
		fmt.Fprintf(os.Stderr, "Error: refusing to export: %d corrupt entr(ies)\n", summary.Corrupt)
		return 1
	}

	out, err := json.MarshalIndent(map[string]any{
		"valid":           summary.Valid,
		"unsigned":        summary.Unsigned,
		"incomplete":      summary.Incomplete,
		"retained":        summary.Retained,
		"checkpoint_only": summary.CheckpointOnly,
		"events":          summary.Events,
	}, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	out = append(out, '\n')

	if f.out == "" {
		if _, err := os.Stdout.Write(out); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		return 0
	}
	if err := os.WriteFile(f.out, out, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "audit: exported %d event(s) to %s\n", len(summary.Events), f.out)
	return 0
}

// runAuditVerify centralizes flag validation and the verification call shared
// by both subcommands.
func runAuditVerify(f auditFlags) (audit.Summary, int) {
	if f.log == "" {
		fmt.Fprintln(os.Stderr, "Error: --log is required")
		printAuditUsage(os.Stderr)
		return audit.Summary{}, 2
	}
	pub, err := resolvePublicKey(f.publicKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return audit.Summary{}, 2
	}
	var opts audit.VerifyOptions
	if f.signedSince != "" {
		if pub == nil {
			fmt.Fprintln(os.Stderr, "Error: --signed-since needs --public-key: signatures cannot be checked without it")
			return audit.Summary{}, 2
		}
		t, err := time.Parse(time.RFC3339, f.signedSince)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: invalid --signed-since: %v\n", err)
			return audit.Summary{}, 2
		}
		opts.SignedSince = t
	}
	summary, err := audit.VerifyAudit(f.log, f.archive, pub, opts)
	var incomplete *audit.IncompleteError
	if errors.As(err, &incomplete) {
		// An intact chain with attempts that never completed: a crash, not
		// tampering. Its own exit code lets a script tell the two apart.
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		return summary, exitAuditIncomplete
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return audit.Summary{}, 1
	}
	return summary, 0
}

// lastUseRow is one principal in the output of `audit last-use`.
type lastUseRow struct {
	ID      string `json:"id"`
	LastUse string `json:"last_use,omitempty"` // RFC 3339, UTC; absent for an id the log never shows
}

// cmdAuditLastUse prints when each principal id last made an audited request,
// from the retained log. Like its siblings it is offline: it reads the files,
// writes none, and does not verify the chain (`audit verify` does). "never"
// means not within the retained log, whose oldest timestamp is printed first.
func cmdAuditLastUse(args []string) int {
	fs := flag.NewFlagSet("audit last-use", flag.ExitOnError)
	var f auditFlags
	bindAuditFlags(fs, &f, false)
	cfgPath := fs.String("config", "", "Server config.yaml: also list its configured token ids the log never shows")
	asJSON := fs.Bool("json", false, "Print JSON")
	fs.Parse(args)
	return runAuditLastUse(os.Stdout, os.Stderr, f, *cfgPath, *asJSON)
}

func runAuditLastUse(stdout, stderr io.Writer, f auditFlags, cfgPath string, asJSON bool) int {
	if f.log == "" {
		fmt.Fprintln(stderr, "Error: --log is required")
		return 2
	}
	var configured []string
	if cfgPath != "" {
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		cfg, err := config.AuthTokensFromYAML(data)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		for _, t := range cfg.Tokens {
			if t.ID != "" { // a token without an id shows in the log under an id derived from its value
				configured = append(configured, t.ID)
			}
		}
	}
	uses, since, err := audit.LastUseFiles(f.log, f.archive)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	rows := make([]lastUseRow, 0, len(uses)+len(configured))
	for id, u := range uses {
		rows = append(rows, lastUseRow{ID: id, LastUse: u.Last.UTC().Format(time.RFC3339)})
	}
	for _, id := range configured {
		if _, seen := uses[id]; !seen {
			rows = append(rows, lastUseRow{ID: id})
			uses[id] = audit.Use{} // a configured id listed twice prints once
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	sinceText := ""
	if !since.IsZero() {
		sinceText = since.UTC().Format(time.RFC3339)
	}
	if asJSON {
		out, err := json.MarshalIndent(map[string]any{"since": sinceText, "tokens": rows}, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s\n", out)
		return 0
	}
	if sinceText == "" {
		sinceText = "(no entry)"
	}
	fmt.Fprintf(stdout, "retained audit since %s\n", sinceText)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLAST USE (UTC, RFC 3339)")
	for _, r := range rows {
		last := r.LastUse
		if last == "" {
			last = "never"
		}
		fmt.Fprintf(tw, "%s\t%s\n", r.ID, last)
	}
	tw.Flush()
	return 0
}
