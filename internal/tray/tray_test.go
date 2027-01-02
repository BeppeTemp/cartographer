package tray

import (
	"bytes"
	"context"
	"errors"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/service"
)

func boolp(b bool) *bool { return &b }

func TestClassify(t *testing.T) {
	installed := service.Status{Installed: true, UIURL: "http://127.0.0.1:39273/ui/"}
	two := []client.HealthKB{{Name: "kb-a"}, {Name: "work-kb"}}
	refused := &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeUnreachable}
	starting := &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeStarting}
	notFound := &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeHTTPFailed, HTTPStatus: http.StatusNotFound}
	unauth := &client.RemoteError{State: client.RemoteUnavailable, Code: client.CodeUnauthorized}

	cases := []struct {
		name   string
		health *client.Health
		err    error
		status service.Status
		want   Snapshot
	}{
		{"healthy", &client.Health{Version: "1.2.3", Ready: boolp(true), KBs: &two}, nil, installed,
			Snapshot{Checked: true, State: StateRunning, Version: "1.2.3", KBCount: 2, KBNames: "kb-a\nwork-kb", UIURL: installed.UIURL, Installed: true}},
		{"older server without kbs", &client.Health{Version: "1.0.0"}, nil, installed,
			Snapshot{Checked: true, State: StateRunning, Version: "1.0.0", KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"ready false", &client.Health{Version: "1", Ready: boolp(false)}, nil, installed,
			Snapshot{Checked: true, State: StateRunning, NotReady: true, Version: "1", KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"ready false, no KB mounted", &client.Health{Version: "1", Ready: boolp(false), KBs: &[]client.HealthKB{}}, nil, installed,
			Snapshot{Checked: true, State: StateRunning, NotReady: true, Version: "1", KBCount: 0, UIURL: installed.UIURL, Installed: true}},
		{"bootstrapping", nil, starting, installed,
			Snapshot{Checked: true, State: StateStarting, KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"connection refused", nil, refused, installed,
			Snapshot{Checked: true, State: StateStopped, KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"404", nil, notFound, installed, Snapshot{Checked: true, State: StateStopped, KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"401 cannot happen, is stopped", nil, unauth, installed,
			Snapshot{Checked: true, State: StateStopped, KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"plain error", nil, errors.New("boom"), installed,
			Snapshot{Checked: true, State: StateStopped, KBCount: -1, UIURL: installed.UIURL, Installed: true}},
		{"not installed and silent", nil, refused, service.Status{},
			Snapshot{Checked: true, State: StateNotInstalled, KBCount: -1}},
		{"answers but not installed: a hand-run server is running", &client.Health{Version: "1", Ready: boolp(true)}, nil, service.Status{},
			Snapshot{Checked: true, State: StateRunning, Version: "1", KBCount: -1}},
		{"latest_version rides along", &client.Health{Version: "1", LatestVersion: "2.0.0", Ready: boolp(true)}, nil, installed,
			Snapshot{Checked: true, State: StateRunning, Version: "1", LatestVersion: "2.0.0", KBCount: -1, UIURL: installed.UIURL, Installed: true}},
	}
	for _, c := range cases {
		if got := Classify(c.health, c.err, c.status); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestStatusLine(t *testing.T) {
	cases := []struct {
		s    Snapshot
		want string
	}{
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: 3}, "Cartographer 0.9.1 — 3 KBs"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: 1}, "Cartographer 0.9.1 — 1 KB"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: -1}, "Cartographer 0.9.1"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: 0, LatestVersion: "1.0.0"}, "Cartographer 0.9.1 — 0 KBs — update available: v1.0.0"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: -1, LatestVersion: "v1.0.0"}, "Cartographer 0.9.1 — update available: v1.0.0"},
		{Snapshot{Checked: true, State: StateStopped, KBCount: -1}, "stopped"},
		{Snapshot{Checked: true, State: StateStarting, KBCount: -1}, "starting…"},
		{Snapshot{Checked: true, State: StateNotInstalled, KBCount: -1}, "not installed"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: 0, NotReady: true}, "Cartographer 0.9.1 · no KB mounted"},
		{Snapshot{Checked: true, State: StateRunning, Version: "0.9.1", KBCount: 2, NotReady: true}, "Cartographer 0.9.1 · 2 KBs · not ready"},
		{Snapshot{}, "checking…"},
		{Snapshot{Checked: true, State: StateRunning, Version: "1", Restarting: true}, "restarting…"},
	}
	for _, c := range cases {
		if got := StatusLine(c.s); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.s, got, c.want)
		}
	}
}

