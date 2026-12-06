package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestHelperProcess is the stand-in for the binary: the runner starts the
// test executable on it. Run normally (no "--" argument) it does nothing.
//
//	exit                       exits 3 at once
//	serve <addr> <envfile>     writes its environment, answers /health at once
//	                           and /ready 200 only 400 ms later, until SIGTERM
func TestHelperProcess(t *testing.T) {
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
		}
	}
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "exit":
		os.Exit(3)
	case "serve":
		_ = os.WriteFile(args[2], []byte(strings.Join(os.Environ(), "\n")), 0o600)
		born := time.Now()
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"ok","bootstrapping":true}`))
		})
		mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
			if time.Since(born) < 400*time.Millisecond {
				http.Error(w, `{"ready":false}`, http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"ready":true}`))
		})
		ln, err := net.Listen("tcp", args[1])
		if err != nil {
			os.Exit(4)
		}
		go http.Serve(ln, mux)
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		<-ch
		os.Exit(0)
	}
}

func helperRunner(t *testing.T, mode ...string) (*Runner, string) {
	t.Helper()
	addr, err := freeAddr()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	args := append([]string{"-test.run=^TestHelperProcess$", "--"}, mode...)
	if mode[0] == "serve" {
		args = append(args, addr, envFile)
	}
	return &Runner{Bin: os.Args[0], Args: args, Home: filepath.Join(dir, "home"),
		LogPath: filepath.Join(dir, "server.log"), Base: "http://" + addr, PollEvery: 20 * time.Millisecond}, envFile
}

// AC-load-harness-4: the runner records the instants of the first /health
// answer and of /ready 200 separately, and starts the process with an
// environment that holds HOME and nothing inherited.
func TestRunner_SeparateInstantsAndCleanEnvironment(t *testing.T) {
	t.Setenv("CARTOGRAPHER_DATA", "/should/not/leak")
	r, envFile := helperRunner(t, "serve")
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tm, err := r.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tm.FirstAnswer <= 0 || tm.Ready-tm.FirstAnswer < 150*time.Millisecond {
		t.Errorf("first answer %v and ready %v must be separate instants", tm.FirstAnswer, tm.Ready)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	// The helper's own TestMain (gitxtest.QuietGit) adds GIT_CONFIG_*; the
	// runner never passes them, so they are not part of what was inherited.
	var got []string
	for _, kv := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(kv, "GIT_CONFIG_") {
			got = append(got, kv)
		}
	}
	sort.Strings(got)
	want := Environment(r.Home)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("environment %v, want exactly %v", got, want)
	}
	if err := r.Stop(); err != nil {
		t.Error(err)
	}
}

func TestRunner_ExitedBinaryFailsWithTheLogPath(t *testing.T) {
	r, _ := helperRunner(t, "exit")
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := r.WaitReady(ctx)
	if err == nil || !strings.Contains(err.Error(), r.LogPath) {
		t.Errorf("want an error naming %s, got %v", r.LogPath, err)
	}
	if err := r.Stop(); err != nil { // an exited process stops cleanly
		t.Error(err)
	}
}

func TestRunner_MissingBinaryNamesTheLog(t *testing.T) {
	dir := t.TempDir()
	r := &Runner{Bin: filepath.Join(dir, "absent"), LogPath: filepath.Join(dir, "server.log"), Home: dir}
	if err := r.Start(); err == nil || !strings.Contains(err.Error(), r.LogPath) {
		t.Errorf("got %v", err)
	}
}

// WaitReady against a plain fake: /health answers at once, /ready 503 for the
// first calls, so the two instants differ.
func TestRunner_WaitReadyAgainstAFakeServer(t *testing.T) {
	var ready atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		if ready.Add(1) < 4 {
			http.Error(w, "", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	r := &Runner{Base: srv.URL, PollEvery: 10 * time.Millisecond, LogPath: "x.log"}
	tm, err := r.WaitReady(context.Background())
	if err != nil || tm.FirstAnswer <= 0 || tm.Ready <= tm.FirstAnswer {
		t.Errorf("got %+v, %v", tm, err)
	}
}
