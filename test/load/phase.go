package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Health is the /health latency at one checkpoint: the first call (cold) and
// the median of ten more (warm), anonymous and with the token.
type Health struct {
	AnonCold, AnonWarm, TokenCold, TokenWarm time.Duration
}

// Figures are everything phase A measures at one N.
type Figures struct {
	KBs                                                         int
	FirstAnswer, Ready                                          time.Duration
	HealthEarly, HealthLate                                     Health // at +WaitEarly and at +WaitLate after ready
	InitBytes, InitProvBytes, InitResponseBytes, ToolsListBytes int
	ManagedBlockBytes                                           int // -1 when it could not be measured
	ManagedBlockNote                                            string
	KBStatusFirst                                               Summary // first kb_status of every KB, sequential
	KBStatusWarmP50                                             time.Duration
	RSSBeforeKB, RSSAfterKB, PeakRSSKB                          int64
	CPU                                                         time.Duration
}

// PhaseOptions drive RunPhaseA.
type PhaseOptions struct {
	KBs                 []int
	Bin, Out            string
	Gen                 GenConfig
	WaitEarly, WaitLate time.Duration // after ready; plan: 5 s and 90 s
	Warm                int           // warm /health calls per checkpoint, default 10
	Timeout             time.Duration // wait for ready
	Keep                bool          // keep each N's KBs on disk
}

// server is a started instance: the seam that lets tests stand a fake in for
// the binary.
type server struct {
	Base, Token string
	PID         int
	Timings     Timings
	Stop        func()
}

// deps are the parts of a run that touch the machine.
type deps struct {
	start        func(ctx context.Context, o PhaseOptions, l *Layout) (*server, error)
	managedBlock func(ctx context.Context, o PhaseOptions, l *Layout, s *server) (int, string)
	version      func(bin string) string
	wait         func(ctx context.Context, d time.Duration)
}

func realDeps() deps {
	return deps{start: startServer, managedBlock: measureManagedBlock, version: binaryVersion, wait: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func startServer(ctx context.Context, o PhaseOptions, l *Layout) (*server, error) {
	r := &Runner{Bin: o.Bin, Config: l.Config, Home: l.Home, LogPath: filepath.Join(l.Root, "server.log"),
		Base: "http://" + l.Addr, Token: l.Token}
	if err := r.Start(); err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	t, err := r.WaitReady(wctx)
	if err != nil {
		r.Stop()
		return nil, err
	}
	return &server{Base: r.Base, Token: l.Token, PID: r.PID(), Timings: t, Stop: func() { r.Stop() }}, nil
}

func binaryVersion(bin string) string {
	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
}

const blockBegin, blockEnd = "<!-- cartographer:instructions:begin", "<!-- cartographer:instructions:end -->"

// measureManagedBlock runs `connect` then `sync` for one Claude Code-like
// provider against the server, with the throwaway HOME, and reads the managed
// block back from the instructions file. It returns -1 and the reason when
// the block cannot be read: the report says so rather than guessing.
func measureManagedBlock(ctx context.Context, o PhaseOptions, l *Layout, s *server) (int, string) {
	const tokenVar = "LOAD_HARNESS_TOKEN"
	env := append(Environment(l.Home), tokenVar+"="+s.Token)
	for _, args := range [][]string{
		{"connect", "claude", "--no-input", "--server-url", s.Base + "/mcp/routed", "--auth", "--token-env", tokenVar, "--kb", "all"},
		{"sync"},
	} {
		cmd := exec.CommandContext(ctx, o.Bin, args...)
		cmd.Env, cmd.Dir = env, l.Home
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			return -1, fmt.Sprintf("%s failed: %v: %.200s", args[0], err, strings.TrimSpace(out.String()))
		}
	}
	raw, err := os.ReadFile(filepath.Join(l.Home, ".claude", "CLAUDE.md"))
	if err != nil {
		return -1, "instructions file not found under the throwaway HOME: " + filepath.Base(err.(*os.PathError).Path)
	}
	text := string(raw)
	b := strings.Index(text, blockBegin)
	e := strings.Index(text, blockEnd)
	if b < 0 || e < b {
		return -1, "no managed block between its markers in the instructions file"
	}
	return e + len(blockEnd) - b, ""
}

// RunPhaseA measures every N of o.KBs and writes the report after each, so a
// run that dies late keeps the earlier figures. It has no threshold: it
// reports numbers.
func RunPhaseA(ctx context.Context, o PhaseOptions, d deps, progress func(string)) (*Result, error) {
	if _, err := os.Stat(o.Bin); err != nil {
		return nil, fmt.Errorf("binary %s not found: build it first with make build (%v)", o.Bin, err)
	}
	if o.Warm <= 0 {
		o.Warm = 10
	}
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Minute
	}
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return nil, err
	}
	res := &Result{Version: d.version(o.Bin), Host: hostInfo(), Settings: settingsOf(o)}
	for _, n := range o.KBs {
		progress(fmt.Sprintf("n=%d: generating", n))
		f, err := measureOne(ctx, o, d, n, progress)
		if err != nil {
			return res, fmt.Errorf("n=%d: %w", n, err)
		}
		res.Runs = append(res.Runs, f)
		if err := WriteReport(o.Out, res); err != nil {
			return res, err
		}
	}
	return res, nil
}

