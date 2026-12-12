// mcpshell.go (R133a) — says when a stdio descriptor starts a shell with a
// command string (`bash -c "..."`), which the write gate refuses to add, the
// approval preview shows and lint observes.
//
// It is deliberately NOT called from parseMCPServerSpec: a descriptor already
// in a KB (or written through git) keeps parsing and syncing, only a new or a
// changed one written through the server is refused (D71 shares the parser
// between the gate and the manifest builder, so the rule lives outside it).
//
// The detection is a cheap table, not a shell parser. What it does not see is
// listed as rows of TestMCPShellCommand_NotDetected so a later change is
// deliberate: attached cmd flags (`/c"..."`, `/cecho`), PowerShell
// abbreviations (`-com`, `-enc`), shells outside the table (`wsl`), a bare PowerShell string,
// wrappers other than env and busybox (`xargs`), `sh script.sh` and `bash -s`
// (no command string, by design), an 8.3 short name (`BASH~1.EXE`), a `.com` or
// `.cmd` suffix, a non-shell interpreter with an inline
// program (`python -c`, `node -e`) and a descriptor written by git. The same
// table judges the MCP servers a skill or agent declares in its frontmatter
// (FrontmatterMCPShellCommands).

package contract

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// shellInterpreters are the base names (lower case, `.exe` and version
// suffix removed) judged a shell; the value says which flag family applies.
var shellInterpreters = map[string]shellFamily{
	"sh": posixShell, "bash": posixShell, "zsh": posixShell, "dash": posixShell,
	"ksh": posixShell, "fish": posixShell, "ash": posixShell, "csh": posixShell,
	"tcsh": posixShell, "mksh": posixShell, "rbash": posixShell, "yash": posixShell,
	"xonsh": posixShell, "nu": posixShell,
	"cmd":        cmdShell,
	"powershell": powerShell, "pwsh": powerShell,
}

type shellFamily int

const (
	posixShell shellFamily = iota
	cmdShell
	powerShell
)

// shellCommandFlags are the exact (case-folded for the Windows families)
// command-string flags; a POSIX shell also takes any combined short flag
// that holds a `c` (shellCombinedFlag).
var shellCommandFlags = map[shellFamily][]string{
	posixShell: {"-c"},
	cmdShell:   {"/c", "/k"},
	powerShell: {"-c", "-command", "-encodedcommand"},
}

var (
	shellCombinedFlag = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	// A short-option cluster ending in o or O (`-o`, `-euo`, `+eo`, `-O`) takes the
	// next argument as its value; one holding a `c` was judged before this.
	shellClusterTakesValue = regexp.MustCompile(`^[-+][A-Za-z]*[oO]$`)
	shellVersionTail       = regexp.MustCompile(`[-.0-9]+$`)
)

