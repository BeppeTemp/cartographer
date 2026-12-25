package mcpserver

import (
	"context"
	"slices"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// chainFor is the one function every surface calls for the ancestors of a KB as
// one caller sees them (`full` entries, and `projected` ones the caller
// receives by projection). Readable is kbRosterVisible, as in relationViewFor:
// an unreadable KB that does not project answers exactly like an absent one. A
// KB read only in part is a leaf (its settings.yaml is not read) and is never
// received as projected for being readable: only its descent projects it, as
// for an unreadable one. An error is returned, never an empty chain.
func chainFor(ctx context.Context, k *kb.KB) (kb.Chain, error) {
	if !WholeVisible(ctx, k, false) {
		// k's own settings.yaml is a whole-KB file: a partial reader of k has
		// no ancestors.
		return kb.Chain{Self: k.MountName(), Ancestors: []kb.ChainEntry{}}, nil
	}
	chain, err := kb.AncestorChain(kb.ChainEnv{
		Mounts:   mountsSeenBy(ctx, k),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
		Whole:    wholeIn(ctx, k),
	}, k)
	if err != nil {
		return chain, err
	}
	return isolatedChain(ctx, chain), nil
}

// isolatedChain drops from chain the entries outside an isolated session's set,
// projected ones included (AncestorChain adds a projecting ancestor whether or
// not the caller reads it, and a projected entry would name its KB). Every
// caller of chainFor, sync_pull and sync_check's revision among them, is
// covered here. A request that is not isolated gets chain as it is.
func isolatedChain(ctx context.Context, chain kb.Chain) kb.Chain {
	if !isIsolated(ctx) {
		return chain
	}
	out := kb.Chain{Self: chain.Self, Ancestors: make([]kb.ChainEntry, 0, len(chain.Ancestors))}
	for _, e := range chain.Ancestors {
		if isolatedOutside(ctx, e.Name) {
			continue
		}
		e.Parents = slices.DeleteFunc(slices.Clone(e.Parents), func(n string) bool { return isolatedOutside(ctx, n) })
		out.Ancestors = append(out.Ancestors, e)
	}
	return out
}

// adminChainFor is the chain with no caller: every KB is readable. It is for
// lint and stamps, never for a caller's answer.
func adminChainFor(k *kb.KB) (kb.Chain, error) {
	return kb.AncestorChain(kb.ChainEnv{Mounts: k.Mounts()}, k)
}
