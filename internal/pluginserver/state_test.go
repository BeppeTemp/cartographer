package pluginserver

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"github.com/BeppeTemp/cartographer/internal/plugin/starcore"
)

func stateCall(t *testing.T, plugin, kb, body string) (string, error) {
	t.Helper()
	src := "def go(a):\n    " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    ") + "\ntool(\"go\", go, \"go\")\n"
	prog, err := LoadScript(scriptFiles(src))
	if err != nil {
		t.Fatal(err)
	}
	return prog.RunTool(context.Background(), Request{Tool: "go", Plugin: plugin, KBName: kb, Params: []byte(`{}`), Permissions: &core.Permissions{}})
}

func moveStateClock(t *testing.T) *time.Time {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	stateNow = func() time.Time { return now }
	t.Cleanup(func() { stateNow = time.Now })
	return &now
}

// A value set in one call is read by the next call of the same plugin on the
// same KB, as a fresh copy; another KB or another plugin sees nothing; it
// expires with its TTL.
func TestStatePersistsPerPluginAndKBUntilItExpires(t *testing.T) {
	now := moveStateClock(t)
	if _, err := stateCall(t, "forum", "kb-a", `state.set("presence/a", {"at": 1, "who": ["x"]}, ttl_seconds=60)
return "ok"`); err != nil {
		t.Fatal(err)
	}
	out, err := stateCall(t, "forum", "kb-a", `v = state.get("presence/a")
v["who"].append("y")
return json.encode([state.get("presence/a"), state.keys("presence/"), state.get("missing", "d")])`)
	if err != nil || out != `[{"at":1,"who":["x"]},["presence/a"],"d"]` {
		t.Fatalf("read back: %q %v", out, err)
	}
	for _, c := range [][2]string{{"forum", "kb-b"}, {"other", "kb-a"}} {
		if out, err := stateCall(t, c[0], c[1], `return str(state.get("presence/a"))`); err != nil || out != "None" {
			t.Errorf("%s on %s read another store: %q %v", c[0], c[1], out, err)
		}
	}
	*now = now.Add(61 * time.Second)
	if out, _ := stateCall(t, "forum", "kb-a", `return json.encode([state.get("presence/a"), state.keys()])`); out != `[null,[]]` {
		t.Errorf("after the TTL: %q", out)
	}
	if out, _ := stateCall(t, "forum", "kb-a", `state.set("k", 1)
return json.encode([state.delete("k"), state.delete("k")])`); out != `[true,false]` {
		t.Errorf("delete: %q", out)
	}
}

// Refusals: a bad key or TTL, a value that is not JSON or is too big, a full
// store, the state module while the script loads, and a call with no KB.
func TestStateRefusals(t *testing.T) {
	moveStateClock(t)
	for _, body := range []string{
		`state.set("", 1)`,
		`state.set("` + strings.Repeat("k", starcore.StateMaxKey+1) + `", 1)`,
		`state.set("k", 1, ttl_seconds=0)`,
		`state.set("k", 1, ttl_seconds=86401)`,
		`state.set("k", lambda x: x)`,
		`state.set("k", "` + strings.Repeat("v", starcore.StateMaxValue) + `")`,
	} {
		if _, err := stateCall(t, "refuse", "kb-a", body+"\nreturn \"stored\""); err == nil {
			t.Errorf("%.60s: accepted", body)
		}
	}
	if _, err := stateCall(t, "full", "kb-a", `for i in range(`+strconv.Itoa(stateMaxKeys)+`):
    state.set("k%d" % i, i)
return "ok"`); err != nil {
		t.Fatal(err)
	}
	if _, err := stateCall(t, "full", "kb-a", `state.set("one-more", 1)
return "ok"`); err == nil {
		t.Error("a full store took one more key")
	}
	if _, err := LoadScript(scriptFiles("state.set(\"k\", 1)\n")); err == nil {
		t.Error("state ran while server.star loaded")
	}
	if _, err := stateCall(t, "nokb", "", `state.get("k")
return "ok"`); err == nil || !strings.Contains(err.Error(), "no state store") {
		t.Errorf("a call with no KB: %v", err)
	}
	// A script with its own global named state still loads and reads its own.
	prog, err := LoadScript(scriptFiles("state = \"mine\"\ndef go(a):\n    return state\ntool(\"go\", go, \"go\")\n"))
	if err != nil {
		t.Fatalf("a script whose global is named state: %v", err)
	}
	if out, err := prog.RunTool(context.Background(), Request{Tool: "go", Plugin: "shadow", KBName: "kb-a", Params: []byte(`{}`)}); err != nil || out != "mine" {
		t.Errorf("the script's own state: %q %v", out, err)
	}
}

// A refused set keeps the value it would have replaced, an overwrite at the cap
// succeeds, expiry frees bytes, and stores are safe under concurrent calls.
func TestStateStoreAccounting(t *testing.T) {
	now := moveStateClock(t)
	s := &stateStore{m: map[string]stateEntry{}}
	big := strings.Repeat("v", stateMaxBytes/2)
	if err := s.Set("a", big, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", big[:len(big)-8], time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", big, time.Hour); err == nil {
		t.Fatal("an overwrite past the byte cap was accepted")
	}
	if v, ok := s.Get("b"); !ok || len(v) != len(big)-8 {
		t.Fatalf("a refused overwrite lost the old value: %d %v", len(v), ok)
	}
	if err := s.Set("b", "small", time.Hour); err != nil {
		t.Fatalf("an overwrite that shrinks: %v", err)
	}
	*now = now.Add(2 * time.Minute) // a expires
	if err := s.Set("c", big, time.Hour); err != nil {
		t.Fatalf("expiry did not free bytes: %v", err)
	}
	if want := len("b") + len("small") + len("c") + len(big); s.bytes != want {
		t.Fatalf("bytes = %d, want %d", s.bytes, want)
	}
	stateNow = time.Now
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := storeFor("race", "kb-a")
			for j := 0; j < 50; j++ {
				k := "k" + strconv.Itoa(j%8)
				_ = st.Set(k, "v", time.Minute)
				st.Get(k)
				st.Keys("k")
				st.Delete(k)
			}
		}()
	}
	wg.Wait()
}

