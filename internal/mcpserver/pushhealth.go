package mcpserver

import (
	"context"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

// KBPush is the per-KB push state /health carries for humans' surfaces
// (`cartographer status`, `doctor`, the tray): present only while the push has
// failed or commits stay unpushed past kb.PushLagThreshold. Remedy is one of
// the fixed sentences of kb.Remedy, never git's own output.
type KBPush struct {
	State           string `json:"push_state"`
	UnpushedCommits int    `json:"unpushed_commits"`
	Remedy          string `json:"remedy,omitempty"`
}

// pushHealthTTL is the refresh period of the push states: /health is polled by
// the tray and status, and each reading runs git subprocesses, so a background
// refresher reads them (D2595) and /health only reports the
// last value.
const pushHealthTTL = 15 * time.Second

// pushHealthWorkers bounds the git readings the refresher runs at once.
const pushHealthWorkers = 4

type pushHealthEntry struct {
	at  time.Time
	val *KBPush
}

// pushHealthCache holds pushHealthFor per KB name, filled by the refresher.
// The value does not depend on the caller, so the scope check stays outside it.
type pushHealthCache struct {
	mu      sync.Mutex
	ttl     time.Duration // the refresh period; 0 means pushHealthTTL
	entries map[string]pushHealthEntry
	reads   int // readings that reached git, for the cache test
}

// peek returns the last value stored for name, nil when none was filled yet or
// nothing is worth showing. It never runs git.
func (c *pushHealthCache) peek(name string) *KBPush {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[name].val
}

// drop forgets name, a KB that was unmounted.
func (c *pushHealthCache) drop(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, name)
}

// refresh reads k's push state and stores it if mounted still says k is served:
// the refresher works on a list it took before. TRAP: git runs outside the
// lock, or every /health would wait for the slowest KB.
func (c *pushHealthCache) refresh(name string, k *kb.KB, now time.Time, mounted func() bool) (retry bool) {
	val, retry := pushHealthFor(k, now)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if !mounted() {
		return retry
	}
	if c.entries == nil {
		c.entries = map[string]pushHealthEntry{}
	}
	c.entries[name] = pushHealthEntry{at: now, val: val}
	return retry
}

// refreshPushHealth reads the push state of every mounted KB with at most
// pushHealthWorkers readings at once, and returns when all are stored or ctx
// ends.
func (m *MultiKBServer) refreshPushHealth(ctx context.Context) {
	sem := make(chan struct{}, pushHealthWorkers)
	var wg sync.WaitGroup
	for name, srv := range m.set().servers {
		if srv.kbRef == nil {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(name string, k *kb.KB) {
			defer wg.Done()
			defer func() { <-sem }()
			mounted := func() bool {
				srv := m.set().servers[name]
				return srv != nil && srv.kbRef == k
			}
			retry := m.pushHealth.refresh(name, k, time.Now(), mounted)
			// This pass covers every mounted KB, also one nobody reads or
			// writes, so it is what pushes a commit left behind.
			if retry && mounted() {
				k.RetryPush(time.Now())
			}
		}(name, srv.kbRef)
	}
	wg.Wait()
}

// StartPushHealthRefresher fills the push state /health reports, at once and
// then one period after each pass ends, until ctx ends. Call it after the KBs
// are mounted; /health shows no push state before the first pass stores it.
func (m *MultiKBServer) StartPushHealthRefresher(ctx context.Context) {
	if ctx.Err() != nil || !m.addBackground() {
		return
	}
	done := m.startPushHealthRefresher(ctx)
	go func() { <-done; m.background.Done() }()
}

// startPushHealthRefresher is StartPushHealthRefresher returning a channel
// closed when its goroutine has returned, so a test waits on the exit, not on
// time.
func (m *MultiKBServer) startPushHealthRefresher(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	period := m.pushHealth.ttl
	if period == 0 {
		period = pushHealthTTL
	}
	go func() {
		defer close(done)
		for {
			m.refreshPushHealth(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(period):
			}
		}
	}()
	return done
}

// StartPushRetry does for the one KB served over stdio, which has no
// push-health refresher, what that refresher does for a mounted one: it calls
// KB.RetryPush at once and then every period. stop returns when the loop has
// ended, so a shutdown flushes what it scheduled.
func StartPushRetry(k *kb.KB) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			k.RetryPush(time.Now())
			select {
			case <-ctx.Done():
				return
			case <-time.After(pushHealthTTL):
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// pushHealthVisible is the scope rule: sync_status, which reports the same
// data, needs the whole KB (resourceWhole, AllowsWholeKB), so a token narrowed
// to a selector of concepts reads the KB on /health and learns nothing of its
// replication.
func pushHealthVisible(ctx context.Context, name string) bool {
	p := auth.PrincipalFromContext(ctx)
	return p.Policy.Admin || p.Policy.AllowsWholeKB(name, false)
}

// pushHealthFor reports k's push state for /health, nil when nothing is
// worth showing.
func pushHealthFor(k *kb.KB, now time.Time) (val *KBPush, retry bool) {
	if k == nil {
		return nil, false
	}
	lag, ok, retry := k.PushCheck(now)
	if !ok {
		return nil, retry
	}
	return &KBPush{State: lag.State, UnpushedCommits: lag.Unpushed, Remedy: lag.Remedy}, retry
}
