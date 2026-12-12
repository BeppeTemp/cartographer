package auth

// The table of the failed-authentication brake (auth.rate_limit): it counts the
// distinct refused bearers of each peer address and locks an address past the
// threshold. It decides nothing about HTTP; the middleware asks it.
//
// Memory is bounded twice: by rateLimitMaxKeys addresses and by
// rateLimitMaxDigests remembered digests over the whole table (a raised
// threshold lets one entry hold more), the least recently seen entry going
// first. A full table evicts, it never refuses to track a new address and
// never fails closed. The mutex is never held across a log write or a callback.

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"log"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	// rateLimitMaxKeys is the most addresses the table tracks.
	rateLimitMaxKeys = 10000
	// rateLimitMaxDigests is the most refused-bearer digests the table keeps
	// in all: about 10 MB, and the default threshold on a full table (20 per
	// key) stays under it.
	rateLimitMaxDigests = 1 << 18
	// rateLimitMaxTokenIDs is how many distinct token ids a lockout names.
	rateLimitMaxTokenIDs = 5
)

// LockoutEvent is what the brake reports once per transition of a key to
// locked. It carries a masked address and token ids, never a bearer value or a
// digest.
type LockoutEvent struct {
	// Peer is the masked address: IPv4 as is, IPv6 reduced to its /64.
	Peer string
	// Failures is how many distinct refused bearers the key had.
	Failures int
	// TokenIDs are the ids of the entries refused bearers matched (an expired
	// token), at most rateLimitMaxTokenIDs.
	TokenIDs []string
	// Until is when the lock ends.
	Until time.Time
}

// limiterEntry is one key's failures in its window.
type limiterEntry struct {
	key    string
	peer   string
	start  time.Time // the window opens with the first failure
	locked bool
	seen   map[uint64]struct{} // HMAC digests of the distinct refused bearers; dropped once locked
	ids    []string
}

type limiter struct {
	mu      sync.Mutex
	clock   func() time.Time
	cfg     func() RateLimit
	hmacKey [32]byte // per process, memory only: a digest means nothing without it

	byKey   map[string]*list.Element // of *limiterEntry
	order   *list.List               // most recently seen first
	digests int

	lastSweep time.Time
	lastEvict time.Time
}

func newLimiter(clock func() time.Time, cfg func() RateLimit) *limiter {
	l := &limiter{clock: clock, cfg: cfg, byKey: map[string]*list.Element{}, order: list.New()}
	if _, err := rand.Read(l.hmacKey[:]); err != nil {
		// No entropy: the digests stay unkeyed-by-chance but still never leave
		// the process; the brake keeps working.
		log.Printf("auth: rate limit: no random key for the digests: %v", err)
	}
	return l
}

// peerKey keys a TCP peer address ("host:port" as http.Request.RemoteAddr has
// it). IPv4-in-IPv6 is unmapped, a zone is dropped and IPv6 is masked to its
// /64, so a host rotating addresses inside its prefix is one key. ok is false
// when the address does not parse (a unix socket): such a peer is not keyed.
func peerKey(remoteAddr string) (key string, addr netip.Addr, ok bool) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return "", netip.Addr{}, false
	}
	a = a.WithZone("").Unmap()
	masked := a
	if a.Is6() {
		masked = netip.PrefixFrom(a, 64).Masked().Addr()
	}
	return "ip:" + masked.String(), a, true
}

func (l *limiter) digest(bearer string) uint64 {
	m := hmac.New(sha256.New, l.hmacKey[:])
	m.Write([]byte(bearer))
	return binary.BigEndian.Uint64(m.Sum(nil)[:8])
}

func effective(rl RateLimit) RateLimit {
	if rl.Failures < 1 {
		rl.Failures = DefaultRateLimitFailures
	}
	if rl.Window <= 0 {
		rl.Window = DefaultRateLimitWindow
	}
	return rl
}

// live returns the key's entry when its window is still open, removing it when
// the window has ended. A clock that stepped back before the window's start
// restarts a count, and re-anchors a lock so that it never outlasts Window from
// now, nor ends early.
func (l *limiter) live(key string, now time.Time, window time.Duration) *limiterEntry {
	el := l.byKey[key]
	if el == nil {
		return nil
	}
	e := el.Value.(*limiterEntry)
	switch {
	case now.Before(e.start):
		if !e.locked {
			l.remove(el)
			return nil
		}
		e.start = now
	case !now.Before(e.start.Add(window)):
		l.remove(el)
		return nil
	}
	return e
}

func (l *limiter) remove(el *list.Element) {
	e := el.Value.(*limiterEntry)
	l.order.Remove(el)
	delete(l.byKey, e.key)
	l.digests -= len(e.seen)
}

// locked reports whether the key is locked and for how long (rounded up to a
// whole second, at least one), marking it most recently seen.
func (l *limiter) locked(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cfg := effective(l.cfg())
	if cfg.Off {
		return 0, false
	}
	now := l.clock()
	e := l.live(key, now, cfg.Window)
	if e == nil {
		return 0, false
	}
	l.order.MoveToFront(l.byKey[key])
	if !e.locked {
		return 0, false
	}
	rem := e.start.Add(cfg.Window).Sub(now)
	rem = (rem + time.Second - 1) / time.Second * time.Second
	if rem < time.Second {
		rem = time.Second
	}
	return rem, true
}

