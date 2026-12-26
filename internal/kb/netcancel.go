package kb

import (
	"context"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// CancelNetworkBy makes the cancellation of ctx kill the sync's network git of
// k, until the returned func is called. GitEnv is not marked for good: the push
// flush of a shutdown runs after its contexts are cancelled. Callers hold the
// git lock.
func (k *KB) CancelNetworkBy(ctx context.Context) (restore func()) {
	old := k.netCancel.Swap(&ctx)
	return func() { k.netCancel.Store(old) }
}

// gitEnv is GitEnv as the sync's git runs with it.
func (k *KB) gitEnv() []string {
	if ctx := k.netCancel.Load(); ctx != nil {
		return gitx.CancelledBy(*ctx, k.GitEnv)
	}
	return k.GitEnv
}
