package main

// The mounting half of `kb clone --tree`: the token rule, the question, the
// clones and what is recorded of the tree.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

// treeRecordKey is the key of the root clone's local git config listing the
// KBs seen: it goes away with the folder and no remote can write it.
const treeRecordKey = "cartographer.tree"

// kbTreePrompter returns who asks the questions, and whether there is anybody
// to answer them. A variable so a test answers.
var kbTreePrompter = func() (setupPrompter, bool) {
	return setupPrompter{in: bufio.NewReader(os.Stdin), out: os.Stdout}, isInteractive()
}

// checkTokens keeps out a KB to which the server would later send
// default.token although it is not where the root is: the leak would come from
// the server's syncs, long after this command.
func (p *treePlan) checkTokens() {
	for _, n := range p.nodes[1:] {
		origin := kbregistry.HTTPOrigin(n.address)
		if n.state != treeToMount || origin == "" || origin == kbregistry.HTTPOrigin(p.rootAddress) {
			continue
		}
		if _, ok := config.KBCredentialFile(p.credDir, n.name, config.CredentialToken); ok {
			n.detail = fmt.Sprintf("the server will use %s.token for this address", n.name)
		} else if _, ok := config.CredentialFile(p.credDir, n.name, config.CredentialToken); ok {
			n.state = treeNeedsToken
		}
	}
}

// agentLines names the agents of this machine that will receive what the KBs in
// names can install.
func agentLines(names []string) []string {
	var out []string
	for _, agent := range receivingAgents(names) {
		out = append(out, fmt.Sprintf("%s will receive the skills, agents and instructions of all %d at its next sync; hooks, MCP servers and executables will wait for approval as always.", show(agent), len(names)))
	}
	return out
}

// receivingAgents are those that follow the server, and those already bound to
// one of names.
func receivingAgents(names []string) []string {
	dir, err := clientconfig.TargetDir()
	if err != nil {
		return nil
	}
	cfg, err := clientconfig.Load(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, agent := range cfg.Agents {
		bound, explicit := cfg.BoundKBs(agent)
		if !explicit || slices.ContainsFunc(bound, func(b string) bool { return slices.Contains(names, b) }) {
			out = append(out, agent)
		}
	}
	return out
}

// record writes the keys of every KB listed in the root clone's git config.
func (p *treePlan) record() {
	root := p.nodes[0]
	if root.state != treeMounted {
		return
	}
	dir := filepath.Join(p.dataDir, root.local)
	if !gitx.IsRepo(dir) {
		return
	}
	keys := make([]string, 0, len(p.nodes))
	for _, n := range p.nodes {
		if n.state != treeNotAccepted {
			keys = append(keys, n.key)
		}
	}
	data, err := json.Marshal(keys)
	if err == nil {
		err = gitx.SetLocalConfig(dir, treeRecordKey, string(data))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Warning: the list of the tree was not recorded:", err)
	}
}

// cloneTreeKB clones n into a dotted folder, which KB discovery does not see,
// checks it there and renames it into place.
func (p *treePlan) cloneTreeKB(ctx context.Context, n *treeNode, isRoot bool, timeout time.Duration, cfg *config.Config) error {
	if err := ctx.Err(); err != nil {
		return errors.New("interrupted")
	}
	scratch := filepath.Join(p.dataDir, "."+n.name+".tree")
	if err := os.RemoveAll(scratch); err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	built := filepath.Join(scratch, n.name)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := gitx.CloneTo(cctx, io.Discard, n.address, built, gitx.NoRedirectEnv(n.address)...); err != nil {
		if ctx.Err() != nil {
			return errors.New("interrupted")
		}
		return errors.New(gitx.RemoteReason(err))
	}
	if !isKBDir(built) {
		return errors.New("not a KB")
	}
	if reason := foreignReasonFor(cfg, kbMount{Name: n.name}, kb.CheckForeignTree(built)); reason != "" {
		return errors.New(reason)
	}
	// The server's later syncs must not follow a redirect either.
	if !isRoot {
		if err := gitx.SetLocalConfig(built, "http.followRedirects", "false"); err != nil {
			return err
		}
	}
	dest := filepath.Join(p.dataDir, n.name)
	if err := checkRegistryVacant(dest); err != nil {
		return fmt.Errorf("%s exists and is not empty", dest)
	}
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(built, dest)
}

// clone mounts pending, the root first: if it fails nothing else is tried.
func (p *treePlan) clone(ctx context.Context, pending []*treeNode, timeout time.Duration, cfg *config.Config) (done int) {
	var mu sync.Mutex
	count := 0
	run := func(n *treeNode) {
		err := p.cloneTreeKB(ctx, n, n == p.nodes[0], timeout, cfg)
		mu.Lock()
		defer mu.Unlock()
		count++
		if err != nil {
			n.state, n.detail = treeCloneFailed, err.Error()
			fmt.Printf("[%d/%d] %s: %s\n", count, len(pending), show(n.name), n.describe())
			return
		}
		n.state, n.local = treeMounted, n.name
		done++
		fmt.Printf("[%d/%d] %s: mounted\n", count, len(pending), show(n.name))
	}
	rest := pending
	if len(pending) > 0 && pending[0] == p.nodes[0] {
		run(pending[0])
		if p.nodes[0].state != treeMounted {
			return done
		}
		rest = pending[1:]
	}
	keys := make([]string, len(rest))
	for i, n := range rest {
		keys[i] = n.name
	}
	runCloneJobs(maxParallelClones, false, keys, func(i int) cloneOutcome {
		run(rest[i])
		return cloneOutcome{}
	})
	return done
}
