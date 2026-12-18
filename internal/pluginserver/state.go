package pluginserver

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

// The state module's stores (D2893): one per plugin and KB, in
// this process's memory, so a plugin pinned on two KBs never reads one KB's
// state from the other, and a restart empties them all.
const (
	stateMaxKeys  = 1024
	stateMaxBytes = 4 << 20 // per store, keys and values together
)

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
		delete(s.m, key)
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
	s.mu.Lock()
	defer s.mu.Unlock()
	now := stateNow()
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
	s.drop(key)
	s.m[key] = stateEntry{value: value, expires: now.Add(ttl)}
	s.bytes += len(key) + len(value)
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