// fakeEnv drives Run by hand: the test sends ticks and reads emitted snapshots.
type fakeEnv struct {
	mu     sync.Mutex
	status service.Status
	sErr   error
	health *client.Health
	pErr   error
	probed []string
	ticks  chan time.Time
}

func (f *fakeEnv) deps() Deps {
	return Deps{
		Status: func() (service.Status, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.status, f.sErr
		},
		Probe: func(addr string) (*client.Health, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.probed = append(f.probed, addr)
			return f.health, f.pErr
		},
		NewTicker: func(time.Duration) (<-chan time.Time, func()) { return f.ticks, func() {} },
		LogPath:   "/logs/server.log",
	}
}

func (f *fakeEnv) set(fn func()) { f.mu.Lock(); fn(); f.mu.Unlock() }

func TestRunEmitsOnChangeOnly(t *testing.T) {
	f := &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "127.0.0.1:1111"},
		health: &client.Health{Version: "1", Ready: boolp(true)},
		ticks:  make(chan time.Time),
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, f.deps(), 0, func(s Snapshot) { out <- s }); close(done) }()

	first := <-out
	if first.State != StateRunning || first.LogPath != "/logs/server.log" {
		t.Fatalf("first snapshot %+v", first)
	}
	f.ticks <- time.Now() // unchanged: nothing emitted
	f.set(func() { f.health, f.pErr = nil, refused() })
	f.ticks <- time.Now()
	if got := <-out; got.State != StateStopped {
		t.Fatalf("after failure: %+v", got)
	}
	// The service is reinstalled with another address between ticks.
	f.set(func() {
		f.status.HTTPAddr = "127.0.0.1:2222"
		f.health, f.pErr = &client.Health{Version: "1", Ready: boolp(true)}, nil
	})
	f.ticks <- time.Now()
	if got := <-out; got.State != StateRunning {
		t.Fatalf("after recovery: %+v", got)
	}
	cancel()
	<-done
	if len(out) != 0 {
		t.Errorf("%d unexpected extra snapshots", len(out))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.probed[len(f.probed)-1]; last != "127.0.0.1:2222" {
		t.Errorf("last probe went to %q, want the new address", last)
	}
}

func TestRunSurvivesFailingStatusAndProbe(t *testing.T) {
	f := &fakeEnv{sErr: errors.New("no definition"), ticks: make(chan time.Time)}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 8)
	done := make(chan struct{})
	d := f.deps()
	d.Logf = func(string, ...any) {}
	go func() { Run(ctx, d, time.Hour, func(s Snapshot) { out <- s }); close(done) }()
	// No good Status read yet: Stopped, not NotInstalled.
	if got := <-out; got.State != StateStopped {
		t.Errorf("status error with no earlier read: %+v", got)
	}
	f.set(func() {
		f.sErr = nil
		f.status = service.Status{Installed: true, HTTPAddr: "x"}
		f.health = &client.Health{Version: "1", Ready: boolp(true)}
	})
	f.ticks <- time.Now()
	if got := <-out; got.State != StateRunning {
		t.Errorf("healthy: %+v", got)
	}
	// A transient Status error reuses the last good Status: still running.
	f.set(func() { f.sErr = errors.New("powershell failed") })
	f.ticks <- time.Now()
	f.set(func() { f.sErr = nil; f.pErr = errors.New("bad") })
	f.ticks <- time.Now()
	got := <-out // the only change since Running is the probe failure
	if got.State != StateStopped || !got.Installed {
		t.Errorf("probe error after a transient status error: %+v", got)
	}
	f.set(func() { f.pErr = nil; f.health = nil }) // a nil health with no error is still stopped
	f.ticks <- time.Now()
	f.set(func() { f.status.HTTPAddr = "" }) // stdio transport: nothing to probe
	f.ticks <- time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on cancel")
	}
}

