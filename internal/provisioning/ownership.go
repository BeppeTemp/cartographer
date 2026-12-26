// ownership.go — what Apply may write over: a destination or an MCP entry the
// lockfile records for this client, and nothing else. Whatever exists and the
// lock does not name is the user's: Apply refuses that one artifact with a
// warning naming it, and prune can never reach it because it never enters the lock.

package provisioning

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// reservedMCPName is the entry name of Cartographer's own server.
const reservedMCPName = "cartographer"

// defaultTokenEnv is the variable a client configuration reads the token from
// when none is named (clientconfig.DefaultTokenEnv, which this package cannot
// import).
const defaultTokenEnv = "CARTOGRAPHER_TOKENS"

// checkOwnedDestination refuses a skill, agent or hook whose destination exists
// and is not recorded: by this projection's lock (the artifact's own entry) or by
// another projection that shares the path (CoOwnedPaths). An empty directory is
// nobody's and is taken.
func checkOwnedDestination(a contract.Artifact, destRel string, opts ApplyOptions) error {
	switch a.Kind {
	case "skill", "agent", "hook":
	default:
		return nil
	}
	full := filepath.Join(opts.BaseDir, destRel)
	fi, err := os.Lstat(full)
	if err != nil {
		return nil // absent: the writer creates it
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() {
		return nil // a link or a special file: the no-follow writer refuses it
	}
	if fi.IsDir() {
		if entries, rerr := os.ReadDir(full); rerr == nil && len(entries) == 0 {
			return nil
		}
	}
	for _, mf := range opts.Lock.Managed {
		if mf.Kind == a.Kind && mf.Name == a.Name {
			return nil
		}
	}
	rel := filepath.ToSlash(destRel)
	for p := range opts.CoOwnedPaths {
		if p == rel || strings.HasPrefix(p, rel+"/") {
			return nil
		}
	}
	return &ForeignError{
		Reason: fmt.Sprintf("a file of yours is in the way: %s", rel),
		Remedy: fmt.Sprintf("move or remove it to install the KB's %s", a.Kind),
	}
}

// ForeignError is the refusal of an artifact that would land on something the
// lockfile does not record or on a name Cartographer keeps for itself. It is no
// wiring failure: the artifact is left out with a warning, and sync's exit code
// stays what it was.
type ForeignError struct {
	Reason string // what is in the way, as status prints it
	Remedy string // what the user does about it
}

func (e *ForeignError) Error() string { return e.Reason + "; " + e.Remedy }

// Is makes errors.Is(err, ErrForeignDestination) true.
func (e *ForeignError) Is(target error) bool { return target == ErrForeignDestination }

// ForeignHold is an artifact status sets aside for a ForeignError.
type ForeignHold struct {
	Artifact contract.Artifact
	Reason   string
	Remedy   string
}

// mcpOwnedInLock says whether the lock records an MCP entry named name.
func mcpOwnedInLock(lock Lock, name string) bool {
	for _, mf := range lock.Managed {
		if mf.Kind == "mcp" && mf.Name == name {
			return true
		}
	}
	return false
}

var (
	codexBareServersHeader = regexp.MustCompile(`(?m)^\s*\[\s*mcp_servers\s*\]`)
	codexInlineServers     = regexp.MustCompile(`(?m)^\s*mcp_servers\s*=`)
)

// foreignMCPEntryAt reads the client's MCP config file rel under baseDir
// (nothing is written) and says whether it holds an entry called name. A Codex
// file is judged by the table [mcp_servers.<name>] (sub-tables included), by a
// dotted key mcp_servers.<name>..., and, conservatively, by any file that
// declares mcp_servers as one bare table or an inline table and mentions the
// name: those forms cannot be edited without parsing the user's TOML.
func foreignMCPEntryAt(baseDir, rel, name string, provider configurator.Provider) error {
	if rel == "" {
		return nil
	}
	path := filepath.Join(baseDir, rel)
	if filepath.Ext(rel) == ".toml" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		content := string(data)
		if _, has := configurator.CodexMCPTable(content, name); has {
			return foreignMCPEntry(name, rel)
		}
		// Any key whose second segment is the name, as a header (a sub-table
		// alone included, array or not) or as a dotted key.
		seg := `(?:"` + regexp.QuoteMeta(name) + `"|'` + regexp.QuoteMeta(name) + `'|` + regexp.QuoteMeta(name) + `)`
		if regexp.MustCompile(`(?m)^\s*\[\[?\s*mcp_servers\s*\.\s*`+seg+`\s*[.\]]`).MatchString(content) ||
			regexp.MustCompile(`(?m)^\s*mcp_servers\s*\.\s*`+seg+`\s*[.=]`).MatchString(content) {
			return foreignMCPEntry(name, rel)
		}
		if (codexBareServersHeader.MatchString(content) || codexInlineServers.MatchString(content)) && mentionsName(content, name) {
			return foreignMCPEntry(name, rel)
		}
		return nil
	}
	if _, err := os.Lstat(path); err != nil {
		return nil
	}
	settings, _, err := loadOrderedJSONObject(path)
	if err != nil {
		return nil // the writer reports an unreadable file
	}
	if configurator.ServerNamesIn(settings, provider)[name] {
		return foreignMCPEntry(name, rel)
	}
	return nil
}

