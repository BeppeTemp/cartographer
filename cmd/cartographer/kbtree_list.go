package main

// `kb clone --tree` mounts a KB and the KBs it groups (`contains`, D2582).
// `contains` is text written by whoever writes the parent KB: following it
// makes this machine contact addresses somebody else chose, with this person's
// git credentials. Nothing outside the root's group is contacted (the rules are
// kbregistry.TreeRoot's), redirects are off, and nothing else in Cartographer
// acts on `contains`.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

const (
	// treeMaxKBs is what a subtree binding serves.
	treeMaxKBs   = kb.DescendantsCap
	treeMaxDepth = 8
	treeReaders  = 4
)

type kbTreeOptions struct {
	remote, name, data, config  string
	local, dryRun, yes, restart bool
	timeout                     time.Duration
}

type treeState int

const (
	treeToMount treeState = iota
	treeMounted           // found already mounted, or mounted by this run
	treeNotReadable
	treeNotReachable
	treeNotChecked
	treeMoved
	treeNotKB
	treeEmpty
	treeSettingsRefused
	treeNameTaken
	treeOutside
	treeNotAccepted
	treeNeedsToken
	treeCloneFailed
)

// retryable states may succeed by running the command again.
func (s treeState) retryable() bool {
	return s == treeNotReachable || s == treeNotChecked || s == treeCloneFailed
}

// treeNode is one KB of the tree.
type treeNode struct {
	name, parent string
	depth        int
	// tries are the addresses to contact, in order; address is the one that
	// answered (or the one shown).
	tries   []string
	address string
	key     string
	state   treeState
	detail  string
	local   string // the name it is already mounted under

	items []kb.Relation
	raws  []string
}

// newTreeNode judges the address of one item of `contains`.
func newTreeNode(root kbregistry.TreeRoot, rel kb.Relation, raw, parent string, depth int) *treeNode {
	c := root.Child(raw)
	n := &treeNode{name: rel.Name, parent: parent, depth: depth, tries: c.Tries, address: c.Address, key: c.Key}
	switch {
	case c.Refused:
		// No key: the text itself tells one refused item from another.
		n.state, n.key = treeNotAccepted, "raw:"+raw
	case len(c.Tries) == 0:
		n.state = treeOutside
	}
	return n
}

// readTreeKB reads the `contains` of the KB n, trying its addresses in order,
// and sets its state. Nothing but settings.yaml and data/index.md is read.
func readTreeKB(ctx context.Context, n *treeNode, timeout time.Duration) {
	var failed treeState
	var why, at string
	for _, address := range n.tries {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		entries, _, err := gitx.FetchTree(rctx, address, "", os.TempDir(), gitx.TreeLimits{
			MaxEntries: 2, MaxFileSize: 1 << 20,
			Skip: func(p string) bool { return p != kb.SettingsFile && p != "data/index.md" },
		}, gitx.NoRedirectEnv(address)...)
		cancel()
		state, detail := treeToMount, ""
		if err != nil {
			switch {
			case strings.HasPrefix(err.Error(), "data/index.md:"):
				state = treeNotKB
			case strings.HasPrefix(err.Error(), kb.SettingsFile+":"):
				state, detail = treeSettingsRefused, err.Error()
			default:
				switch gitx.ClassifyReadFailure(err) {
				case gitx.ReadRefused:
					state = treeNotReadable
				case gitx.ReadUnreachable:
					state = treeNotReachable
				case gitx.ReadMoved:
					state = treeMoved
				case gitx.ReadEmpty:
					state = treeEmpty
				default:
					state, detail = treeNotChecked, gitx.RemoteReason(err)
				}
				// "not readable" wins over the other reasons.
				if failed == treeToMount || state == treeNotReadable {
					failed, why, at = state, detail, address
				}
				if state != treeEmpty {
					continue
				}
			}
		}
		n.address = address
		if err == nil {
			state, detail = n.parse(entries)
		}
		n.state, n.detail = state, detail
		return
	}
	n.state, n.detail, n.address = failed, why, at
}