func TestRunReflectsBusy(t *testing.T) {
	f := &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "a:1"},
		health: &client.Health{Ready: boolp(true)},
		ticks:  make(chan time.Time),
	}
	var mu sync.Mutex
	busy := false
	d := f.deps()
	d.Busy = func() bool { mu.Lock(); defer mu.Unlock(); return busy }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan Snapshot, 4)
	go Run(ctx, d, 0, func(s Snapshot) { out <- s })
	<-out
	mu.Lock()
	busy = true
	mu.Unlock()
	f.ticks <- time.Now()
	if got := <-out; !got.Restarting {
		t.Errorf("busy not reflected: %+v", got)
	}
}

func TestLatestKeepsOnlyTheNewest(t *testing.T) {
	ch, emit, _ := Latest()
	emit(Snapshot{Version: "1"})
	emit(Snapshot{Version: "2"})
	emit(Snapshot{Version: "3"})
	if got := <-ch; got.Version != "3" {
		t.Errorf("got %q", got.Version)
	}
	select {
	case s := <-ch:
		t.Errorf("extra snapshot %+v", s)
	default:
	}
}

func alphaMask(state State, size int) []uint8 {
	img := Render(state, size, color.White, false)
	out := make([]uint8, 0, size*size)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			out = append(out, img.NRGBAAt(x, y).A)
		}
	}
	return out
}

func TestRenderShapes(t *testing.T) {
	states := []State{StateRunning, StateStarting, StateStopped, StateNotInstalled}
	for _, size := range []int{16, 32, 36} {
		masks := map[State][]uint8{}
		for _, s := range states {
			img := Render(s, size, color.NRGBA{R: 10, G: 20, B: 30, A: 255}, false)
			if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
				t.Fatalf("%v: bounds %v", s, b)
			}
			if img.NRGBAAt(0, 0).A != 0 || img.NRGBAAt(size-1, 0).A != 0 {
				t.Errorf("%v/%d: corner not transparent", s, size)
			}
			opaque := 0
			for y := 0; y < size; y++ {
				for x := 0; x < size; x++ {
					p := img.NRGBAAt(x, y)
					if p.A == 0 {
						continue
					}
					opaque++
					if p.R != 10 || p.G != 20 || p.B != 30 {
						t.Fatalf("%v/%d: pixel (%d,%d) = %+v, want the fg colour", s, size, x, y, p)
					}
				}
			}
			if opaque == 0 {
				t.Errorf("%v/%d: empty icon", s, size)
			}
			masks[s] = alphaMask(s, size)
		}
		for i, a := range states {
			for _, b := range states[i+1:] {
				if bytes.Equal(masks[a], masks[b]) {
					t.Errorf("size %d: %v and %v render the same", size, a, b)
				}
			}
		}
		// The C's stroke at its leftmost point, and the centre of the point.
		at := func(st State, x, y float64) uint8 {
			return Render(st, size, color.White, false).NRGBAAt(int(x*float64(size)), int(y*float64(size))).A
		}
		if at(StateRunning, arcX-arcR, arcY) != 255 {
			t.Errorf("size %d: running mark has no C stroke", size)
		}
		if at(StateRunning, dotX, dotY) != 255 {
			t.Errorf("size %d: running mark has no point", size)
		}
		if at(StateStarting, dotX, dotY) != 0 {
			t.Errorf("size %d: starting mark has its point, want it absent until ready", size)
		}
		if at(StateStopped, 0.5, 0.5) != 255 {
			t.Errorf("size %d: stopped mark has no slash through its centre", size)
		}
		// Not installed is dimmed: no pixel above the dimmed alpha.
		for _, a := range masks[StateNotInstalled] {
			if float64(a) > DimmedAlpha*255+1 {
				t.Errorf("size %d: not-installed pixel alpha %d above the dimmed level", size, a)
				break
			}
		}
		// Partial coverage exists (anti-aliasing) on the filled pin.
		partial := false
		for _, a := range masks[StateRunning] {
			if a > 0 && a < 255 {
				partial = true
			}
		}
		if !partial {
			t.Errorf("size %d: running pin has no anti-aliased edge", size)
		}
	}
}

