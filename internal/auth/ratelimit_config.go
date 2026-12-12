package auth

// The configuration of the failed-authentication brake (auth.rate_limit). This
// file only holds and judges it: what counts as a failure and the table that
// remembers them are the limiter's.

import (
	"net/netip"
	"time"
)

// Defaults of the brake: 20 distinct refused bearers from one address within 5
// minutes lock that address for the rest of the window.
const (
	DefaultRateLimitFailures = 20
	DefaultRateLimitWindow   = 5 * time.Minute
)

// RateLimit is the brake's configuration, compiled from auth.rate_limit.
type RateLimit struct {
	// Off turns the brake off.
	Off bool
	// Failures is how many distinct refused bearers lock a key.
	Failures int
	// Window is how long the failures of a key are remembered, and how long a
	// lock lasts at most.
	Window time.Duration
	// Shared are the addresses of peers many users sit behind (a reverse proxy,
	// an ingress): such a peer is never keyed by its address.
	Shared []netip.Prefix
}

// DefaultRateLimit is the configuration of a store nobody configured.
func DefaultRateLimit() RateLimit {
	return RateLimit{Failures: DefaultRateLimitFailures, Window: DefaultRateLimitWindow}
}

// SetRateLimit sets the brake's configuration; it is stored on the store, never
// in the token snapshot, so a token swap never resets it.
func (ts *TokenStore) SetRateLimit(rl RateLimit) *TokenStore {
	rl.Shared = append([]netip.Prefix(nil), rl.Shared...)
	ts.rateLimit.Store(&rl)
	if rl.Off && ts.limit != nil {
		// Off forgets every count and lock: turning it back on starts empty.
		// A new threshold or window needs no work, the table reads them per call.
		ts.limit.reset()
	}
	return ts
}

// RateLimitConfig is the configuration in force.
func (ts *TokenStore) RateLimitConfig() RateLimit {
	if rl := ts.rateLimit.Load(); rl != nil {
		return *rl
	}
	return DefaultRateLimit()
}

// exempt reports whether a peer is never counted and never locked: loopback,
// a shared address, and a peer the trusted-proxy identity trusts (proxy may be
// nil). addr is the peer's address as the TCP connection gave it; an IPv4
// address in its IPv6 form and a zone are normalised here.
func (rl RateLimit) exempt(addr netip.Addr, proxy *ProxyConfig) bool {
	addr = addr.WithZone("").Unmap()
	if addr.IsLoopback() {
		return true
	}
	for _, p := range rl.Shared {
		if p.Contains(addr) {
			return true
		}
	}
	if proxy != nil {
		for _, p := range proxy.Trusted {
			if p.Contains(addr) {
				return true
			}
		}
	}
	return false
}