func measureOne(ctx context.Context, o PhaseOptions, d deps, n int, progress func(string)) (Figures, error) {
	f := Figures{KBs: n, ManagedBlockBytes: -1}
	g := o.Gen
	g.KBs, g.Root = n, filepath.Join(o.Out, fmt.Sprintf("n-%d", n))
	if err := os.RemoveAll(g.Root); err != nil {
		return f, err
	}
	l, err := Generate(g)
	if err != nil {
		return f, err
	}
	if !o.Keep {
		defer func() { // the log stays, the KBs and the throwaway home go
			for _, p := range []string{l.Data, l.Home, filepath.Join(l.Root, "remotes"), l.Config} {
				os.RemoveAll(p)
			}
		}()
	}
	progress(fmt.Sprintf("n=%d: starting the server", n))
	srv, err := d.start(ctx, o, l)
	if err != nil {
		return f, err
	}
	defer srv.Stop()
	f.FirstAnswer, f.Ready = srv.Timings.FirstAnswer, srv.Timings.Ready
	sam := &Sampler{PID: srv.PID}
	sam.Start(ctx)
	defer sam.Stop()
	c := &Client{Base: srv.Base, Token: srv.Token}

	d.wait(ctx, o.WaitEarly)
	if f.HealthEarly, err = measureHealth(ctx, c, o.Warm); err != nil {
		return f, err
	}
	progress(fmt.Sprintf("n=%d: initialize and the managed block", n))
	plain, err := c.Initialize(ctx, false)
	if err != nil {
		return f, err
	}
	prov, err := c.Initialize(ctx, true)
	if err != nil {
		return f, err
	}
	tl, err := c.ToolsList(ctx)
	if err != nil {
		return f, err
	}
	f.InitBytes, f.InitResponseBytes, f.InitProvBytes, f.ToolsListBytes = plain.Instructions, plain.Response, prov.Instructions, tl.Bytes
	f.ManagedBlockBytes, f.ManagedBlockNote = d.managedBlock(ctx, o, l, srv)

	progress(fmt.Sprintf("n=%d: waiting for the startup repairs", n))
	d.wait(ctx, o.WaitLate-o.WaitEarly)
	if f.HealthLate, err = measureHealth(ctx, c, o.Warm); err != nil {
		return f, err
	}

	progress(fmt.Sprintf("n=%d: kb_status of every KB", n))
	f.RSSBeforeKB, _, _ = readProc(srv.PID)
	rep := &Report{}
	for pass := 0; pass < 2; pass++ {
		name := []string{"first", "warm"}[pass]
		for _, kb := range l.KBs {
			r, err := c.KBStatus(ctx, kb.Name)
			if err != nil {
				return f, err
			}
			rep.Observe(name, r.Latency)
		}
		if pass == 0 {
			f.RSSAfterKB, _, _ = readProc(srv.PID)
		}
	}
	f.KBStatusFirst, f.KBStatusWarmP50 = rep.Summary("first"), rep.Summary("warm").P50
	f.PeakRSSKB, f.CPU = Peak(sam.Stop())
	if _, cpu, err := readProc(srv.PID); err == nil {
		f.CPU = cpu
	}
	return f, nil
}

// measureHealth times /health anonymous then with the token: the first call
// is the cold one, the median of the next warm ones the warm one.
func measureHealth(ctx context.Context, c *Client, warm int) (Health, error) {
	var h Health
	for _, tok := range []bool{false, true} {
		cold, err := c.Health(ctx, tok)
		if err != nil {
			return h, err
		}
		var w []time.Duration
		for i := 0; i < warm; i++ {
			d, err := c.Health(ctx, tok)
			if err != nil {
				return h, err
			}
			w = append(w, d)
		}
		sort.Slice(w, func(i, j int) bool { return w[i] < w[j] })
		if tok {
			h.TokenCold, h.TokenWarm = cold, w[len(w)/2]
		} else {
			h.AnonCold, h.AnonWarm = cold, w[len(w)/2]
		}
	}
	return h, nil
}

// hostInfo is the CPU count and the memory of this machine, in MiB (0 when
// it cannot be read).
func hostInfo() Host {
	h := Host{CPUs: runtime.NumCPU()}
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				h.MemoryMiB = kb / 1024
			}
		}
	} else if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
		b, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		h.MemoryMiB = b / (1 << 20)
	}
	return h
}