func TestPNGDecodesToTheBlackIcon(t *testing.T) {
	for _, s := range []State{StateRunning, StateStarting, StateStopped, StateNotInstalled} {
		img, err := png.Decode(bytes.NewReader(PNG(s, 36, false)))
		if err != nil {
			t.Fatalf("%v: %v", s, err)
		}
		if b := img.Bounds(); b.Dx() != 36 || b.Dy() != 36 {
			t.Errorf("%v: bounds %v", s, b)
		}
		if s == StateRunning {
			x, y := (arcX-arcR)*36.0, arcY*36.0
			if _, _, _, a := img.At(int(x), int(y)).RGBA(); a == 0 {
				t.Errorf("running PNG is empty on the C stroke")
			}
		}
	}
}

func TestStateString(t *testing.T) {
	if StateStopped.String() != "stopped" || State(99).String() != "unknown" {
		t.Error("State.String")
	}
}

func TestRunRefreshesAgentsSparingly(t *testing.T) {
	f := &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "127.0.0.1:1"},
		health: &client.Health{Version: "1", Ready: boolp(true)},
		ticks:  make(chan time.Time),
	}
	d := f.deps()
	var mu sync.Mutex
	reads := 0
	d.Agents = func() Agents {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return Agents{Known: true, N: reads}
	}
	waitReads := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			mu.Lock()
			n := reads
			mu.Unlock()
			if n == want {
				return
			}
			if n > want || time.Now().After(deadline) {
				t.Fatalf("agents read %d times, want %d", n, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(Snapshot) {}); close(done) }() // interval 0 → MinInterval
	waitReads(1)                                                   // at start
	for i := 1; i < int(AgentsInterval/MinInterval); i++ {
		f.ticks <- time.Now()
	}
	waitReads(1) // not before AgentsInterval worth of polls
	f.ticks <- time.Now()
	waitReads(2)
	// The server goes away and comes back: the agents are read again at once.
	// A send returns once Run has the tick, before its poll ran: the second
	// send proves the first poll saw the server down.
	f.set(func() { f.health, f.pErr = nil, errors.New("down") })
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	f.set(func() { f.health, f.pErr = &client.Health{Version: "1", Ready: boolp(true)}, nil })
	f.ticks <- time.Now()
	waitReads(3)
	cancel()
	<-done
}

