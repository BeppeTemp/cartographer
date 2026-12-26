package tray

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/service"
)

const (
	// DefaultInterval is how often the server is probed.
	DefaultInterval = 5 * time.Second
	// MinInterval is the smallest interval `--interval` accepts.
	MinInterval = time.Second
	// probeTimeout tolerates a busy server: /health of a server in the middle
	// of a background sync_pull answers in 1-2 s (#2236). It bounds the
	// anonymous probe; the authenticated call takes the client's own timeout.
	probeTimeout = 5 * time.Second
	// StoppedAfter is how many consecutive failed probes (a timeout, a reset)
	// turn a Running tray into Stopped: one slow or lost answer shows no
	// flicker. A refused connection (nothing listens), a restart in flight and
	// every other failure are shown at once.
	StoppedAfter = 3
	// AgentsInterval is how often the agent clients are re-read: that is the
	// `cartographer status` path, which reads files and asks the server, and
	// its answer changes only on a sync.
	AgentsInterval = 5 * time.Minute
	// AgentsDebounce is the shortest time between the start of a read and the
	// start of one a request (Deps.AgentRequests) asks for: opening the menu
	// twice in a row, or hovering the icon, reads the agent clients once now
	// and at most once more when the window ends. The periodic and the
	// server-came-back reads do not wait for it.
	AgentsDebounce = 10 * time.Second
)

// Deps is what Run needs from the outside; tests replace every field.
type Deps struct {
	// Status resolves the service definition and its HTTP address. It is
	// called on every tick: the service may be reinstalled with another
	// --http while the tray runs.
	Status func() (service.Status, error)
	// Probe fetches /health from the HTTP address (host:port).
	Probe func(addr string) (*client.Health, error)
	// NewTicker returns the tick channel and its stop function.
	NewTicker func(d time.Duration) (<-chan time.Time, func())
	// Busy reports whether a menu-requested restart is in flight; optional.
	Busy func() bool
	// LogPath is copied into every snapshot.
	LogPath string
	// Logf receives probe-side problems; optional.
	Logf func(format string, args ...any)
	// Agents reads the agent clients (`cartographer status`); optional. It
	// runs off the poll loop, at start, every AgentsInterval worth of polls
	// and when the server comes back, and when the menu asks (AgentRequests);
	// a poll shows the newest result, and a read that finishes is shown at once.
	Agents func() Agents
	// AgentRequests carries the UI's wish for fresh agent rows (the menu is
	// opening); optional. A request starts a read of Agents at once, unless one
	// began less than AgentsDebounce ago or is still running: it is then
	// remembered (one, however many follow) and its read starts when the window
	// has ended and no read runs, at the next poll tick at the latest. A read
	// that was already running does not answer a request that came after it
	// began: its rows may predate what the user just did (a `sync`). The sender
	// must not block (a 1-slot channel and a non-blocking send).
	AgentRequests <-chan struct{}
	// Now is the clock of the debounce; optional (time.Now).
	Now func() time.Time
	// Client resolves the client config's server, on every tick; optional
	// (nil = local mode only). It is consulted only when no local service is
	// installed and ForceLocal is off. Present false (no client config file)
	// keeps the local path.
	Client func() (ClientTarget, error)
	// ProbeClient fetches /health of the client's server, with the client's
	// token and TLS rules; NewDeps sets the production probe.
	ProbeClient func(ClientTarget) (*client.Health, error)
	// ForceLocal keeps the local mode whatever the client config says (an
	// explicit --config).
	ForceLocal bool
	// ExeChanged says the tray's own executable was replaced and whether a
	// relaunch from its launch path would find the new one (ExeWatch.Changed);
	// optional. It is asked on every poll tick, never elsewhere: it debounces
	// by counting calls.
	ExeChanged func() (changed, relaunch bool)
	// OnUpgrade runs once when ExeChanged turns true with relaunch; it returns
	// true to make Run return (the caller exits non-zero and the service
	// manager relaunches the tray). False, nil, or no relaunch shows
	// Snapshot.Upgraded instead.
	OnUpgrade func() bool
}

// NewDeps wires the production implementation: statusFn is
// Manager.TrayView on the effective config path (no scheduler command), the probe is
// client.MCPClient.Health.
func NewDeps(statusFn func() (service.Status, error), logPath string) Deps {
	return Deps{
		Status:      statusFn,
		Probe:       probeHealth,
		ProbeClient: probeClient,
		LogPath:     logPath,
		NewTicker: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		},
	}
}

