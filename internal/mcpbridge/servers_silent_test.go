package mcpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

// A silent server that was never synced holds up neither the handshake, past its
// deadline, nor a call to another, and is not asked again right away.
func TestBridge_ConcurrentASilentServerCostsOneDeadline(t *testing.T) {
	quit := make(chan struct{})
	hung := fakeServer(t, func(_ http.ResponseWriter, r *http.Request, _ string, _ json.RawMessage) {
		select {
		case <-r.Context().Done():
		case <-quit:
		}
	})
	t.Cleanup(func() { close(quit) })
	up := fakeServer(t, func(w http.ResponseWriter, _ *http.Request, method string, id json.RawMessage) {
		reply(w, id, map[string]any{"instructions": "hello", "tools": []any{}})
	})
	br := severalServers(t, up, hung)
	view, err := br.Cfg.ForServer("two")
	if err != nil {
		t.Fatal(err)
	}
	view.ServerRoutedPath = ""
	br.Cfg.MergeServers([]*clientconfig.Config{view}, nil, nil)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	br.In, br.Out = inR, outW
	done := make(chan error, 1)
	go func() { done <- br.Run(context.Background()) }()
	out := bufio.NewScanner(outR)
	ask := func(limit time.Duration, lines ...string) {
		t.Helper()
		start := time.Now()
		for _, l := range lines {
			_, _ = io.WriteString(inW, l+"\n")
		}
		for range lines {
			if !out.Scan() {
				t.Fatal("no answer")
			}
		}
		if took := time.Since(start); took > limit {
			t.Errorf("%v took %v, over %v", lines, took, limit)
		}
	}
	call := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"search","arguments":{"kb":"alpha"}}}`
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
	time.Sleep(500 * time.Millisecond) // the silent server is being asked
	ask(3*time.Second, call)
	if !out.Scan() {
		t.Fatal("no handshake")
	}
	ask(3*time.Second, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, call)
	_ = inW.Close()
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