// The menu asking for fresh rows reads the agents, shows the result at once (no
// tick involved), and a request that cannot start a read now (the debounce
// window, a read in flight) is remembered: one more read starts when the window
// has ended, at the next tick, however many requests came. It is never lost.
func TestRunRefreshesAgentsOnRequest(t *testing.T) {
	f := &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "127.0.0.1:1"},
		health: &client.Health{Version: "1", Ready: boolp(true)},
		ticks:  make(chan time.Time), // ticks only when the test sends
	}
	d := f.deps()
	var mu sync.Mutex
	reads := 0
	gate := make(chan struct{}) // a read ends when the test sends
	d.Agents = func() Agents {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		<-gate
		return Agents{Known: true, N: n}
	}
	now := time.Unix(1000, 0)
	d.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(by time.Duration) { mu.Lock(); now = now.Add(by); mu.Unlock() }
	requests := make(chan struct{}) // unbuffered: a second send returns only after Run took the first
	d.AgentRequests = requests
	readCount := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	waitReads := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); readCount() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("agents read %d times, want %d", readCount(), want)
			}
		}
	}
	// request and tick send twice: the second send proves Run has handled the first.
	request := func() { requests <- struct{}{}; requests <- struct{}{} }
	tick := func() { f.ticks <- time.Now(); f.ticks <- time.Now() }
	settled := func(want int) { // a read that should not start would be counted within this
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if got := readCount(); got != want {
			t.Fatalf("agents read %d times, want %d", got, want)
		}
	}
	nextSnapshot := func(out <-chan Snapshot) Snapshot {
		t.Helper()
		select {
		case s := <-out:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("no snapshot emitted")
			return Snapshot{}
		}
	}
	finishRead := func(out <-chan Snapshot, wantN int) {
		t.Helper()
		gate <- struct{}{}
		if s := nextSnapshot(out); !s.Agents.Known || s.Agents.N != wantN {
			t.Fatalf("a finished read was not emitted at once: %+v, want read %d", s.Agents, wantN)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
	defer func() { cancel(); close(gate); <-done }()

	if first := nextSnapshot(out); first.Agents.Known {
		t.Fatalf("first snapshot already has agents: %+v", first.Agents)
	}
	waitReads(1) // the read at start, still running

	// A request during a read does not ride on it: the rows it will return may
	// predate what the user just did. It is remembered, and served after the
	// window that began with that read.
	request()
	settled(1)
	finishRead(out, 1)
	settled(1) // the window has not ended: nothing starts at the end of the read

	// A burst within the window adds nothing, and a tick inside it neither.
	request()
	advance(AgentsDebounce - time.Second)
	request()
	tick()
	settled(1)

	// Once the window has passed, the next tick starts the one read the burst asked for.
	advance(2 * time.Second)
	tick()
	waitReads(2)
	tick()
	settled(2)

	// Requests during that read are one more read, after it and after the window.
	request()
	request()
	settled(2)
	finishRead(out, 2)
	settled(2)
	advance(AgentsDebounce)
	tick()
	waitReads(3)
	finishRead(out, 3)

	// Nothing pending: ticks read nothing, and a request outside the window reads at once.
	advance(AgentsDebounce)
	tick()
	settled(3)
	request()
	waitReads(4)
	finishRead(out, 4)
	settled(4)
	if len(out) != 0 {
		t.Errorf("%d unexpected extra snapshots", len(out))
	}
}

// A request that arrives while a read waits behind a running one (a tick queued
// it) is answered by that read, which begins after the request: it must not
// also be remembered, or one more read follows for nothing.
func TestRunRequestBehindQueuedReadIsNotRemembered(t *testing.T) {
	f := &fakeEnv{
		status: service.Status{Installed: true, HTTPAddr: "127.0.0.1:1"},
		health: &client.Health{Version: "1", Ready: boolp(true)},
		ticks:  make(chan time.Time),
	}
	d := f.deps()
	var mu sync.Mutex
	reads := 0
	gate := make(chan struct{})
	d.Agents = func() Agents {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		<-gate
		return Agents{Known: true, N: n}
	}
	now := time.Unix(1000, 0)
	d.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(by time.Duration) { mu.Lock(); now = now.Add(by); mu.Unlock() }
	requests := make(chan struct{})
	d.AgentRequests = requests
	readCount := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	waitReads := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); readCount() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("agents read %d times, want %d", readCount(), want)
			}
		}
	}
	settled := func(want int) {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if got := readCount(); got != want {
			t.Fatalf("agents read %d times, want %d", got, want)
		}
	}
	nextSnapshot := func(out <-chan Snapshot) Snapshot {
		t.Helper()
		select {
		case s := <-out:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("no snapshot emitted")
			return Snapshot{}
		}
	}
	finishRead := func(out <-chan Snapshot, wantN int) {
		t.Helper()
		gate <- struct{}{}
		if s := nextSnapshot(out); s.Agents.N != wantN {
			t.Fatalf("read %d was not emitted: %+v", wantN, s.Agents)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Snapshot, 16)
	done := make(chan struct{})
	go func() { Run(ctx, d, 0, func(s Snapshot) { out <- s }); close(done) }()
	defer func() { cancel(); close(gate); <-done }()

	nextSnapshot(out)
	waitReads(1) // the read at start, still running
	// The periodic read falls due while it runs: it is queued behind it. The
	// last tick sent twice proves Run handled the one before.
	for i := 1; i < int(AgentsInterval/MinInterval); i++ {
		f.ticks <- time.Now()
	}
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	settled(1)

	// A send on the unbuffered channel proves only that Run received the
	// request, not that it counted the reads in flight. Run is one loop: the
	// first tick is received only once the request is handled, the second only
	// once that tick's poll is. Read 1 must not end before that, or the request
	// would find one read in flight, not two.
	requests <- struct{}{}
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	finishRead(out, 1)
	waitReads(2) // the queued read begins, after the request
	finishRead(out, 2)

	// The window has long ended: nothing was remembered, no third read.
	advance(2 * AgentsDebounce)
	f.ticks <- time.Now()
	f.ticks <- time.Now()
	settled(2)
}