// ErrForeignListener is the probe error of an address where a program answers
// that is not a Cartographer server: a 200 without the /health body of one, a
// body that is not JSON, or another status. The snapshot is Stopped and says
// so (Snapshot.Foreign), never Running (#1998).
var ErrForeignListener = errors.New("tray: another program answers on the server address")

// probeHealth reads /health of the server at addr. The tray carries no token:
// /health is exempt from authentication.
func probeHealth(addr string) (*client.Health, error) {
	h, err := probeHealthRaw(addr)
	return foreignCheck(h, err)
}

// foreignCheck turns an answer that is not Cartographer's into
// ErrForeignListener. A transport failure, a bootstrapping server and a 401
// from a remote keep their own error: only an answer that arrived and is not
// ours is foreign.
func foreignCheck(h *client.Health, err error) (*client.Health, error) {
	var re *client.RemoteError
	switch {
	case err == nil && !h.IsServer():
		return nil, ErrForeignListener
	case errors.As(err, &re) && (re.State == client.RemoteFailed || re.HTTPStatus != 0):
		return nil, fmt.Errorf("%w (%v)", ErrForeignListener, err)
	}
	return h, err
}

func probeHealthRaw(addr string) (*client.Health, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1" // a wildcard bind is reached on loopback
	}
	c := &client.MCPClient{
		ServerURL: "http://" + net.JoinHostPort(host, port) + "/mcp",
		// A server bound to one of this machine's own addresses is still
		// this machine; only /health is read.
		AllowInsecureHTTP: true,
		HTTP:              &http.Client{},
	}
	return c.Health(probeTimeout)
}

// probeClient reads /health of the client's server_url with that URL's own
// scheme and the client's rules (client.CheckServerURL inside Health): no
// forced http://, no loopback rewrite. The token travels in the Authorization
// header of this one request.
//
// A 200 whose body is not a Cartographer /health is ErrForeignListener, the
// same shape rule as the local probe (#1998). A remote's own refusals (401,
// 5xx, a proxy's error page) keep their error: only a well-formed answer of
// another program is foreign here.
func probeClient(t ClientTarget) (*client.Health, error) {
	h, err := client.New(t.ServerURL, t.Token).WithInsecureHTTP(t.AllowInsecureHTTP).Health(probeTimeout)
	if err == nil && !h.IsServer() {
		return nil, ErrForeignListener
	}
	return h, err
}

