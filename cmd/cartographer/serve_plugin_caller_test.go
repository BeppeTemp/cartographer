package main

import (
	"context"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// callerOf reads the call's principal: its id, its kind (human by default)
// and the token behind a proxied person.
func TestCallerOfNamesThePrincipal(t *testing.T) {
	ctx := auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "ana", Via: "proxy-tok"})
	got := callerOf(ctx)
	if got["id"] != "ana" || got["kind"] != "human" || got["via"] != "proxy-tok" || got["client"] != "" {
		t.Fatalf("callerOf = %v", got)
	}
	ctx = auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "bot", Kind: auth.KindClient})
	if got := callerOf(ctx); got["kind"] != "client" {
		t.Fatalf("callerOf = %v", got)
	}
	if got := callerOf(context.Background()); got != nil {
		t.Fatalf("no principal: callerOf = %v, want nil", got)
	}
}