// A permanent Status() error is logged once, not on every tick: again only
// when the message changes or after a success.
func TestSnapshotLogsARepeatedStatusErrorOnce(t *testing.T) {
	var logged []string
	f := &fakeEnv{sErr: errors.New("no usable --config"), ticks: make(chan time.Time)}
	d := f.deps()
	d.Logf = func(format string, args ...any) { logged = append(logged, format) }
	var good *service.Status
	var lastErr string

	for range 101 {
		d.snapshot(&good, &lastErr, &clientMemo{})
	}
	if len(logged) != 1 {
		t.Fatalf("101 ticks with one error logged %d lines, want 1", len(logged))
	}
	f.set(func() { f.sErr = errors.New("another error") })
	d.snapshot(&good, &lastErr, &clientMemo{})
	if len(logged) != 2 {
		t.Fatalf("a different error logged %d lines in total, want 2", len(logged))
	}
	f.set(func() { f.sErr = nil })
	d.snapshot(&good, &lastErr, &clientMemo{})
	f.set(func() { f.sErr = errors.New("another error") })
	d.snapshot(&good, &lastErr, &clientMemo{})
	if len(logged) != 3 {
		t.Fatalf("the same error after a success logged %d lines in total, want 3", len(logged))
	}
}

func TestInfoItemsNotReady(t *testing.T) {
	head := InfoItems(Snapshot{Checked: true, State: StateRunning, NotReady: true, KBCount: 0})[0]
	if head.Badge != "Not ready" || head.Tone != ToneBusy {
		t.Errorf("header = %q/%v, want Not ready/busy", head.Badge, head.Tone)
	}
}

// hasStatusRow says whether items holds an information row with that text.
func hasStatusRow(items []MenuItem, text string) bool {
	for _, it := range items {
		if it.Status && it.Text == text {
			return true
		}
	}
	return false
}

// AC-tray-no-tooltip-on-macos-2: a server that answers while nothing is mounted
// says it in a row of the menu too, and no other state does.
func TestInfoItemsNoKBMountedRow(t *testing.T) {
	const want = "No KB mounted"
	empty := InfoItems(Snapshot{Checked: true, State: StateRunning, NotReady: true, KBCount: 0})
	if len(empty) < 2 {
		t.Fatalf("InfoItems gave %d rows, want the row after the header", len(empty))
	}
	if empty[1].Text != want {
		t.Errorf("the row after the header = %q, want %q", empty[1].Text, want)
	}
	if row := empty[1]; !row.Status || row.Tone != ToneIdle {
		t.Errorf("row = %+v, want an information row in the idle tone", row)
	}
	for _, s := range []Snapshot{
		{Checked: true, State: StateRunning, NotReady: true, KBCount: 2},  // KBs, not ready
		{Checked: true, State: StateRunning, NotReady: true, KBCount: -1}, // the count is unknown
		{Checked: true, State: StateRunning, KBCount: 0},                  // ready, with no KB
		{Checked: true, Mode: ModeClient, State: StateStopped, KBCount: 0},
		{Checked: true, State: StateStarting, KBCount: 0},
	} {
		if hasStatusRow(InfoItems(s), want) {
			t.Errorf("%+v shows the no-KB row", s)
		}
	}
}

