//go:build !windows

// Stops serve with a SIGTERM to its own process, as serve_listenfirst_test.go.

package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// serveLog starts serveHTTP on the free port with host as the listen host,
// waits until /health answers (the auth block has logged by then) and returns
// the log.
func serveLog(t *testing.T, host string, authCfg config.AuthConfig) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	buf := &lockedBuf{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	release := make(chan struct{})
	boot := func(phase func(string)) kbBootstrap {
		<-release
		return kbBootstrap{}
	}
	done := make(chan struct{})
	go func() {
		serveHTTP(host+":"+port, boot, authCfg, nil, false, nil, nil, nil, config.TLSConfig{})
		close(done)
	}()
	t.Cleanup(func() {
		close(release)
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})
	deadline := time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		resp, err := http.Get("http://127.0.0.1:" + port + "/health")
		if err == nil {
			resp.Body.Close()
			return buf.String()
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve never answered: %v\n%s", err, buf.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// AC-ops-warnings-11: the start logs the line for a public listener with auth
// on and an admin token, and not for loopback or auth.mode off.
func TestServeStartAdminExposure(t *testing.T) {
	admin := config.AuthConfig{Mode: "on", Tokens: []config.TokenSpec{{Token: adminSentinel, ID: "adm"}}}
	got := serveLog(t, "", admin)
	if !strings.Contains(got, "warning: 1 admin token(s)") || strings.Contains(got, adminSentinel) {
		t.Errorf("public listener, admin token:\n%s", got)
	}
}

func TestServeStartAdminExposureSilent(t *testing.T) {
	admin := config.AuthConfig{Mode: "on", Tokens: []config.TokenSpec{{Token: adminSentinel, ID: "adm"}}}
	if got := serveLog(t, "127.0.0.1", admin); strings.Contains(got, "admin token(s)") {
		t.Errorf("loopback listener logged the line:\n%s", got)
	}
}

func TestServeStartAdminExposureAuthOff(t *testing.T) {
	off := config.AuthConfig{Mode: "off", Tokens: []config.TokenSpec{{Token: adminSentinel, ID: "adm"}}}
	got := serveLog(t, "127.0.0.1", off)
	if strings.Contains(got, "admin token(s)") || !strings.Contains(got, "HTTP auth disabled") {
		t.Errorf("auth off:\n%s", got)
	}
}
