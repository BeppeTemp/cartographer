//go:build !windows

// The test stops serve with a SIGTERM to its own process (syscall.Kill), which
// Windows has no equivalent of.

package main

import (
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

func getJSON(t *testing.T, url string) (int, map[string]interface{}) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

// TestServeHTTPListensBeforeBootstrap: the port answers /health while the KBs
// are still being cloned (D348); /mcp is a retryable 503 until the bootstrap
// ends, then /ready flips and /health loses its bootstrapping fields.
func TestServeHTTPListensBeforeBootstrap(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("shuts the server down with SIGTERM")
	}
	tmp := t.TempDir()
	remote := bareRemoteWithKB(t, tmp)
	dataDir := filepath.Join(tmp, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	release := make(chan struct{})
	cloning := make(chan struct{})
	boot := func(phase func(string)) kbBootstrap {
		phase("cloning")
		close(cloning)
		<-release
		dest, err := ensureClonedKB(remote, "kb-a", dataDir, "")
		if err != nil {
			t.Errorf("ensureClonedKB: %v", err)
			return kbBootstrap{}
		}
		k, err := kb.Open(dest)
		if err != nil {
			t.Errorf("kb.Open: %v", err)
			return kbBootstrap{}
		}
		return kbBootstrap{
			kbs:             []*kb.KB{k},
			names:           []string{"kb-a"},
			artifactSigners: make([]ed25519.PrivateKey, 1),
			sqlIdxs:         map[string]*sqlindex.Index{},
		}
	}
	done := make(chan struct{})
	go func() {
		serveHTTP(addr, boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, nil, config.TLSConfig{})
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})

	base := "http://" + addr
	// serveHTTP starts Serve and boot in two goroutines: /health answers with
	// an empty phase until boot has called phase("cloning"). Wait for that
	// signal before polling, or a loaded host answers first and the phase
	// assertion below loses the race (#2791).
	select {
	case <-cloning:
	case <-time.After(gitxtest.Deadline(5 * time.Second)):
		t.Fatal("the bootstrap never reached the cloning phase")
	}
	deadline := time.Now().Add(gitxtest.Deadline(5 * time.Second))
	var code int
	var health map[string]interface{}
	for {
		resp, err := http.Get(base + "/health")
		if err == nil {
			resp.Body.Close()
			code, health = getJSON(t, base+"/health")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("port never answered while bootstrapping: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code != 200 || health["status"] != "ok" || health["bootstrapping"] != true || health["phase"] != "cloning" {
		t.Fatalf("/health while bootstrapping = %d %v", code, health)
	}
	resp, err := http.Post(base+"/mcp", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Errorf("/mcp while bootstrapping = %d retry-after %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	close(release)
	for deadline := time.Now().Add(gitxtest.Deadline(10 * time.Second)); ; {
		code, _ := getJSON(t, base+"/ready")
		if code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("/ready never became 200")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, health = getJSON(t, base+"/health")
	if _, has := health["bootstrapping"]; has {
		t.Errorf("/health still carries bootstrapping after bootstrap: %v", health)
	}
}

// A second serve on a taken port returns the bind error before the bootstrap
// starts: nothing is cloned, committed or indexed first.
func TestServeHTTPBindFailureBeforeBootstrap(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	booted := make(chan struct{}, 1)
	boot := func(phase func(string)) kbBootstrap {
		booted <- struct{}{}
		return kbBootstrap{}
	}
	if err := serveHTTP(ln.Addr().String(), boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, nil, config.TLSConfig{}); err == nil {
		t.Fatal("serveHTTP on a taken port returned nil")
	}
	select {
	case <-booted:
		t.Error("the bootstrap ran although the port was taken")
	case <-time.After(100 * time.Millisecond):
	}
}

// serve returns only after its bootstrap has: a caller that removes the data
// directory the bootstrap clones into (a test's TempDir) must not race it (#2646).
func TestServeHTTPWaitsForBootstrapOnShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var bootReturned atomic.Bool
	boot := func(phase func(string)) kbBootstrap {
		close(entered)
		<-release
		bootReturned.Store(true)
		return kbBootstrap{}
	}
	done := make(chan struct{})
	var returnedAfterBoot atomic.Bool
	go func() {
		serveHTTP(addr, boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, nil, config.TLSConfig{})
		returnedAfterBoot.Store(bootReturned.Load())
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	select {
	case <-entered:
	case <-time.After(gitxtest.Deadline(5 * time.Second)):
		t.Fatal("the bootstrap never started")
	}
	// Give serveHTTP time to install its signal handler before the signal.
	time.Sleep(200 * time.Millisecond)
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	time.Sleep(300 * time.Millisecond)
	close(release)
	waitServeDone(t, done, true)
	if !returnedAfterBoot.Load() {
		t.Error("serveHTTP returned before its bootstrap did")
	}
}

// A bootstrap that outlives the shutdown budget does not hold serve up: it
// returns after shutdownBackgroundTimeout, whatever the bootstrap does (#2646).
func TestServeHTTPShutdownBudgetBoundsTheBootstrapWait(t *testing.T) {
	old := shutdownBackgroundTimeout
	shutdownBackgroundTimeout = 300 * time.Millisecond
	t.Cleanup(func() { shutdownBackgroundTimeout = old })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	boot := func(phase func(string)) kbBootstrap {
		close(entered)
		<-release
		return kbBootstrap{}
	}
	t.Cleanup(func() { close(release) })
	done := make(chan struct{})
	go func() {
		serveHTTP(addr, boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, nil, config.TLSConfig{})
		close(done)
	}()
	<-entered
	time.Sleep(200 * time.Millisecond)
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(gitxtest.Deadline(5 * time.Second)):
		t.Fatal("serveHTTP stayed blocked on a bootstrap that never ends")
	}
}