// Before the first probe the status line reads "checking…", and the menu's
// header badge says it too: the zero Snapshot's state is StateStopped, and a
// menu opened before the first probe must not read "Stopped".
func TestInfoItemsCheckingBadge(t *testing.T) {
	if head := InfoItems(Snapshot{})[0]; head.Badge != "Checking…" || head.Tone != ToneIdle {
		t.Errorf("header before the first probe = %+v, want Checking… in the idle tone", head)
	}
	if head := InfoItems(Snapshot{Mode: ModeClient})[0]; head.Badge != "Checking…" {
		t.Errorf("client header before the first probe = %+v, want Checking…", head)
	}
	stopped := Snapshot{Checked: true, State: StateStopped, KBCount: -1}
	if head := InfoItems(stopped)[0]; head.Badge != "Stopped" || head.Tone != ToneDown {
		t.Errorf("header after a probe = %+v, want Stopped", head)
	}
}

// AC-tray-no-tooltip-on-macos-4: the button carries no tooltip. AppKit decides
// when and where its box shows, and on macOS 27 it has been seen leaving the box
// on the screen away from the icon; the status line is the button's
// accessibility label instead (macUI.apply). Windows keeps its tooltip. The
// check reads tray_darwin.go as text, so it lives in this untagged file and
// runs in the Linux gate too: no CI job runs go test on a Mac.
func TestNoTooltipOnTheDarwinButton(t *testing.T) {
	src, err := os.ReadFile("tray_darwin.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "setToolTip:") {
		t.Error("tray_darwin.go sets a tooltip on the status button")
	}
	if !strings.Contains(string(src), "setAccessibilityLabel:") {
		t.Error("tray_darwin.go sets no accessibility label on the status button")
	}
}

// A server that reports KBs with unpushed commits shows it in the tray's
// state: the status line and an information row.
func TestTrayShowsPushLag(t *testing.T) {
	kbs := []client.HealthKB{
		{Name: "kb-a", Push: &client.HealthPush{State: "failed", UnpushedCommits: 2}},
		{Name: "kb-b", Push: &client.HealthPush{State: "pending", UnpushedCommits: 1}},
		{Name: "kb-c"},
	}
	snap := Classify(&client.Health{Version: "v1", KBs: &kbs}, nil, service.Status{})
	if snap.PushLagKBs != 2 {
		t.Fatalf("PushLagKBs = %d, want 2", snap.PushLagKBs)
	}
	if line := StatusLine(snap); !strings.Contains(line, "2 KBs not pushed") {
		t.Errorf("StatusLine = %q, want the push lag", line)
	}
	var found bool
	for _, it := range InfoItems(snap) {
		if it.Text == "Commits not pushed" && it.Badge == "2 KBs not pushed" && it.Tone == ToneBusy {
			found = true
		}
	}
	if !found {
		t.Error("InfoItems has no push lag row")
	}
	quiet := Classify(&client.Health{Version: "v1", KBs: &[]client.HealthKB{{Name: "kb-c"}}}, nil, service.Status{})
	if strings.Contains(StatusLine(quiet), "not pushed") {
		t.Error("a KB in sync is reported as not pushed")
	}
}

// The handoff to a UI thread keeps the newest snapshot until someone takes it,
// however many were put before the thread ran (#2183).
func TestSlotKeepsTheNewestUntilTaken(t *testing.T) {
	var s Slot
	if _, ok := s.Take(); ok {
		t.Fatal("an empty slot gave a snapshot")
	}
	s.Put(Snapshot{State: StateStopped})
	s.Put(Snapshot{State: StateRunning, Version: "v1"})
	sn, ok := s.Take()
	if !ok || sn.State != StateRunning || sn.Version != "v1" {
		t.Fatalf("Take = %+v, %v; want the Running snapshot", sn, ok)
	}
	if _, ok := s.Take(); ok {
		t.Error("a taken snapshot was given twice")
	}
	s.Put(Snapshot{State: StateStarting})
	if sn, ok := s.Take(); !ok || sn.State != StateStarting {
		t.Errorf("a snapshot put after a take was lost: %+v, %v", sn, ok)
	}
}

