package main

import (
	"fmt"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
)

// adminTokens are the admin tokens the store keeps and honours at now: a
// Policy.Admin token (scopedTokensWithRoles sets it for an entry with no scopes
// and no roles) that is not bound to a plugin, not the proxy's, has a value and
// has not expired. The store drops or refuses the others, so they expose
// nothing.
func adminTokens(scoped []auth.ScopedToken, now time.Time) []auth.ScopedToken {
	var out []auth.ScopedToken
	for _, t := range scoped {
		if !t.Policy.Admin || t.Plugin != "" || t.Proxy || t.Token == "" {
			continue
		}
		if !t.ExpiresAt.IsZero() && !t.ExpiresAt.After(now) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// adminTokenCount is how many usable admin tokens scoped holds at now.
func adminTokenCount(scoped []auth.ScopedToken, now time.Time) int {
	return len(adminTokens(scoped, now))
}

// adminExposureLine is the warning for n usable admin tokens on a listener
// reachable beyond the machine; "" when there is none to say. It carries the
// count and the address the operator wrote, never a token value.
func adminExposureLine(addr string, n int) string {
	if n == 0 || config.IsLoopbackListenAddr(addr) {
		return ""
	}
	return fmt.Sprintf("warning: %d admin token(s) (no scopes or roles) on %s, an address reachable beyond this machine: an admin token writes to every KB and reads its secrets; give each client a token with roles or scopes, and keep the admin token for the operator", n, addr)
}
