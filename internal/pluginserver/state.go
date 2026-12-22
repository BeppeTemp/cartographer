package pluginserver

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// The state module's stores (D2893): one per plugin and KB, in
// this process's memory, so a plugin pinned on two KBs never reads one KB's
// state from the other, and a restart empties them all. A store is keyed on
// the plugin's name, not its digest: a new version of the plugin keeps it.
const (
	stateMaxKeys  = 1024
	stateMaxBytes = 4 << 20 // per store, keys and values together
	// stateSweepEvery is how often a set drops the expired entries of every
	// store, so an idle store does not keep its dead values counted.
	stateSweepEvery = time.Minute
)

// stateMaxTotal bounds every store of the process together, whatever the
// number of plugins and KBs; a test lowers it.
var stateMaxTotal int64 = 64 << 20

// stateTotal is the bytes held by every store; stateLastSweep the unix nano
// time of the last sweep of all stores.
var stateTotal, stateLastSweep atomic.Int64

// stateNow is the clock of the stores; a test moves it.
var stateNow = time.Now

type stateEntry struct {
	value   string
	expires time.Time
}

type stateStore struct {
	mu    sync.Mutex
	m     map[string]stateEntry
	bytes int
}

var stores = struct {
	mu sync.Mutex
	m  map[string]*stateStore
}{m: map[string]*stateStore{}}

// storeFor returns the store of a plugin on a KB, nil without a KB.
func storeFor(plugin, kb string) *stateStore {
	if kb == "" {
		return nil
	}
	stores.mu.Lock()
	defer stores.mu.Unlock()
	id := plugin + "\x00" + kb
	s := stores.m[id]
	if s == nil {
		s = &stateStore{m: map[string]stateEntry{}}
		stores.m[id] = s
	}
	return s
}

// live drops key when it has expired; the caller holds mu.
func (s *stateStore) live(key string, now time.Time) (stateEntry, bool) {
	e, ok := s.m[key]
	if ok && !now.Before(e.expires) {
		s.drop(key)
		return stateEntry{}, false
	}
	return e, ok
}

func (s *stateStore) drop(key string) {
	if e, ok := s.m[key]; ok {
		s.bytes -= len(key) + len(e.value)
		stateTotal.Add(-int64(len(key) + len(e.value)))
		delete(s.m, key)
	}
}

// sweepAll drops the expired entries of every store, at most once per
// stateSweepEvery (or always when force). It holds one lock at a time: the
// list of stores, then each store in turn.
func sweepAll(now time.Time, force bool) {
	last := stateLastSweep.Load()
	if !force && now.UnixNano()-last < int64(stateSweepEvery) {
		return
	}
	if !stateLastSweep.CompareAndSwap(last, now.UnixNano()) && !force {
		return // another set is sweeping
	}
	stores.mu.Lock()
	all := make([]*stateStore, 0, len(stores.m))
	for _, s := range stores.m {
		all = append(all, s)
	}
	stores.mu.Unlock()
	for _, s := range all {
		s.mu.Lock()
		s.sweep(now)
		s.mu.Unlock()
	}
}

func (s *stateStore) sweep(now time.Time) {
	for k := range s.m {
		s.live(k, now)
	}
}

func (s *stateStore) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.live(key, stateNow())
	return e.value, ok
}

func (s *stateStore) Set(key, value string, ttl time.Duration) error {
	now := stateNow()
	sweepAll(now, false)
	if err := s.set(key, value, ttl, now); err != errStateTotal {
		return err
	}
	// The process is full: free what has expired anywhere, then try again.
	sweepAll(now, true)
	return s.set(key, value, ttl, now)
}

var errStateTotal = fmt.Errorf("the plugins' state of this server is full: try again when values expire")

func (s *stateStore) set(key, value string, ttl time.Duration, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The limits are checked on the net change, so a refused overwrite keeps
	// the value it would have replaced.
	fits := func() (keys, bytes int) {
		keys, bytes = len(s.m), s.bytes+len(key)+len(value)
		if old, ok := s.m[key]; ok {
			keys, bytes = keys-1, bytes-len(key)-len(old.value)
		}
		return keys, bytes
	}
	if k, b := fits(); k >= stateMaxKeys || b > stateMaxBytes {
		s.sweep(now)
	}
	k, b := fits()
	if k >= stateMaxKeys {
		return fmt.Errorf("the plugin's state on this KB holds %d keys, the most it may", stateMaxKeys)
	}
	if b > stateMaxBytes {
		return fmt.Errorf("the plugin's state on this KB would pass %d MiB", stateMaxBytes>>20)
	}
	add := int64(len(key) + len(value))
	if old, ok := s.m[key]; ok {
		add -= int64(len(key) + len(old.value))
	}
	if add > 0 {
		// Reserve the growth to check the cap atomically, then hand it back:
		// drop and the store below account for the change themselves.
		over := stateTotal.Add(add) > stateMaxTotal
		stateTotal.Add(-add)
		if over {
			return errStateTotal
		}
	}
	s.drop(key)
	s.m[key] = stateEntry{value: value, expires: now.Add(ttl)}
	s.bytes += len(key) + len(value)
	stateTotal.Add(int64(len(key) + len(value)))
	return nil
}

func (s *stateStore) Delete(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.live(key, stateNow()); !ok {
		return false
	}
	s.drop(key)
	return true
}

func (s *stateStore) Keys(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep(stateNow())
	out := []string{}
	for k := range s.m {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

var _ starcore.StateStore = (*stateStore)(nil)