// Every store of the process together holds at most stateMaxTotal bytes; a set
// past it frees what expired anywhere before refusing. A periodic sweep drops
// the expired values of an idle store, and a store holds exactly stateMaxKeys.
func TestStateProcessCapAndSweep(t *testing.T) {
	now := moveStateClock(t)
	stateLastSweep.Store(0)
	old := stateMaxTotal
	stateMaxTotal = stateTotal.Load() + 1000
	t.Cleanup(func() { stateMaxTotal = old })
	a, b := storeFor("cap-a", "kb-a"), storeFor("cap-b", "kb-a")
	if err := a.Set("k", strings.Repeat("a", 600), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := b.Set("k", strings.Repeat("b", 600), time.Hour); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("past the process cap: %v", err)
	}
	*now = now.Add(2 * time.Minute) // a's value expires, nobody touches a
	if err := b.Set("k", strings.Repeat("b", 600), time.Hour); err != nil {
		t.Fatalf("an expired value elsewhere did not make room: %v", err)
	}
	a.mu.Lock()
	idle := a.bytes
	a.mu.Unlock()
	if idle != 0 {
		t.Fatalf("the idle store still counts %d bytes", idle)
	}
	t.Cleanup(func() {
		for _, s := range []*stateStore{a, b} {
			s.mu.Lock()
			for k := range s.m {
				s.drop(k)
			}
			s.mu.Unlock()
		}
		stateLastSweep.Store(0)
	})
	stateMaxTotal = old
	// An overwrite that shrinks or keeps the size moves the process total by
	// exactly the change.
	before := stateTotal.Load()
	if err := b.Set("k", "small", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := b.Set("k", "small", time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, want := stateTotal.Load()-before, int64(len("small")-600); got != want {
		t.Fatalf("total moved by %d, want %d", got, want)
	}
	c := &stateStore{m: map[string]stateEntry{}}
	for i := 0; i < stateMaxKeys; i++ {
		if err := c.Set(strconv.Itoa(i), "v", time.Hour); err != nil {
			t.Fatalf("key %d: %v", i, err)
		}
	}
	if err := c.Set("one-more", "v", time.Hour); err == nil {
		t.Fatalf("store holds more than %d keys", stateMaxKeys)
	}
	c.mu.Lock()
	for k := range c.m {
		c.drop(k)
	}
	c.mu.Unlock()
}

// Well below every cap, a set of one store frees the expired values of
// another at most once per stateSweepEvery; sets of several stores together
// never pass the process cap.
func TestStatePeriodicSweepAndConcurrentCap(t *testing.T) {
	now := moveStateClock(t)
	stateLastSweep.Store(0)
	old := stateMaxTotal
	idle, busy := storeFor("sweep-idle", "kb-a"), storeFor("sweep-busy", "kb-a")
	stores := []*stateStore{idle, busy}
	t.Cleanup(func() {
		stateMaxTotal = old
		for _, s := range stores {
			s.mu.Lock()
			for k := range s.m {
				s.drop(k)
			}
			s.mu.Unlock()
		}
		stateLastSweep.Store(0)
	})
	held := func(s *stateStore) int { s.mu.Lock(); defer s.mu.Unlock(); return s.bytes }
	if err := idle.Set("k", "v", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second) // expired, but the last sweep is recent
	_ = busy.Set("k", "v", time.Hour)
	if held(idle) == 0 {
		t.Error("swept again within stateSweepEvery")
	}
	*now = now.Add(stateSweepEvery)
	_ = busy.Set("k", "v", time.Hour)
	if held(idle) != 0 {
		t.Error("the periodic sweep left an expired value")
	}

	base := stateTotal.Load()
	stateMaxTotal = base + 1000
	var wg sync.WaitGroup
	for i := range 32 {
		s := storeFor("cap-race-"+strconv.Itoa(i), "kb-a")
		stores = append(stores, s)
		wg.Go(func() { _ = s.Set("k", strings.Repeat("x", 299), time.Hour) })
	}
	wg.Wait()
	sum := 0
	for _, s := range stores[2:] {
		sum += held(s)
	}
	if got := stateTotal.Load() - base; got > 1000 || int64(sum) != got || sum == 0 {
		t.Errorf("the stores hold %d bytes, the total says %d, the cap is 1000", sum, got)
	}
}