// refused is the probe error of an address nobody listens on.
func refused() error {
	return &client.RemoteError{Code: client.CodeUnreachable, Cause: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}
}

// timedOut is the probe error of a server that accepted and did not answer in time.
func timedOut() error {
	return &client.RemoteError{Code: client.CodeUnreachable, Cause: context.DeadlineExceeded}
}

// runStates feeds the probe errors one per poll (nil = a healthy answer), the
// first poll answering healthy, and returns the states Run emitted.
func runStates(t *testing.T, errs ...error) []State {
	t.Helper()
	answers := append([]error{nil}, errs...)
	answers = append(answers, nil) // the closing tick: its poll ends the run
	ticks := make(chan time.Time)
	var n int
	d := Deps{
		Status: func() (service.Status, error) {
			return service.Status{Installed: true, HTTPAddr: "127.0.0.1:1111"}, nil
		},
		Probe: func(string) (*client.Health, error) {
			e := answers[n]
			n++
			if e != nil {
				return nil, e
			}
			return &client.Health{Version: "1", Ready: boolp(true)}, nil
		},
		NewTicker: func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} },
	}
	ctx, cancel := context.WithCancel(context.Background())
	var got []State
	done := make(chan struct{})
	go func() {
		Run(ctx, d, 0, func(s Snapshot) { got = append(got, s.State) })
		close(done)
	}()
	for range len(answers) - 1 {
		ticks <- time.Now()
	}
	cancel() // a tick is taken only after the previous poll ended: all polls are done
	<-done
	return got
}

func TestOneSlowProbeKeepsRunning(t *testing.T) {
	got := runStates(t, timedOut(), nil, timedOut(), timedOut(), nil)
	if len(got) != 1 || got[0] != StateRunning {
		t.Fatalf("emitted %v, want only the first Running", got)
	}
}

func TestConsecutiveFailedProbesGoStopped(t *testing.T) {
	errs := make([]error, StoppedAfter)
	for i := range errs {
		errs[i] = timedOut()
	}
	got := runStates(t, errs...)
	if len(got) != 3 || got[1] != StateStopped {
		t.Fatalf("emitted %v, want Running, Stopped, Running", got)
	}
	got = runStates(t, errs[:StoppedAfter-1]...)
	if len(got) != 1 {
		t.Fatalf("one failure short: emitted %v", got)
	}
}

func TestRefusedConnectionGoesStoppedAtOnce(t *testing.T) {
	if got := runStates(t, refused()); len(got) < 2 || got[1] != StateStopped {
		t.Fatalf("emitted %v, want Stopped after the first refusal", got)
	}
}

func TestTray_WorstStateAcrossServers(t *testing.T) {
	kbs := func(n string) *[]client.HealthKB { return &[]client.HealthKB{{Name: n}} }
	down := false
	d := Deps{ProbeClient: func(c ClientTarget) (*client.Health, error) {
		if c.ServerURL == "https://gitlab.example.com" {
			if down {
				return nil, &client.RemoteError{Code: client.CodeUnauthorized, HTTPStatus: 401}
			}
			return &client.Health{Version: "1", KBs: kbs("kb-b")}, nil
		}
		return &client.Health{Version: "1", KBs: kbs("kb-a")}, nil
	}, Client: func() (ClientTarget, error) {
		return ClientTarget{Present: true, ServerURL: "https://example.com", Others: []ClientTarget{{Present: true, ServerURL: "https://gitlab.example.com"}}}, nil
	}}
	cm := &clientMemo{}
	snap, _ := d.clientSnapshot(cm)
	if snap.State != StateRunning || snap.KBCount != 2 || snap.KBNames != "kb-a\nkb-b" {
		t.Errorf("both well: %+v", snap)
	}
	down = true
	snap, _ = d.clientSnapshot(cm)
	if !snap.Rejected {
		t.Errorf("second server refusing: %+v", snap)
	}
	if snap.Server != "gitlab.example.com" {
		t.Errorf("the worst server is not the one shown: %+v", snap)
	}
}