// parse fills the items of n from the files read.
func (n *treeNode) parse(entries []gitx.TreeEntry) (treeState, string) {
	var isKB bool
	var settings []byte
	for _, e := range entries {
		switch e.Path {
		case "data/index.md":
			isKB = true
		case kb.SettingsFile:
			settings = e.Content
		}
	}
	if !isKB {
		return treeNotKB, ""
	}
	s, findings, err := kb.ParseSettings(settings)
	if err != nil {
		return treeSettingsRefused, err.Error()
	}
	for _, f := range findings {
		if f.Refuse {
			return treeSettingsRefused, f.String()
		}
	}
	n.items, n.raws = s.Contained(), s.ContainedAsWritten()
	return treeToMount, ""
}

// treePlan is what the walk found.
type treePlan struct {
	root kbregistry.TreeRoot
	// rootHost is the host of the root's address, "" for a local one.
	rootHost         string
	nodes            []*treeNode // level by level, in declaration order
	notes            []string
	dataDir, credDir string
	// rootAddress is what the token rule compares every other address with.
	rootAddress string
}

// localKBs returns the keys of the KBs mounted here, with their names, and the
// names that are taken, lower-cased.
func localKBs(dataDir string, cfg *config.Config) (keys map[string]string, names map[string]bool, err error) {
	keys = map[string]string{}
	// default.* credential files are everybody's; routed is a path of the server.
	names = map[string]bool{config.DefaultCredentialName: true, path.Base(mcpserver.RoutedMountPath): true}
	add := func(remote, name string) {
		if key, err := kbregistry.RemoteKey(remote); err == nil {
			keys[key] = name
		}
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	for _, e := range entries {
		names[strings.ToLower(e.Name())] = true
		dir := filepath.Join(dataDir, e.Name())
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && isKBDir(dir) {
			// The address as stored, and as the person's url.<base>.insteadOf
			// rewrites it: either one identifies the KB.
			if origin, err := gitx.RemoteURL(dir, "origin"); err == nil {
				add(strings.TrimSpace(origin), e.Name())
			}
			if origin, err := gitx.LocalConfig(dir, "remote.origin.url"); err == nil {
				add(strings.TrimSpace(origin), e.Name())
			}
		}
	}
	for _, spec := range cfg.KBs {
		name := resolveKBName(spec, spec.Path)
		names[strings.ToLower(name)] = true
		add(spec.Remote, name)
	}
	return keys, names, nil
}

// walkTree reads the tree level by level from root.
func walkTree(ctx context.Context, p *treePlan, root *treeNode, mounted map[string]string, taken map[string]bool, timeout time.Duration) {
	seen := map[string]string{} // key -> the name it was first listed under
	claimed := map[string]bool{}
	level := []*treeNode{root}
	seen[root.key] = root.name
	left := 0
	for len(level) > 0 {
		var read []*treeNode
		var keys []string
		for _, n := range level {
			if local, ok := mounted[n.key]; ok && n.state != treeNotAccepted {
				n.local = local
			}
			if len(n.tries) > 0 {
				read = append(read, n)
				keys = append(keys, n.key)
			}
		}
		runCloneJobs(treeReaders, false, keys, func(i int) cloneOutcome {
			readTreeKB(ctx, read[i], timeout)
			return cloneOutcome{}
		})
		var next []*treeNode
		for _, n := range level {
			switch {
			case n.local != "":
				n.state = treeMounted
			case n.state == treeToMount:
				lower := strings.ToLower(n.name)
				if claimed[lower] || taken[lower] {
					n.state = treeNameTaken
				} else {
					claimed[lower] = true
				}
			}
			p.nodes = append(p.nodes, n)
		}
		for _, n := range level {
			for i, rel := range n.items {
				if i >= len(n.raws) {
					break
				}
				child := newTreeNode(p.root, rel, n.raws[i], n.name, n.depth+1)
				if first, ok := seen[child.key]; ok {
					if first != child.name {
						p.notes = append(p.notes, fmt.Sprintf("%s names %s as %s: that entry will not resolve", n.name, first, child.name))
					}
					continue
				}
				if child.depth > treeMaxDepth || len(p.nodes)+len(next) >= treeMaxKBs {
					left++
					continue
				}
				seen[child.key] = child.name
				next = append(next, child)
			}
		}
		level = next
	}
	if left > 0 {
		p.notes = append(p.notes, fmt.Sprintf("stopped at the limit of %d KBs and %d levels below the root: %d entries left out; run the command on a KB further down to continue from there", treeMaxKBs, treeMaxDepth, left))
	}
}

// show makes a name or an address safe to print.
func show(s string) string { return escapeControl(gitx.RedactRemoteURL(s)) }

// cloneCommand is the command that mounts n by hand, "" when it cannot be
// pasted safely.
func cloneCommand(address, name string) string {
	if escapeControl(address) != address || !gitx.Pasteable(address) || !gitx.Pasteable(name) || gitx.RedactRemoteURL(address) != address {
		return ""
	}
	return "cartographer kb clone " + gitx.ShellQuote(address) + " " + name
}

// describe is the state of n in words.
func (n *treeNode) describe() string {
	switch n.state {
	case treeToMount:
		if n.detail != "" {
			return "to mount; " + escapeControl(n.detail)
		}
		return "to mount"
	case treeMounted:
		if n.local != n.name {
			return "already mounted as " + show(n.local)
		}
		return "already mounted"
	case treeNotReadable:
		return "not readable: no access, or no such repository (git does not say which)"
	case treeNotReachable:
		return "not reachable: check the network and run again"
	case treeNotChecked:
		return "not checked: " + escapeControl(n.detail)
	case treeMoved:
		return "moved: the address redirects; fix it in the parent's contains"
	case treeNotKB:
		return "not a KB"
	case treeEmpty:
		return "empty: the remote has no commit"
	case treeSettingsRefused:
		return "settings refused: " + escapeControl(n.detail)
	case treeNameTaken:
		text := "name taken: "
		if cmd := cloneCommand(n.address, "<other-name>"); cmd != "" {
			text += "`" + cmd + "` mounts it, but its parent will not find it under that name; "
		}
		return text + "to have it in the tree rename the item in the parent's contains, or the KB that holds the name (`cartographer kb rename`), and run again"
	case treeOutside:
		text := "outside the group"
		if cmd := cloneCommand(n.address, n.name); cmd != "" {
			text += ": " + cmd
		}
		return text
	case treeNotAccepted:
		return "address not accepted"
	case treeNeedsToken:
		return fmt.Sprintf("not mounted: the server would send default.token to the host of this address; add %s.token to its credentials directory and run again", show(n.name))
	case treeCloneFailed:
		return "clone failed: " + escapeControl(n.detail)
	}
	return ""
}

func (p *treePlan) line(n *treeNode) string {
	parent := "root"
	if n.parent != "" {
		parent = "in " + show(n.parent)
	}
	return fmt.Sprintf("  %s  %s  (%s)  %s", show(n.name), show(n.address), parent, n.describe())
}

func (p *treePlan) print() {
	for _, n := range p.nodes {
		fmt.Println(p.line(n))
	}
	for _, note := range p.notes {
		fmt.Println(escapeControl(note))
	}
	outside := slices.ContainsFunc(p.nodes, func(n *treeNode) bool { return n.state == treeOutside })
	if outside && p.rootHost != "" && !strings.Contains(p.rootHost, ".") {
		fmt.Println("The root's host has no dot: a host alias of the ssh configuration never equals the real host. Clone the root by its real address.")
	}
}

// cmdKBTree is `kb clone --tree`. Exit codes: 0 everything accepted that can be
// read is mounted; 3 the root is mounted and something may succeed by running
// again; 1 the root is not mounted, the person declined or the restart failed;
// 2 usage, or no terminal and no --yes.
func cmdKBTree(o kbTreeOptions) int {
	usage := func(msg string) int {
		fmt.Fprintln(os.Stderr, "Error:", msg)
		return 2
	}
	if problem := remoteCredentialProblem(o.remote); problem != "" {
		return usage(problem)
	}
	key, err := kbregistry.RemoteKey(o.remote)
	if err != nil {
		return usage("--tree does not accept this remote address")
	}
	rules, err := kbregistry.NewTreeRoot(o.remote)
	if err != nil {
		return usage("--tree does not accept this remote address")
	}
	if code := checkLocalTarget("kb clone", o.data, o.local); code != 0 {
		return code
	}
	dataDir := o.data
	if dataDir == "" {
		dataDir = resolveServerDataDir(o.config)
	}
	configPath, _ := serverConfigFile(o.config)
	cfg := &config.Config{}
	if configPath != "" {
		if loaded, err := config.Load(configPath); err == nil {
			cfg = loaded
		}
	}
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	mounted, taken, err := localKBs(dataDir, cfg)
	if err != nil {
		return fail(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := onInterrupt(cancel)
	defer stop()

	// The host is the first segment of the key; a local address has none.
	host, _, _ := strings.Cut(key, "/")
	if filepath.IsAbs(o.remote) || strings.HasPrefix(o.remote, "file:") {
		host = ""
	}
	p := &treePlan{root: rules, rootHost: host, rootAddress: o.remote,
		dataDir: dataDir, credDir: serverCredentialsDir(configPath, dataDir)}
	root := &treeNode{name: o.name, tries: []string{o.remote}, address: o.remote, key: key}
	walkTree(ctx, p, root, mounted, taken, o.timeout)
	p.checkTokens()
	p.print()
	if ctx.Err() != nil {
		fmt.Println("Interrupted; nothing was changed.")
		if root.state == treeMounted {
			return 3
		}
		return 1
	}
	if root.state != treeMounted && root.state != treeToMount {
		fmt.Fprintln(os.Stderr, "Error: the root KB cannot be mounted")
		return 1
	}
	if o.dryRun {
		return 0
	}

	var pending []*treeNode
	var names []string
	for _, n := range p.nodes {
		if n.state == treeToMount {
			pending = append(pending, n)
			names = append(names, n.name)
		}
	}
	asked := false
	if len(pending) > 0 {
		prompter, terminal := kbTreePrompter()
		for _, line := range agentLines(names) {
			fmt.Println(line)
		}
		if !o.yes {
			if !terminal {
				fmt.Fprintln(os.Stderr, "Error: no terminal to confirm on: nothing was mounted; --yes mounts the KBs of the root's group")
				return 2
			}
			answer := strings.ToLower(prompter.ask(fmt.Sprintf("Mount these %d KBs? [y/N]", len(pending)), ""))
			if answer != "y" && answer != "yes" {
				p.record()
				fmt.Println("Nothing was mounted.")
				return 1
			}
			asked = true
		}
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			return fail(err)
		}
	}
	done := p.clone(ctx, pending, o.timeout, cfg)
	interrupted := ctx.Err() != nil
	stop()
	p.record()

	if len(pending) == 0 {
		fmt.Println("Nothing left to mount.")
	} else {
		fmt.Printf("%d KB(s) mounted.\n", done)
	}
	retry, header := false, false
	for _, n := range p.nodes {
		retry = retry || n.state.retryable()
		if n.state == treeMounted || n.state == treeToMount {
			continue
		}
		if !header {
			fmt.Println("Not mounted:")
			header = true
		}
		fmt.Println(p.line(n))
	}
	fmt.Println("To check the push access of the mounted KBs: cartographer doctor")

	code := 0
	if done > 0 {
		base := serverHealthBaseURL(o.config)
		switch {
		case base == "":
			fmt.Println(noHealthListenerHint)
		case !interrupted && (o.restart || asked):
			// The first start indexes every new KB: longer than one restart.
			ok, failed := restartLocalServiceWithin(base, o.config, setupReadyTimeout)
			if failed {
				code = restartFailedExit
			} else if ok {
				fmt.Println(syncHintFor(""))
				fmt.Println(openSessionsLine)
			}
		default:
			fmt.Println("Restart the service to mount them: cartographer service restart")
			fmt.Println(syncHintFor(""))
		}
	}
	switch {
	case root.state != treeMounted || code != 0:
		return 1
	case retry || interrupted:
		return 3
	}
	return 0
}
