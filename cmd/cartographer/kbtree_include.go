package main

// The KBs of a tree outside the root's group (`kb clone --tree`): each is
// contacted only after its own yes, or its --include.

import (
	"context"
	"fmt"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbregistry"
)

type treeInclude struct {
	w *treeWalker
	// flags maps the key of each --include to the address as given.
	flags map[string]string
	// decided are the nodes already accepted or asked about.
	decided map[*treeNode]bool
}

func newTreeInclude(w *treeWalker, addresses []string) *treeInclude {
	in := &treeInclude{w: w, flags: map[string]string{}, decided: map[*treeNode]bool{}}
	for _, a := range addresses {
		key := w.p.root.Child(a).Key
		if key == "" {
			key = "refused:" + a // no node's key: a refused one is "raw:..."
		}
		in.flags[key] = a
	}
	return in
}

// offerable says whether n can be accepted: not over clear text, which would
// show this person's credentials to the network.
func offerable(n *treeNode) bool {
	lower := strings.ToLower(n.address)
	return !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "git://")
}

// expand accepts what --include names, and what that brings into view.
func (in *treeInclude) expand(ctx context.Context) {
	for {
		var batch []*treeNode
		for _, n := range in.w.p.nodes {
			// No address to try: outside the group, mounted or not.
			_, named := in.flags[n.key]
			if named && len(n.tries) == 0 && offerable(n) && !in.decided[n] {
				in.decided[n] = true
				batch = append(batch, n)
			}
		}
		if len(batch) == 0 {
			return
		}
		in.accept(ctx, batch)
	}
}

// accept reads the KBs of batch and what they group, judged against the root's
// group like everything else.
func (in *treeInclude) accept(ctx context.Context, batch []*treeNode) {
	for _, n := range batch {
		n.tries, n.state = []string{n.address}, treeToMount
	}
	in.w.walk(ctx, batch, true)
}

// ask asks for each KB outside the group, default no, in further rounds while
// an accepted one brings new ones. It reports whether any was accepted.
func (in *treeInclude) ask(ctx context.Context, prompter setupPrompter, group []string) (accepted bool) {
	p := in.w.p
	warned := false
	for ctx.Err() == nil {
		var batch []*treeNode
		for _, n := range p.nodes {
			if n.state != treeOutside || !offerable(n) || in.decided[n] {
				continue
			}
			in.decided[n] = true
			if !warned {
				for _, agent := range receivingAgents(append([]string{n.name}, group...)) {
					fmt.Printf("%s will also receive the skills, agents and instructions of a KB accepted here.\n", show(agent))
				}
				warned = true
			}
			if confirm(prompter, fmt.Sprintf("Outside the group: also mount %s from %s (in %s), with the KBs of the root's group it names?%s [y/N]",
				show(n.name), show(n.address), show(n.parent), p.tokenNotice(n))) {
				batch = append(batch, n)
			}
		}
		if len(batch) == 0 {
			break
		}
		accepted = true
		before, notes := len(p.nodes), len(p.notes)
		in.accept(ctx, batch)
		in.expand(ctx)
		p.checkTokens()
		for _, n := range append(batch, p.nodes[before:]...) {
			fmt.Println(p.line(n))
		}
		for _, note := range p.notes[notes:] {
			fmt.Println(escapeControl(note))
		}
	}
	return accepted
}

// tokenNotice says, before the yes, that the server already holds a token of
// n's name and would send it to n's host: the parent KB chose both.
func (p *treePlan) tokenNotice(n *treeNode) string {
	origin := kbregistry.HTTPOrigin(n.address)
	if origin == "" || origin == kbregistry.HTTPOrigin(p.rootAddress) {
		return ""
	}
	if _, ok := config.KBCredentialFile(p.credDir, n.name, config.CredentialToken); !ok {
		return ""
	}
	return fmt.Sprintf(" The server will send %s.token to this address.", show(n.name))
}

// unmatched refuses an --include that names no KB of the tree, or one that is
// never offered.
func (in *treeInclude) unmatched() error {
	found := map[string]bool{}
	for _, n := range in.w.p.nodes {
		if _, ok := in.flags[n.key]; ok {
			if n.state == treeOutside && !offerable(n) {
				return fmt.Errorf("--include does not take a clear-text address; mount it by hand: %s", cloneCommand(n.address, n.name))
			}
			found[n.key] = true
		}
	}
	for key, address := range in.flags {
		if !found[key] {
			return fmt.Errorf("--include %s: no KB of the tree has this address", show(address))
		}
	}
	return nil
}

func confirm(prompter setupPrompter, question string) bool {
	answer := strings.ToLower(prompter.ask(question, ""))
	return answer == "y" || answer == "yes"
}