// Run probes every interval and calls emit with the first snapshot and then
// with each one that differs from the previous. It returns when ctx is done;
// a probe that fails is a Stopped (or NotInstalled) snapshot, never a panic or
// an exit.
func Run(ctx context.Context, d Deps, interval time.Duration, emit func(Snapshot)) {
	if interval < MinInterval {
		interval = MinInterval
	}
	ticks, stop := d.NewTicker(interval)
	defer stop()

	var last Snapshot
	have := false
	var good *service.Status // last Status() that succeeded
	var lastErr string       // the Status() error already logged; empty after a success
	cm := &clientMemo{}
	var mu sync.Mutex
	var agents Agents
	refresh := make(chan struct{}, 1)
	readDone := make(chan struct{}, 1)
	var queued, completed int    // reads handed to the reader / finished; completed is guarded by mu
	var requests <-chan struct{} // nil (never ready) with no Agents to read
	if d.Agents != nil {
		requests = d.AgentRequests
		go func() { // never blocks the icon, nor Quit: Run does not wait for it
			for {
				select {
				case <-ctx.Done():
					return
				case <-refresh:
				}
				a := d.Agents()
				mu.Lock()
				agents = a
				completed++
				mu.Unlock()
				select {
				case readDone <- struct{}{}:
				default: // Run has not taken the last one yet
				}
			}
		}()
	}
	// queued, lastRead and pending belong to this goroutine. A read is running
	// or waiting while queued > completed: counting them (readDone is a 1-slot
	// signal and may stand for two reads) keeps that exact when a tick queues a
	// read behind a running one.
	var lastRead time.Time
	pending := false // a request came after the newest read was queued
	// inFlight counts the reads running or waiting.
	inFlight := func() int {
		mu.Lock()
		defer mu.Unlock()
		return queued - completed
	}
	reading := func() bool { return inFlight() > 0 }
	queueRead := func() {
		pending = false // the read queued now begins after every request so far
		select {
		case refresh <- struct{}{}:
			queued++
			lastRead = d.now()
		default: // a read is already queued, and begins after them too
		}
	}
	// servePending starts the read a request asked for once the debounce
	// window since the newest read has ended and none is running.
	servePending := func() {
		if pending && !reading() && d.now().Sub(lastRead) >= AgentsDebounce {
			queueRead()
		}
	}
	every := max(1, int(AgentsInterval/interval))
	polls := 0
	failed := 0 // consecutive transient probe failures
	upgraded := false
	noted := false    // the "restart the tray" line was logged
	exeFinal := false // the verdict cannot change any more: stop asking
	poll := func() {
		snap := d.snapshot(&good, &lastErr, cm)
		snap.Upgraded = upgraded
		switch {
		case !cm.transient:
			failed = 0
		case have && last.State == StateRunning && !snap.Restarting && failed+1 < StoppedAfter:
			// A probe that timed out or was lost, not a refusal: the server may
			// only be busy. Keep what was shown until it fails again.
			failed++
			held := last
			held.Agents = snap.Agents
			snap = held
		default:
			failed++
		}
		if d.Agents != nil {
			back := have && last.State != StateRunning && snap.State == StateRunning
			if polls%every == 0 || back {
				queueRead()
			}
			polls++
			mu.Lock()
			snap.Agents = agents
			mu.Unlock()
		}
		if have && snap == last {
			return
		}
		last, have = snap, true
		emit(snap)
	}
	// checkExe returns true when Run must return.
	checkExe := func() bool {
		if d.ExeChanged == nil || exeFinal {
			return false
		}
		changed, relaunch := d.ExeChanged()
		if !changed {
			return false
		}
		upgraded = true
		// Without a relaunch (the launch path is gone) the verdict is not
		// final: a build may appear at the path later, and then the manager
		// can relaunch the tray, so keep asking on the next ticks.
		exeFinal = relaunch
		if relaunch && d.OnUpgrade != nil && d.OnUpgrade() {
			d.logf("tray: restarting on the new executable")
			return true
		}
		if !noted {
			noted = true
			d.logf("tray: restart the tray to use it")
		}
		return false
	}
	poll()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if checkExe() {
				return
			}
			poll()
			servePending()
		case <-requests:
			// One running and one queued behind it (a tick queued it): that
			// one has not begun, so it begins after this request and answers
			// it. Remembering the request would read once more for nothing.
			if inFlight() < 2 {
				pending = true
			}
			servePending()
		case <-readDone:
			// A read finished: show it now, not at the next tick. The snapshot
			// is the last one with the new rows; nothing is probed, and the
			// poll counter is left alone.
			snap := last
			mu.Lock()
			snap.Agents = agents
			mu.Unlock()
			if snap != last {
				last = snap
				emit(snap)
			}
			servePending()
		}
	}
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// snapshot probes once. good holds the last Status that was read successfully:
// when Status() fails (a transient error, say a failing PowerShell call), that
// one is reused, so an installed service does not flip to "not installed" for a
// tick. With no earlier good read the answer is Stopped, never NotInstalled:
// an unreadable definition proves nothing about installation.
func (d Deps) snapshot(good **service.Status, lastErr *string, cm *clientMemo) Snapshot {
	cm.transient = false
	st, err := d.Status()
	var health *client.Health
	if err != nil {
		// A permanent error would write a line every tick into a log nobody
		// rotates: report it once, again when the message changes or after a
		// success.
		if msg := err.Error(); msg != *lastErr {
			*lastErr = msg
			d.logf("tray: service status: %v", err)
		}
		if *good != nil {
			st, err = **good, nil
		} else {
			st = service.Status{Installed: true} // see above: not "not installed"
		}
	} else {
		cp := st
		*good = &cp
		*lastErr = ""
	}
	if !d.ForceLocal && d.Client != nil && !st.Installed {
		if snap, ok := d.clientSnapshot(cm); ok {
			return snap
		}
	}
	if err != nil {
		// no earlier good read: nothing to probe, classify as Stopped
	} else if st.HTTPAddr == "" {
		// Stdio transport or no readable config: there is nothing to probe.
		err = errors.New("no http address")
	} else if st.ProbeTarget() == "" {
		err = errors.New("tls.health_addr is off: no health listener to probe")
	} else {
		// /health on the health listener when TLS is on (config.TLSHealthAddr).
		health, err = d.Probe(st.ProbeTarget())
	}
	if err == nil && health == nil {
		err = errors.New("empty health response")
	}
	cm.transient = st.Installed && transientProbeErr(err)
	snap := Classify(health, err, st)
	snap.LogPath = d.LogPath
	snap.Restarting = d.Busy != nil && d.Busy()
	return snap
}

// clientMemo is what the client mode remembers between ticks.
type clientMemo struct {
	good    *ClientTarget // last target that resolved
	loadErr string        // the Client() error already logged
	// probeErrs is the refused-server_url line already logged, per URL.
	probeErrs map[string]string
	// transient: the last snapshot() probe failed in a way that does not prove
	// the server is down (it timed out or the answer was lost, #2236).
	transient bool
}