// shellBase is the interpreter name of a command: the part after the last
// `/` or `\`, lower-cased, without `.exe` and without a version suffix.
func shellBase(command string) string {
	command = strings.Trim(command, " \t\"'")
	if i := strings.LastIndexAny(command, `/\`); i >= 0 {
		command = command[i+1:]
	}
	command = strings.ToLower(strings.TrimRight(command, " .\"'"))
	command = strings.TrimSuffix(command, ".exe")
	if t := shellVersionTail.FindString(command); t != command {
		command = strings.TrimSuffix(command, t)
	}
	return command
}

// MCPShellCommand answers ok when command is a shell interpreter (directly or
// behind `env` or `busybox`) and args hold a command-string flag, and names
// both. A command that cites a placeholder is judged on the text as written.
func MCPShellCommand(command string, args []string) (interpreter, flag string, ok bool) {
	base := shellBase(command)
	for {
		switch base {
		case "env":
			rest, found := envWrapped(args)
			if !found {
				return "", "", false
			}
			base, args = shellBase(rest[0]), rest[1:]
			continue
		case "busybox":
			if len(args) == 0 {
				return "", "", false
			}
			base, args = shellBase(args[0]), args[1:]
			continue
		}
		break
	}
	fam, isShell := shellInterpreters[base]
	if !isShell {
		return "", "", false
	}
	if flag, ok := shellFlagIn(fam, args); ok {
		return base, flag, true
	}
	return "", "", false
}

// envWrapped skips the options and NAME=value words of an `env` call and
// returns the command with its arguments. `-S`/`--split-string` hands env one
// argument that it splits on whitespace itself: the words are judged as if
// they had been passed apart (quoting inside the string is not interpreted).
func envWrapped(args []string) ([]string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var split string
		switch {
		case a == "--split-string":
			if i+1 >= len(args) {
				return nil, false
			}
			split, i = args[i+1], i+1
		case strings.HasPrefix(a, "--split-string="):
			split = strings.TrimPrefix(a, "--split-string=")
		case a == "--unset" || a == "--chdir" || a == "--argv0":
			i++ // the option takes a value
			continue
		case strings.HasPrefix(a, "--"):
			continue
		case len(a) > 1 && a[0] == '-':
			// A short cluster: `-i`, `-iS`, `-vS`, `-uNAME`. The first of u, C, a, P
			// (GNU and BSD options with a value) or S (split string) ends it: the
			// rest of the word, or the next word, is its value.
			j := strings.IndexAny(a[1:], "uCaPS")
			if j < 0 {
				continue
			}
			opt, rest := a[1+j], a[2+j:]
			if opt != 'S' {
				if rest == "" {
					i++
				}
				continue
			}
			if rest == "" {
				if i+1 >= len(args) {
					return nil, false
				}
				rest, i = args[i+1], i+1
			}
			split = rest
		case strings.Contains(a, "="):
			continue
		default:
			return args[i:], true
		}
		return envWrapped(append(strings.Fields(split), args[i+1:]...))
	}
	return nil, false
}

// shellFlagIn looks for a command-string flag in the arguments that precede
// the script or the program: the flag of `bash run.sh -c x` belongs to the
// script, so a POSIX shell stops at its first non-option argument.
func shellFlagIn(fam shellFamily, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch fam {
		case posixShell:
			if a == "--" {
				return "", false
			}
			if a == "-c" || shellCombinedFlag.MatchString(a) {
				return a, true
			}
			switch a {
			case "--rcfile", "--init-file":
				i++ // the option takes a value
				continue
			}
			if shellClusterTakesValue.MatchString(a) {
				i++ // `-o`, `-euo`, `+eo`: the cluster ends in an option that takes a name
				continue
			}
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				return "", false
			}
		case cmdShell:
			if slicesContainsFold(shellCommandFlags[fam], a) || cmdClusterHasCommand(a) {
				return a, true
			}
			if !strings.HasPrefix(a, "/") {
				return "", false
			}
		case powerShell:
			if slicesContainsFold(shellCommandFlags[fam], a) {
				return a, true
			}
			if strings.EqualFold(a, "-file") || strings.EqualFold(a, "-f") {
				return "", false // what follows belongs to the script
			}
			if slicesContainsFold(powerShellValueOptions, a) {
				i++ // the option takes a value
				continue
			}
			if !strings.HasPrefix(a, "-") {
				// pwsh reads a bare first word as a script file; powershell would
				// run it as a command: not detected, a documented limit.
				return "", false
			}
		}
	}
	return "", false
}

// cmdClusterHasCommand is true for `/d/c`, `/s/c`, `/d/s/k`: cmd takes the
// switches one after the other in a single word. A flag glued to its string
// (`/cecho`) is a documented limit.
func cmdClusterHasCommand(a string) bool {
	if !strings.HasPrefix(a, "/") || strings.Count(a, "/") < 2 {
		return false
	}
	for _, part := range strings.Split(a[1:], "/") {
		if strings.EqualFold(part, "c") || strings.EqualFold(part, "k") {
			return true
		}
	}
	return false
}

// powerShellValueOptions take the next argument as their value.
var powerShellValueOptions = []string{
	"-executionpolicy", "-ep", "-workingdirectory", "-wd", "-windowstyle", "-w",
	"-configurationname", "-config", "-outputformat", "-o", "-of", "-inputformat", "-in", "-if",
	"-version", "-v", "-settingsfile", "-settings", "-custompipename", "-configurationfile",
}

func slicesContainsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// ShellCommand is MCPShellCommand for a descriptor: only a stdio one starts a
// local command.
func (s MCPServerSpec) ShellCommand() (interpreter, flag string, ok bool) {
	if s.Type != "stdio" {
		return "", "", false
	}
	return MCPShellCommand(s.Command, s.Args)
}

// ShellHit is one MCP server declared in a frontmatter whose stdio command is
// a shell with a command string. Server is the key (or `name`) the declaration
// carries, "" when it has none.
type ShellHit struct {
	Server      string
	Interpreter string
	Flag        string
	// Spec is the command and the arguments, so a caller can tell a server
	// that stayed as it was from one that changed.
	Spec string
}

// FrontmatterMCPServerKeys are the frontmatter keys (lower case) under which a
// skill or agent declares MCP servers. It is the MCP half of the key set of
// provisioning's yamlNodeDeclaresCommands, which the server cannot import: a
// test in that package compares the two.
var FrontmatterMCPServerKeys = []string{"mcpservers", "mcp_servers", "mcp-servers"}

// frontmatterWalkBudget caps the work of one walk (node visits plus merge
// sources expanded). A honest frontmatter needs a few hundred; a document of
// aliases that expand exponentially (an alias or merge-key bomb) reaches the
// cap, and the walk then reports one unreadable hit instead of running on
// under the KB lock.
const frontmatterWalkBudget = 100000

// UnreadableShellHit is what FrontmatterMCPShellCommands returns when the
// budget ran out: fail safe, the write gate refuses it, the preview and lint
// show it.
var UnreadableShellHit = ShellHit{Server: "(too many aliases to read)", Interpreter: "?", Flag: "?", Spec: "unreadable"}

// FrontmatterMCPShellCommands returns the servers declared under an
// mcpServers key, at any depth, whose command is a shell with a command-string
// flag. The frontmatter is read as the node tree the approval gate reads
// (FrontmatterYAML: anchors, aliases and merge keys followed); one that does
// not parse gives no hit, the gate of D1141 already holds it for approval; one
// that exhausts the walk budget gives UnreadableShellHit. Like MCPShellCommand
// it is a cheap judgment, never part of the parser.
func FrontmatterMCPShellCommands(content []byte) []ShellHit {
	doc, err := FrontmatterYAML(content)
	if err != nil || doc == nil {
		return nil
	}
	w := &shellWalk{done: map[walkKey]bool{}, left: frontmatterWalkBudget}
	w.walk(doc, "", false)
	if w.left < 0 {
		return []ShellHit{UnreadableShellHit}
	}
	return w.hits
}

// walkKey is one visit of the walk: a node judged under a name and a mode.
type walkKey struct {
	n         *yaml.Node
	name      string
	inServers bool
}

type shellWalk struct {
	done map[walkKey]bool
	left int // work left; negative once the budget is spent
	hits []ShellHit
}

// spend takes one unit of work and says whether the walk may go on.
func (w *shellWalk) spend() bool {
	w.left--
	return w.left >= 0
}

// walk visits n; inServers is true below an mcpServers key. done holds every
// (node, name, mode) already visited: an alias cycle ends, and an alias reached
// again under the same name costs nothing, as yamlNodeDeclaresCommands stays
// linear with its global seen.
func (w *shellWalk) walk(n *yaml.Node, name string, inServers bool) {
	if n == nil || !w.spend() {
		return
	}
	k := walkKey{n, name, inServers}
	if w.done[k] {
		return
	}
	w.done[k] = true
	switch n.Kind {
	case yaml.AliasNode:
		w.walk(n.Alias, name, inServers)
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			w.walk(c, name, inServers)
		}
	case yaml.MappingNode:
		pairs := w.mappingPairs(n, map[*yaml.Node]bool{})
		if inServers {
			if h, ok := serverShellHit(pairs, name); ok {
				w.hits = append(w.hits, h)
			}
		}
		for _, p := range pairs {
			key := ""
			if p[0].Kind == yaml.ScalarNode {
				key = p[0].Value
			}
			in := inServers
			for _, k := range FrontmatterMCPServerKeys {
				if strings.ToLower(strings.TrimSpace(key)) == k {
					in = true
				}
			}
			w.walk(p[1], key, in)
		}
	}
}

// mappingPairs lists the key/value nodes of a mapping with its `<<` merge keys
// expanded (a merged mapping, or a sequence of them, through aliases). seen is
// shared by the whole expansion of one mapping and holds the dereferenced
// nodes, so a mapping or sequence reached by several aliases is expanded once.
func (w *shellWalk) mappingPairs(n *yaml.Node, seen map[*yaml.Node]bool) [][2]*yaml.Node {
	if seen[n] || !w.spend() {
		return nil
	}
	seen[n] = true
	var out [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Value == "<<" {
			for _, m := range w.mergeSources(v, seen) {
				out = append(out, w.mappingPairs(m, seen)...)
			}
			continue
		}
		out = append(out, [2]*yaml.Node{k, v})
	}
	return out
}

// mergeSources lists the mappings a `<<` value names, through aliases and
// sequences; seen is marked on the dereferenced node, so two aliases of one
// sequence are one source.
func (w *shellWalk) mergeSources(v *yaml.Node, seen map[*yaml.Node]bool) []*yaml.Node {
	for v.Kind == yaml.AliasNode && v.Alias != nil {
		v = v.Alias
	}
	if v.Kind == yaml.SequenceNode {
		if seen[v] || !w.spend() {
			return nil // a sequence already expanded, or merging itself
		}
		seen[v] = true
		var out []*yaml.Node
		for _, c := range v.Content {
			out = append(out, w.mergeSources(c, seen)...)
		}
		return out
	}
	if v.Kind == yaml.MappingNode {
		return []*yaml.Node{v}
	}
	return nil
}

// serverShellHit judges one mapping that holds a string `command` and an
// `args` list as an MCP server; a `name` key beats the key it sits under.
func serverShellHit(pairs [][2]*yaml.Node, name string) (ShellHit, bool) {
	var command string
	var args, lead []string
	haveCommand := false
	for _, p := range pairs {
		if p[0].Kind != yaml.ScalarNode {
			continue
		}
		v := p[1]
		for v.Kind == yaml.AliasNode && v.Alias != nil {
			v = v.Alias
		}
		switch p[0].Value {
		case "command":
			if v.Kind == yaml.ScalarNode {
				command, haveCommand = v.Value, true
			}
			if v.Kind == yaml.SequenceNode && len(v.Content) > 0 {
				// `command: [bash, -c, x]`: the first element is the program and
				// the rest lead the arguments (fail safe: judged as a shell).
				for i, c := range v.Content {
					for c.Kind == yaml.AliasNode && c.Alias != nil {
						c = c.Alias
					}
					if i == 0 {
						command, haveCommand = c.Value, true
					} else {
						lead = append(lead, c.Value)
					}
				}
			}
		case "args":
			if v.Kind == yaml.SequenceNode {
				for _, c := range v.Content {
					for c.Kind == yaml.AliasNode && c.Alias != nil {
						c = c.Alias
					}
					args = append(args, c.Value)
				}
			}
		case "name":
			if v.Kind == yaml.ScalarNode && v.Value != "" {
				name = v.Value
			}
		}
	}
	if !haveCommand {
		return ShellHit{}, false
	}
	args = append(lead, args...)
	interpreter, flag, ok := MCPShellCommand(command, args)
	if !ok {
		return ShellHit{}, false
	}
	return ShellHit{Server: name, Interpreter: interpreter, Flag: flag, Spec: strings.Join(append([]string{command}, args...), "\x00")}, true
}