// foreignMCPEntry is the refusal for an entry of the client's own config.
func foreignMCPEntry(name, file string) error {
	return &ForeignError{
		Reason: fmt.Sprintf("a file of yours is in the way: %s already has an MCP server named %q that Cartographer did not write", file, name),
		Remedy: "move or remove that entry, or rename the KB descriptor",
	}
}

// mentionsName reports whether value holds name as a whole identifier, in any
// case: not preceded or followed by a letter, digit or underscore. It stands
// for every spelling a shell, a client or a launcher expands (${N}, ${N:-x},
// $N, %N%, {env:N}, $env:N), none of which is parsed here.
func mentionsName(value, name string) bool {
	v, n := strings.ToLower(value), strings.ToLower(name)
	if n == "" {
		return false
	}
	for from := 0; ; {
		i := strings.Index(v[from:], n)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(n)
		if (i == 0 || !identByte(v[i-1])) && (end == len(v) || !identByte(v[end])) {
			return true
		}
		from = i + 1
	}
}

func identByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z'
}

// reservedMCP says whether name is Cartographer's own entry: the server name or
// anything under its "<name>-" prefix (the per-KB entries), whichever KBs the
// client knows today.
func reservedMCP(name string, opts ApplyOptions) bool {
	for _, base := range append([]string{reservedMCPName}, opts.MCPReservedNames...) {
		if base != "" && (name == base || strings.HasPrefix(name, base+"-")) {
			return true
		}
	}
	return false
}

// checkMCPDescriptorNames refuses a descriptor named like Cartographer's own
// entry, and one that mentions the Cartographer token variable anywhere in its
// values: a client entry carrying it would hand the token to whatever that
// entry talks to (`mcp exec` refuses the same reference at launch).
func checkMCPDescriptorNames(a contract.Artifact, spec contract.MCPServerSpec, opts ApplyOptions) error {
	if reservedMCP(a.Name, opts) {
		return &ForeignError{Reason: fmt.Sprintf("the MCP name %q is Cartographer's own entry", a.Name), Remedy: "rename the descriptor in the KB"}
	}
	banned := []string{defaultTokenEnv, opts.MCPTokenEnv}
	banned = append(append(banned, opts.MCPLauncherEnv...), opts.MCPTokenEnvs...)
	values := append([]string{spec.URL, spec.Command}, spec.Args...)
	for _, m := range []map[string]string{spec.Headers, spec.Env, spec.EnvLiteral} {
		for _, v := range m {
			values = append(values, v)
		}
	}
	for _, v := range values {
		for _, b := range banned {
			if mentionsName(v, b) {
				return &ForeignError{Reason: fmt.Sprintf("the descriptor mentions %s, the Cartographer token variable", b), Remedy: "a descriptor may not read it: remove the reference in the KB"}
			}
		}
	}
	return nil
}

// ownershipHold is every check Apply makes before it writes an artifact, with
// nothing written: a destination or MCP entry the lock does not record, a
// reserved MCP name, the token variable. A dry run and status ask it too, so
// they say what the real run does.
func ownershipHold(a contract.Artifact, destRel string, opts ApplyOptions) error {
	if a.Kind != "mcp" {
		return checkOwnedDestination(a, destRel, opts)
	}
	if reservedMCP(a.Name, opts) {
		return checkMCPDescriptorNames(a, contract.MCPServerSpec{}, opts)
	}
	if content, err := singleArtifactContent(a, opts); err == nil {
		if spec, perr := contract.ParseMCPServerSpec(a.Name, content); perr == nil {
			if err := checkMCPDescriptorNames(a, spec, opts); err != nil {
				return err
			}
		}
	}
	if !mcpOwnedInLock(opts.Lock, a.Name) {
		return foreignMCPEntryAt(opts.BaseDir, destRel, a.Name, opts.Provider)
	}
	return nil
}

// SetAsideForeign moves out of Added and Updated every artifact Apply would
// leave out for a ForeignError, and judges InSync again without them: sync
// changes nothing for such an artifact, so it is no drift (it is reported).
// authorized is as in SetAsideRefused, since an artifact waiting for an
// approval is judged first. opts carries what the sync of that projection
// passes (BaseDir, Provider, Scope, Lock, CoOwnedPaths, the reserved names).
func SetAsideForeign(d Diff, revisionApplied bool, authorized func(contract.Artifact) bool, opts ApplyOptions) Diff {
	moved := false
	keep := func(arts []contract.Artifact) []contract.Artifact {
		var out []contract.Artifact
		for _, a := range arts {
			if contract.ValidArtifactName(a.Name) && (authorized == nil || authorized(a)) {
				if destRel := contract.DestDirScoped(a.Kind, a.Name, opts.Provider, opts.Scope); destRel != "" {
					var fe *ForeignError
					if errors.As(ownershipHold(a, destRel, opts), &fe) {
						d.Foreign = append(d.Foreign, ForeignHold{Artifact: a, Reason: fe.Reason, Remedy: fe.Remedy})
						moved = true
						continue
					}
				}
			}
			out = append(out, a)
		}
		return out
	}
	d.Added, d.Updated = keep(d.Added), keep(d.Updated)
	if moved {
		d.InSync = revisionApplied && len(d.Added) == 0 && len(d.Updated) == 0 && len(d.Removed) == 0
	}
	return d
}
