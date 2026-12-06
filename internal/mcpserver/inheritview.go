package mcpserver

import (
	"context"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// chainFor is the one function every surface calls for the ancestors of a KB as
// one caller sees them (`full` entries, and `projected` ones the caller
// receives by projection). Readable is kbRosterVisible, as in relationViewFor:
// an unreadable KB that does not project answers exactly like an absent one. An
// error is returned, never an empty chain.
func chainFor(ctx context.Context, k *kb.KB) (kb.Chain, error) {
	return kb.AncestorChain(kb.ChainEnv{
		Mounts:   k.Mounts(),
		Readable: func(n string) bool { return kbRosterVisible(ctx, n) },
	}, k)
}

// adminChainFor is the chain with no caller: every KB is readable. It is for
// lint and stamps, never for a caller's answer.
func adminChainFor(k *kb.KB) (kb.Chain, error) {
	return kb.AncestorChain(kb.ChainEnv{Mounts: k.Mounts()}, k)
}