// fail counts a refused bearer against the key. The same bearer twice is one
// failure. justLocked is true for exactly the call that made the key reach
// the threshold; the event is then filled.
func (l *limiter) fail(key, bearer, tokenID string) (ev LockoutEvent, justLocked bool) {
	d := l.digest(bearer)
	evictLog := false
	l.mu.Lock()
	cfg := effective(l.cfg())
	if cfg.Off {
		l.mu.Unlock()
		return LockoutEvent{}, false
	}
	now := l.clock()
	e := l.live(key, now, cfg.Window)
	if e == nil {
		e = &limiterEntry{key: key, peer: key[len("ip:"):], start: now, seen: map[uint64]struct{}{}}
		l.byKey[key] = l.order.PushFront(e)
		evictLog = l.shrink(now, cfg.Window, key)
	} else {
		l.order.MoveToFront(l.byKey[key])
	}
	if e.locked {
		l.mu.Unlock()
		return LockoutEvent{}, false
	}
	if _, dup := e.seen[d]; !dup {
		e.seen[d] = struct{}{}
		l.digests++
		if tokenID != "" && len(e.ids) < rateLimitMaxTokenIDs && !containsString(e.ids, tokenID) {
			e.ids = append(e.ids, tokenID)
		}
		if len(e.seen) >= cfg.Failures {
			ev = LockoutEvent{Peer: e.peer, Failures: len(e.seen), TokenIDs: append([]string(nil), e.ids...), Until: e.start.Add(cfg.Window)}
			justLocked = true
			e.locked = true
			l.digests -= len(e.seen)
			e.seen = nil
		}
		if l.shrink(now, cfg.Window, key) {
			evictLog = true
		}
	}
	l.mu.Unlock()
	if evictLog {
		log.Printf("auth: rate limit: table full, evicting the least recently seen addresses")
	}
	return ev, justLocked
}

// shrink brings the table back under its bounds: expired entries first (a sweep
// at most once a second), then the least recently seen, never keep (the key
// just touched). It reports whether a log line is due: when eviction starts,
// and again only after it stopped for a window.
func (l *limiter) shrink(now time.Time, window time.Duration, keep string) (logEvict bool) {
	if len(l.byKey) <= rateLimitMaxKeys && l.digests <= rateLimitMaxDigests {
		return false
	}
	if now.Sub(l.lastSweep) >= time.Second || now.Before(l.lastSweep) {
		l.lastSweep = now
		for el := l.order.Back(); el != nil; {
			prev := el.Prev()
			e := el.Value.(*limiterEntry)
			if e.key != keep && (!now.Before(e.start.Add(window)) || (now.Before(e.start) && !e.locked)) {
				l.remove(el)
			}
			el = prev
		}
	}
	evicted := false
	for len(l.byKey) > rateLimitMaxKeys || l.digests > rateLimitMaxDigests {
		el := l.order.Back()
		if el == nil || el.Value.(*limiterEntry).key == keep {
			break
		}
		l.remove(el)
		evicted = true
	}
	if !evicted {
		return false
	}
	due := now.Sub(l.lastEvict) > window || now.Before(l.lastEvict)
	l.lastEvict = now
	return due
}

// reset drops every entry (the brake turned off).
func (l *limiter) reset() {
	l.mu.Lock()
	l.byKey = map[string]*list.Element{}
	l.order.Init()
	l.digests = 0
	l.mu.Unlock()
}

func (l *limiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byKey)
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// OnLockout sets the function called once per transition of an address to
// locked, outside the limiter's mutex. It is stored on the store, like the
// configuration, so a token swap keeps it.
func (ts *TokenStore) OnLockout(fn func(LockoutEvent)) *TokenStore {
	ts.onLockout.Store(&fn)
	return ts
}

// peerLocked reports whether the TCP peer is keyed (not loopback, shared or a
// trusted proxy), and locked, and for how long.
func (ts *TokenStore) peerLocked(remoteAddr string) (time.Duration, bool) {
	key, addr, ok := peerKey(remoteAddr)
	if !ok || ts.RateLimitConfig().exempt(addr, ts.snap.Load().proxy) {
		return 0, false
	}
	return ts.limit.locked(key)
}

// noteRefused counts a refused bearer against its peer, when the peer is keyed.
// tokenID is the id of the entry the bearer matched (an expired token), else
// empty. It reports the lockout this call caused, after the callback ran.
func (ts *TokenStore) noteRefused(remoteAddr, bearer, tokenID string) (LockoutEvent, bool) {
	key, addr, ok := peerKey(remoteAddr)
	if !ok || ts.RateLimitConfig().exempt(addr, ts.snap.Load().proxy) {
		return LockoutEvent{}, false
	}
	ev, locked := ts.limit.fail(key, bearer, tokenID)
	if locked {
		if fn := ts.onLockout.Load(); fn != nil && *fn != nil {
			(*fn)(ev)
		}
	}
	return ev, locked
}
