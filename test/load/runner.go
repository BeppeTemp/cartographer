package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// Timings are the two instants of a startup, since the process started.
type Timings struct {
	FirstAnswer time.Duration // first /health answer with status ok (it may say bootstrapping)
	Ready       time.Duration // first /ready 200
}

// Runner starts the built binary on a generated config and waits for it. The
// harness never builds: the binary is the maintainer's `make build`.
type Runner struct {
	Bin     string
	Args    []string // default: serve --config <Config>
	Config  string
	Home    string
	LogPath string
	Base    string // http://127.0.0.1:port
	Token   string

	PollEvery time.Duration // default 100 ms

	cmd     *exec.Cmd
	exited  chan struct{} // closed when the process has exited
	waitErr error
	started time.Time
	HTTP    *http.Client
}

// fallbackPath is the one fixed PATH the server gets, so it can run git: the
// environment is built, never inherited.
const fallbackPath = "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin"

// Environment is the whole environment of the server: the throwaway HOME and a
// fixed PATH. Nothing is inherited, so no CARTOGRAPHER_* variable and not the
// real home can reach it.
func Environment(home string) []string {
	env := []string{"HOME=" + home, "PATH=" + fallbackPath}
	if runtime.GOOS == "windows" {
		env = append(env, "USERPROFILE="+home, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return env
}

// Start launches the process, its output going to LogPath (kept).
func (r *Runner) Start() error {
	log, err := os.Create(r.LogPath)
	if err != nil {
		return err
	}
	args := r.Args
	if args == nil {
		args = []string{"serve", "--config", r.Config}
	}
	cmd := exec.Command(r.Bin, args...)
	cmd.Env = Environment(r.Home)
	cmd.Stdout, cmd.Stderr = log, log
	r.started = time.Now()
	if err := cmd.Start(); err != nil {
		log.Close()
		return fmt.Errorf("cannot start %s: %w (log: %s)", r.Bin, err, r.LogPath)
	}
	r.cmd, r.exited = cmd, make(chan struct{})
	go func() {
		r.waitErr = cmd.Wait()
		log.Close()
		close(r.exited)
	}()
	return nil
}

// PID is the process id, 0 before Start.
func (r *Runner) PID() int {
	if r.cmd == nil {
		return 0
	}
	return r.cmd.Process.Pid
}

// WaitReady polls /health (anonymous) until it answers ok, then /ready until
// it is 200, recording both instants. A process that exits first is an error
// naming the log.
func (r *Runner) WaitReady(ctx context.Context) (Timings, error) {
	if r.started.IsZero() {
		r.started = time.Now()
	}
	every := r.PollEvery
	if every <= 0 {
		every = 100 * time.Millisecond
	}
	hc := r.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	var t Timings
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if t.FirstAnswer == 0 && r.probe(ctx, hc, "/health", true) {
			t.FirstAnswer = time.Since(r.started)
		}
		if t.FirstAnswer != 0 && r.probe(ctx, hc, "/ready", false) {
			t.Ready = time.Since(r.started)
			return t, nil
		}
		select {
		case <-ctx.Done():
			return t, fmt.Errorf("server not ready: %w (log: %s)", ctx.Err(), r.LogPath)
		case <-r.exited:
			return t, fmt.Errorf("server exited before it was ready: %v (log: %s)", r.waitErr, r.LogPath)
		case <-tick.C:
		}
	}
}

// probe is one GET; with wantOK it also requires {"status":"ok"}.
func (r *Runner) probe(ctx context.Context, hc *http.Client, path string, wantOK bool) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.Base+path, nil)
	if err != nil {
		return false
	}
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	if !wantOK {
		return true
	}
	var b struct {
		Status string `json:"status"`
	}
	return json.NewDecoder(resp.Body).Decode(&b) == nil && b.Status == "ok"
}

// Stop sends SIGTERM to the process this runner started (kill on Windows or
// after 30 s) and waits for it.
func (r *Runner) Stop() error {
	if r.cmd == nil {
		return nil
	}
	select {
	case <-r.exited:
		return nil
	default:
	}
	if runtime.GOOS == "windows" {
		_ = r.cmd.Process.Kill()
	} else {
		_ = r.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-r.exited:
	case <-time.After(30 * time.Second):
		_ = r.cmd.Process.Kill()
		<-r.exited
	}
	return nil
}
