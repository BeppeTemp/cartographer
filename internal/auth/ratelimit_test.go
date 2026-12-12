package auth

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClockedStore(t *testing.T) (*TokenStore, *fakeClock) {
	t.Helper()
	ts := NewScopedTokenStore([]ScopedToken{{Token: "valid-token", Policy: Policy{Admin: true}}})
	clk := &fakeClock{t: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	ts.now = clk.now
	return ts, clk
}

const testPeer = "192.0.2.10:5555"

func failN(ts *TokenStore, peer string, n int, prefix string) (events int) {
	for i := 0; i < n; i++ {
		if _, locked := ts.noteRefused(peer, fmt.Sprintf("%s-%d", prefix, i), ""); locked {
			events++
		}
	}
	return events
}

// AC-auth-hardening-12: 20 different refused bearers from one address lock it,
// one bearer refused 1000 times never does.
func TestLimiterCountsDistinctBearers(t *testing.T) {
	ts, _ := newClockedStore(t)
	for i := 0; i < 1000; i++ {
		ts.noteRefused(testPeer, "stale-token", "")
	}
	if _, locked := ts.peerLocked(testPeer); locked {
		t.Fatal("one bearer repeated 1000 times locked the address")
	}
	if failN(ts, testPeer, DefaultRateLimitFailures-2, "guess") != 0 {
		t.Fatal("locked before the threshold")
	}
	if _, locked := ts.peerLocked(testPeer); locked {
		t.Fatal("locked at 19 distinct bearers")
	}
	ts.noteRefused(testPeer, "one-more", "") // the 20th distinct
	retry, locked := ts.peerLocked(testPeer)
	if !locked || retry < time.Second {
		t.Fatalf("after 20 distinct bearers: locked=%v retry=%v", locked, retry)
	}
	if _, locked := ts.peerLocked("192.0.2.11:1"); locked {
		t.Fatal("another address locked")
	}
}

// AC-auth-hardening-13: window expiry, a clock stepping back, Retry-After.
func TestLimiterWindowAndClock(t *testing.T) {
	ts, clk := newClockedStore(t)
	failN(ts, testPeer, DefaultRateLimitFailures, "g")
	clk.add(time.Minute + 300*time.Millisecond)
	retry, locked := ts.peerLocked(testPeer)
	if !locked || retry != 4*time.Minute {
		t.Fatalf("retry after 1m0.3s = %v locked=%v, want 4m rounded up", retry, locked)
	}
	clk.add(-30 * time.Minute) // the clock steps back
	retry, locked = ts.peerLocked(testPeer)
	if !locked {
		t.Fatal("a step back unlocked early")
	}
	if retry > DefaultRateLimitWindow {
		t.Fatalf("a step back extended the lock to %v", retry)
	}
	clk.add(DefaultRateLimitWindow - time.Millisecond)
	retry, locked = ts.peerLocked(testPeer)
	if !locked || retry != time.Second {
		t.Fatalf("last millisecond: retry=%v locked=%v, want 1s (never 0)", retry, locked)
	}
	clk.add(time.Second)
	if _, locked := ts.peerLocked(testPeer); locked {
		t.Fatal("still locked after the window")
	}
	// A fresh count starts: 19 distinct do not lock.
	failN(ts, testPeer, DefaultRateLimitFailures-1, "h")
	if _, locked := ts.peerLocked(testPeer); locked {
		t.Fatal("the old count survived the window")
	}
	// A step back with a count and no lock restarts the count.
	clk.add(-time.Hour)
	failN(ts, testPeer, 1, "i")
	if _, locked := ts.peerLocked(testPeer); locked {
		t.Fatal("a stale count locked after a step back")
	}
}

// AC-auth-hardening-16: the v4-in-v6 form and the zone are one key.
func TestPeerKeyNormalisation(t *testing.T) {
	k1, _, ok1 := peerKey("192.0.2.1:80")
	k2, _, ok2 := peerKey("[::ffff:192.0.2.1]:443")
	if !ok1 || !ok2 || k1 != k2 {
		t.Fatalf("v4 and v4-in-v6 keys differ: %q %q", k1, k2)
	}
	a, _, _ := peerKey("[2001:db8:0:1::1]:1")
	b, _, _ := peerKey("[2001:db8:0:1:ffff::9%eth0]:1")
	c, _, _ := peerKey("[2001:db8:0:2::1]:1")
	if a != b || a == c {
		t.Fatalf("/64 keys: %q %q %q", a, b, c)
	}
	if _, _, ok := peerKey("@"); ok {
		t.Fatal("a unix socket peer was keyed")
	}
	if _, _, ok := peerKey(""); ok {
		t.Fatal("an empty peer was keyed")
	}
}

// AC-auth-hardening-14: a swap of the tokens keeps counts and locks.
func TestLimiterSurvivesReplaceAndConfig(t *testing.T) {
	ts, _ := newClockedStore(t)
	failN(ts, testPeer, 10, "a")
	if err := ts.ReplaceAll([]ScopedToken{{Token: "other", Policy: Policy{Admin: true}}}, nil); err != nil {
		t.Fatal(err)
	}
	failN(ts, "192.0.2.77:1", DefaultRateLimitFailures, "z")
	if err := ts.Replace([]ScopedToken{{Token: "other2", Policy: Policy{Admin: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, locked := ts.peerLocked("192.0.2.77:1"); !locked {
		t.Fatal("a swap dropped a lock")
	}
	// The count of 10 survived the swaps: 10 more distinct bearers lock.
	failN(ts, testPeer, 10, "b")
	if _, locked := ts.peerLocked(testPeer); !locked {
		t.Fatal("a swap dropped a count")
	}
	// A lower threshold applies to the existing counts.
	other := "192.0.2.88:1"
	failN(ts, other, 5, "c")
	ts.SetRateLimit(RateLimit{Failures: 6, Window: DefaultRateLimitWindow})
	failN(ts, other, 1, "d")
	if _, locked := ts.peerLocked(other); !locked {
		t.Fatal("a lowered threshold did not apply to the existing count")
	}
	// Off drops everything; back on starts empty.
	ts.SetRateLimit(RateLimit{Off: true})
	if _, locked := ts.peerLocked("192.0.2.77:1"); locked {
		t.Fatal("locked while off")
	}
	if failN(ts, other, 100, "e") != 0 {
		t.Fatal("counted while off")
	}
	ts.SetRateLimit(RateLimit{Failures: 20, Window: DefaultRateLimitWindow})
	if _, locked := ts.peerLocked("192.0.2.77:1"); locked {
		t.Fatal("a lock survived off then on")
	}
	if ts.limit.size() != 0 {
		t.Fatalf("table not empty after off then on: %d", ts.limit.size())
	}
}

// AC-auth-hardening-15: a spray of distinct addresses stays bounded, evicts the
// least recently seen, always tracks the newest key and logs once.
func TestLimiterTableBounded(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	ts, _ := newClockedStore(t)
	// The oldest key is locked and never seen again: it is the first to go.
	failN(ts, "198.51.100.1:1", DefaultRateLimitFailures, "old")
	var last string
	for i := 0; i < 3*rateLimitMaxKeys; i++ {
		last = fmt.Sprintf("10.%d.%d.%d:1", i>>16&255, i>>8&255, i&255)
		ts.noteRefused(last, "b", "")
		if n := ts.limit.size(); n > rateLimitMaxKeys {
			t.Fatalf("table holds %d keys", n)
		}
	}
	key, _, _ := peerKey(last)
	ts.limit.mu.Lock()
	_, newest := ts.limit.byKey[key]
	_, oldest := ts.limit.byKey["ip:198.51.100.1"]
	ts.limit.mu.Unlock()
	if !newest {
		t.Fatal("the newest key is not tracked")
	}
	if oldest {
		t.Fatal("the least recently seen key was kept")
	}
	if n := strings.Count(buf.String(), "table full"); n != 1 {
		t.Fatalf("%d eviction lines, want 1:\n%s", n, buf.String())
	}
}

func TestLimiterDigestBudget(t *testing.T) {
	ts, _ := newClockedStore(t)
	ts.SetRateLimit(RateLimit{Failures: 100000, Window: DefaultRateLimitWindow})
	for k := 0; k < 40; k++ {
		peer := fmt.Sprintf("203.0.113.%d:1", k)
		for i := 0; i < rateLimitMaxDigests/20; i++ {
			ts.noteRefused(peer, fmt.Sprintf("b-%d-%d", k, i), "")
		}
	}
	ts.limit.mu.Lock()
	n := ts.limit.digests
	ts.limit.mu.Unlock()
	if n > rateLimitMaxDigests {
		t.Fatalf("%d digests held, cap %d", n, rateLimitMaxDigests)
	}
}

// AC-auth-hardening-16: twenty concurrent failures give one event.
func TestLimiterConcurrentOneEvent(t *testing.T) {
	ts, _ := newClockedStore(t)
	var events atomic.Int32
	var got LockoutEvent
	var mu sync.Mutex
	ts.OnLockout(func(ev LockoutEvent) {
		events.Add(1)
		mu.Lock()
		got = ev
		mu.Unlock()
	})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ts.noteRefused("[::ffff:192.0.2.1]:9", fmt.Sprintf("c-%d", i), "")
		}(i)
	}
	wg.Wait()
	if events.Load() != 1 {
		t.Fatalf("%d lockout events, want 1", events.Load())
	}
	// More failures during the lock add none.
	failN(ts, "192.0.2.1:9", 50, "more")
	if events.Load() != 1 {
		t.Fatal("a refused request during the lock produced an event")
	}
	mu.Lock()
	defer mu.Unlock()
	if got.Peer != "192.0.2.1" || got.Failures != 20 {
		t.Fatalf("event = %+v", got)
	}
}

func TestLockoutEventNamesTokensNotValues(t *testing.T) {
	ts, clk := newClockedStore(t)
	var ev LockoutEvent
	ts.OnLockout(func(e LockoutEvent) { ev = e })
	for i := 0; i < DefaultRateLimitFailures; i++ {
		id := ""
		if i < 8 {
			id = fmt.Sprintf("tok-%d", i)
		}
		ts.noteRefused(testPeer, fmt.Sprintf("canary-secret-%d", i), id)
	}
	if len(ev.TokenIDs) != rateLimitMaxTokenIDs {
		t.Fatalf("token ids = %v, want %d", ev.TokenIDs, rateLimitMaxTokenIDs)
	}
	if want := clk.now().Add(DefaultRateLimitWindow); !ev.Until.Equal(want) {
		t.Fatalf("until = %v, want %v", ev.Until, want)
	}
	if s := fmt.Sprintf("%+v", ev); strings.Contains(s, "canary") {
		t.Fatalf("a bearer value reached the event: %s", s)
	}
}

func TestLimiterExemptPeersNeverKeyed(t *testing.T) {
	ts, _ := newClockedStore(t)
	shared, err := ParseAddressList("shared_addresses", []string{"192.0.2.0/28"})
	if err != nil {
		t.Fatal(err)
	}
	ts.SetRateLimit(RateLimit{Failures: 20, Window: DefaultRateLimitWindow, Shared: shared})
	for _, peer := range []string{"127.0.0.1:1", "[::1]:1", "192.0.2.3:1"} {
		if failN(ts, peer, 100, "x") != 0 {
			t.Fatalf("%s was locked", peer)
		}
		if _, locked := ts.peerLocked(peer); locked {
			t.Fatalf("%s reads locked", peer)
		}
	}
	if ts.limit.size() != 0 {
		t.Fatal("an exempt peer was tracked")
	}
}
