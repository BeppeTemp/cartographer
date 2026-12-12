---
topic: transport-auth
---

# D2786 — Failed authentications are braked per peer address, in memory, by distinct refused bearers

**Decision.** `TokenStore.Middleware`, the one choke point, counts the distinct bearers it refused (unknown or expired) per TCP peer address and, past `auth.rate_limit.failures` within `window`, answers `429` with `Retry-After` to that address until the window ends. The key is the peer address from `r.RemoteAddr` (IPv6 reduced to its /64, IPv4-in-IPv6 unmapped), never a header. Loopback, `shared_addresses` and `auth.proxy_identity.trusted_addresses` peers are never keyed. The lock is checked before the token is looked at. State lives on the `TokenStore`, in memory, bounded, and survives every reload.

**Why.** Nothing slowed a guesser, and a plain failure count would lock the honest: the tray polls `/health` with its bearer every 5 seconds, a rotated token leaves clients retrying the old value, and every `client` token expires. Counting distinct values keeps a stale token at one failure and a guesser exact. A lock checked after the lookup lets the next guess succeed, so it is checked before; the price is that a valid token from a locked address is refused, which the docs say and `shared_addresses` answers for a proxy or an ingress. The brake is on by default because an opt-in one protects nobody.

**Alternatives rejected.**
- Counting every refusal: a stale token or a proxy fault locks honest clients.
- A key on the token id, or on the first bytes of a bearer: an expired token can never authenticate, so locking its id stops no guess, and a 429 on it tells a former holder the value was once valid.
- Reading `X-Forwarded-For`: a header is the client's to set; the one place that believes a header is the trusted-proxy identity, with its own list.
- Failing closed when the table is full, or leaving a new address untracked: either lets a flood switch the brake off or lock everyone. The least recently seen entry is evicted instead.
- Keeping the state in `tokenSnapshot`: every changed reload, token-file rotation included, would reset it.
- Storing the bearers, or an unkeyed digest: only a 64-bit HMAC under a per-process random key is kept, in memory.

**Consequences.** A new key and a new default-on behaviour: the `0.33:` upgrade bullet carries it (D2601), and `auth.rate_limit: off` or `shared_addresses` is the way back. Behind a reverse proxy or an ingress that is not listed, 20 distinct refused bearers lock every user of the address. The counters are per replica and reset on restart. `/health` never answers 429, but a refused bearer on it counts, otherwise it would be a free token oracle. `lookupRaw` returns the expired entry for the lockout's token id; `lookupEntry` keeps zeroing it, so `Validate`, `PrincipalOf` and `recheck` never return an id for a refused token. The table's bounds (10 000 addresses, a fixed budget of digests) are constants of `internal/auth/ratelimit.go`.

**Last use of a token is derived from the audit log, on demand.** The log already names the principal and `via` of every request, so the last use of each token is the latest timestamp over its entries, folded per retained segment and cached by the segment's name, size and modification time: one source of truth, exact across restarts and the 10-second token-file swap, and nothing written on the request path, where a per-token write would cost every request and a separate in-memory table would be wrong after a restart. The price is that "never used" is only as old as the retained segments, which is why every answer carries `since`. A deleted segment contributes nothing, a torn final line is skipped, and the cache lives on the `Log` (the offline reader has none).
