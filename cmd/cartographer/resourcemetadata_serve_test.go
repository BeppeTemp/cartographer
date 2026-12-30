//go:build !windows

// Stops serve with a SIGTERM to its own process, as serve_listenfirst_test.go.

package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// AC-sso-metadata-5: the section is served from the start.
func TestServeStartResourceMetadata(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	buf := &lockedBuf{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cfg := config.AuthConfig{
		Mode:   "on",
		Tokens: []config.TokenSpec{{Token: adminSentinel, ID: "adm"}},
		ResourceMetadata: &config.ResourceMetadataSpec{
			PublicURL:            "https://kb.example.com",
			AuthorizationServers: []string{"https://login.example.com/realms/staff"},
		},
	}
	done := make(chan struct{})
	go func() {
		serveHTTP(addr, func(func(string)) kbBootstrap { return kbBootstrap{} }, cfg, nil, false, nil, nil, nil, config.TLSConfig{})
		close(done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})
	deadline := time.Now().Add(gitxtest.Deadline(5 * time.Second))
	for {
		resp, err := http.Get("http://" + addr + "/.well-known/oauth-protected-resource/mcp/routed")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if !strings.Contains(string(body), `"resource":"https://kb.example.com/mcp/routed"`) {
					t.Errorf("document = %s", body)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve never answered the document: %v\n%s", err, buf.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(buf.String(), "log in at 1 authorization server(s) for https://kb.example.com;") {
		t.Errorf("start log:\n%s", buf.String())
	}
}