// clientSnapshot probes the client's server. ok is false when there is no
// client config file: the caller then takes the local path unchanged. A target
// that cannot be read keeps the last good one, or shows Stopped.
func (d Deps) clientSnapshot(cm *clientMemo) (Snapshot, bool) {
	t, err := d.Client()
	switch {
	case err != nil:
		if msg := err.Error(); msg != cm.loadErr {
			cm.loadErr = msg
			d.logf("tray: client config: %v", err)
		}
		if cm.good == nil {
			return Snapshot{Checked: true, KBCount: -1, Mode: ModeClient, State: StateStopped}, true
		}
		t = *cm.good
	case !t.Present:
		cm.good, cm.loadErr = nil, ""
		return Snapshot{}, false
	default:
		cp := t
		cm.good, cm.loadErr = &cp, ""
	}
	targets := append([]ClientTarget{t}, t.Others...)
	snaps := make([]Snapshot, len(targets))
	transient := make([]bool, len(targets))
	var wg sync.WaitGroup
	healths, errs := make([]*client.Health, len(targets)), make([]error, len(targets))
	// Side by side: a slow server does not add its wait to the others'.
	for i, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if d.ProbeClient == nil {
				errs[i] = errors.New("no client probe")
				return
			}
			healths[i], errs[i] = d.ProbeClient(target)
		}()
	}
	wg.Wait()
	for i, target := range targets {
		snaps[i], transient[i] = d.clientResult(cm, target, healths[i], errs[i])
	}
	worst := worstOf(snaps)
	// A lost answer is held back only when no server failed for good.
	cm.transient = slices.Contains(transient, true)
	for i, s := range snaps {
		if s.State == StateStopped && !transient[i] {
			cm.transient = false
		}
	}
	return worst, true
}

// clientResult classifies one server's probe and logs its refusal once.
func (d Deps) clientResult(cm *clientMemo, t ClientTarget, health *client.Health, err error) (Snapshot, bool) {
	var remote *client.RemoteError
	was := cm.probeErrs[t.ServerURL]
	msg := ""
	switch {
	case errors.Is(err, ErrForeignListener):
		// A program answers on the address: not a refused server_url. The host
		// is the one the snapshot shows (no userinfo, path or query).
		msg = fmt.Sprintf("tray: another program answers on %s", ClassifyClient(nil, err, t).Foreign)
	case err != nil && !errors.As(err, &remote):
		// A server_url the client's rules refuse (remote plain http://, a bad
		// scheme, an unparsable URL). err is never logged: CheckServerURL
		// formats the raw URL into it, userinfo and query included. The line
		// is the redacted URL and a fixed reason.
		msg = fmt.Sprintf("tray: server_url %s: refused by the client's URL rules (remote plain http:// needs allow_insecure_http; https:// or loopback http:// only)", redactURL(t.ServerURL))
	case err == nil && healthProblem(health) != "":
		msg = fmt.Sprintf("tray: server_url %s: %s: refused", redactURL(t.ServerURL), healthProblem(health))
	}
	if msg != "" && msg != was {
		d.logf("%s", msg)
	}
	if cm.probeErrs == nil {
		cm.probeErrs = map[string]string{}
	}
	cm.probeErrs[t.ServerURL] = msg
	if err == nil && health == nil {
		err = errors.New("empty health response")
	}
	return ClassifyClient(health, err, t), transientProbeErr(err)
}

// transientProbeErr says a failed probe does not prove the server is down: the
// request was sent and got no answer in time (or the connection dropped). A
// refused connection means nothing listens, so it is not transient; neither is
// a DNS failure, a foreign answer, a 401 or a refused server_url.
func transientProbeErr(err error) bool {
	var re *client.RemoteError
	if !errors.As(err, &re) || re.Code != client.CodeUnreachable {
		return false
	}
	var en syscall.Errno
	if errors.As(err, &en) && (en == syscall.ECONNREFUSED || en == 10061) { // WSAECONNREFUSED
		return false
	}
	return true
}

func (d Deps) logf(format string, args ...any) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}

// Latest returns a one-slot channel and an emit function for Run: a UI that is
// slow to apply a snapshot only ever sees the newest one. Single producer; the
// returned close function ends the stream and may only be called once emit
// will not be called again.
func Latest() (<-chan Snapshot, func(Snapshot), func()) {
	ch := make(chan Snapshot, 1)
	return ch, func(s Snapshot) {
		for {
			select {
			case ch <- s:
				return
			default:
			}
			select {
			case <-ch:
			default:
			}
		}
	}, func() { close(ch) }
}
