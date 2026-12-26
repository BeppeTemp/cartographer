//go:build !windows

// Stops serve with a SIGTERM to its own process, as serve_listenfirst_test.go.

package main

import (
	"crypto/ed25519"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// AC-kb-registry-27, AC-kb-registry-28: serveHTTP runs a pass before the gate
// opens, then follows a push within an interval.
func TestReconcileInitialPassBeforeGate(t *testing.T) {
	captureLog(t)
	cfg, root, regDir, work := newRegistryOnDisk(t)
	cfg.Registry.Interval = 50 * time.Millisecond
	remote := filepath.Join(root, "kb-p1.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	dir, _, _, err := cloneRegistryKB(config.KBSpec{Name: "kb-p1", Remote: remote}, "kb-p1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	pushEntry(t, work, "kb-p1", remoteLine(remote), "lifecycle: archived")
	if _, err := gitx.HeadSHA(dir); err != nil {
		t.Fatal(err)
	}
	previous := bootstrapContext
	t.Cleanup(func() { bootstrapContext = previous })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	boot := func(func(string)) kbBootstrap {
		bs := kbBootstrap{sqlIdxs: map[string]*sqlindex.Index{}, skipped: mcpserver.NewSkippedKBs()}
		for name, path := range map[string]string{"kb-a": regDir, "kb-p1": dir} {
			k, err := openMountedKB(path)
			if err != nil {
				t.Error(err)
				return bs
			}
			bs.kbs, bs.names = append(bs.kbs, k), append(bs.names, name)
			bs.artifactSigners = append(bs.artifactSigners, ed25519.PrivateKey(nil))
		}
		return bs
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveHTTP(addr, boot, config.AuthConfig{Mode: "off"}, nil, false, nil, nil, cfg, config.TLSConfig{})
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})

	// served reports whether /health lists kb-p1 as mounted; false until ready.
	served := func() (ready, mounted bool) {
		resp, err := http.Get("http://" + addr + "/ready")
		if err != nil {
			return false, false
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false, false
		}
		_, health := getJSON(t, "http://"+addr+"/health")
		kbs, _ := health["kbs"].([]interface{})
		for _, k := range kbs {
			if m, _ := k.(map[string]interface{}); m["name"] == "kb-p1" {
				return true, true
			}
		}
		return true, false
	}
	waitFor := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(gitxtest.Deadline(20 * time.Second)); ; time.Sleep(20 * time.Millisecond) {
			ready, mounted := served()
			if ready && mounted == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("ready %v, kb-p1 mounted %v, want %v", ready, mounted, want)
			}
		}
	}
	for deadline := time.Now().Add(gitxtest.Deadline(20 * time.Second)); ; time.Sleep(5 * time.Millisecond) {
		ready, mounted := served()
		if ready {
			if mounted {
				t.Fatal("an archived KB was served when the gate opened")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
	}
	pushEntry(t, work, "kb-p1", remoteLine(remote))
	waitFor(true)
}

// The wiring of cmdServe: the grants reach the running reloader, and are added
// after the plugin roles expand, which would drop the rules of a role taken
// from a plugin.
func TestReconcileGrantsThroughCmdServe(t *testing.T) {
	captureLog(t)
	cfg, root, _, work := newRegistryOnDisk(t)
	remote := filepath.Join(root, "kb-p1.git")
	registryGit(t, "init", "--bare", "-b", "main", remote)
	pushEntry(t, work, "kb-p1", remoteLine(remote), `grants: ["app:rw"]`)

	// cmdServe sets these for the life of the process.
	oldVersion, oldWait, oldBoot := version, registryPassWait, bootstrapContext
	oldAtlas, oldPages, oldPresets, oldTools := atlasPlugins, atlasPages, serverPresets, serverPluginTools
	oldBranding, oldHooks, oldIdentity, oldGrants := serverBranding, serverHooks, serverIdentityHook, serverGrantsHook
	t.Cleanup(func() {
		version, registryPassWait, bootstrapContext = oldVersion, oldWait, oldBoot
		atlasPlugins, atlasPages, serverPresets, serverPluginTools = oldAtlas, oldPages, oldPresets, oldTools
		serverBranding, serverHooks, serverIdentityHook, serverGrantsHook = oldBranding, oldHooks, oldIdentity, oldGrants
	})
	version = "0.29.0"
	registryPassWait = gitxtest.Deadline(time.Minute)
	for _, name := range []string{"CARTOGRAPHER_CONFIG", "CARTOGRAPHER_AUTH", "CARTOGRAPHER_TOKENS", "CARTOGRAPHER_KB", "CARTOGRAPHER_DATA", "CARTOGRAPHER_HTTP"} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	plugins, digest := vendorTree(t, serverTree("roles/editor.yaml", "description: Edit.\nrules:\n  - access: rw\n"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	const token = "tok-app-0123456789"
	conf := filepath.Join(home, "config.yaml")
	text := fmt.Sprintf(`http: %q
data: '%s'
update_check: false
registry: {kb: kb-a, remotes: ['%s']}
plugins_dir: '%s'
plugins:
  team-data: {digest: %s, enabled: true}
auth:
  mode: on
  tokens:
    - {id: app, token: %s, roles: [app]}
  roles:
    - {name: app, from: team-data/editor, kbs: [kb-a]}
`, addr, filepath.ToSlash(cfg.Data), filepath.ToSlash(root), filepath.ToSlash(plugins), digest, token)
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmdServe([]string{"--config", conf})
	}()

	// status is the answer of a tool call on a KB, 0 until the server listens.
	status := func(kbName string) int {
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/mcp/"+kbName,
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"concept_list","arguments":{}}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	// The boot gate answers 503 until the first pass of the registry is over.
	deadline := time.Now().Add(gitxtest.Deadline(20 * time.Second))
	for got := status("kb-a"); got == 0 || got == http.StatusServiceUnavailable; got = status("kb-a") {
		if time.Now().After(deadline) {
			t.Fatalf("never ready: status %d", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		waitServeDone(t, done, false)
	})
	for _, name := range []string{"kb-a", "kb-p1"} {
		if got := status(name); got != http.StatusOK {
			t.Errorf("%s: status %d, want 200", name, got)
		}
	}
}
