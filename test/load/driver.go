package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const routedPath = "/mcp/routed"

// Client is a small JSON-RPC 2.0 client of the server's routed MCP endpoint.
type Client struct {
	Base  string // http://127.0.0.1:port
	Token string
	HTTP  *http.Client

	id atomic.Int64
}

// Reply is one answer: the whole body size, the time it took and the
// JSON-RPC result (or error).
type Reply struct {
	Status  int
	Bytes   int
	Latency time.Duration
	Result  json.RawMessage
	Error   *RPCError
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Scenario is what a phase runs against a started server: it drives the
// client and writes latencies into the report. Phase B adds a mixed-load
// scenario here without touching the client.
type Scenario func(ctx context.Context, c *Client, rep *Report) error

// Post sends one JSON-RPC request to endpoint (a path with its query) and
// reads the answer, whether it is a JSON body or a one-event SSE stream.
func (c *Client) Post(ctx context.Context, endpoint, method string, params any) (Reply, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id.Add(1), "method": method, "params": params})
	if err != nil {
		return Reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+endpoint, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	t0 := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	rep := Reply{Status: resp.StatusCode, Bytes: len(raw), Latency: time.Since(t0)}
	if err != nil {
		return rep, err
	}
	if resp.StatusCode != http.StatusOK {
		return rep, fmt.Errorf("%s %s: HTTP %d: %.200s", method, endpoint, resp.StatusCode, raw)
	}
	payload := raw
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		payload = sseData(raw)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		return rep, fmt.Errorf("%s: unreadable answer: %w", method, err)
	}
	rep.Result, rep.Error = env.Result, env.Error
	if env.Error != nil {
		return rep, fmt.Errorf("%s: JSON-RPC error %d: %s", method, env.Error.Code, env.Error.Message)
	}
	return rep, nil
}

// sseData returns the data of the first event of an SSE body.
func sseData(raw []byte) []byte {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<28)
	var out []byte
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
			out = append(out, strings.TrimPrefix(v, " ")...)
		} else if sc.Text() == "" && len(out) > 0 {
			break
		}
	}
	return out
}

// InitSizes is what an initialize answer weighs.
type InitSizes struct {
	Instructions int // bytes of result.instructions
	Response     int // bytes of the whole HTTP body
	Latency      time.Duration
}

// Initialize sends initialize on the routed endpoint, with or without
// ?provisioned=1, and measures its instructions.
func (c *Client) Initialize(ctx context.Context, provisioned bool) (InitSizes, error) {
	ep := routedPath
	if provisioned {
		ep += "?provisioned=1"
	}
	rep, err := c.Post(ctx, ep, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "load-harness", "version": "0"},
	})
	if err != nil {
		return InitSizes{Response: rep.Bytes}, err
	}
	var res struct {
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(rep.Result, &res); err != nil {
		return InitSizes{Response: rep.Bytes}, err
	}
	return InitSizes{Instructions: len(res.Instructions), Response: rep.Bytes, Latency: rep.Latency}, nil
}

// ToolsList sends tools/list on the routed endpoint.
func (c *Client) ToolsList(ctx context.Context) (Reply, error) {
	return c.Post(ctx, routedPath, "tools/list", map[string]any{})
}

// CallTool sends tools/call. A tool that answers isError is an error.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (Reply, error) {
	rep, err := c.Post(ctx, routedPath, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return rep, err
	}
	var res struct {
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(rep.Result, &res) == nil && res.IsError {
		return rep, fmt.Errorf("tool %s answered isError: %.200s", name, rep.Result)
	}
	return rep, nil
}

// KBStatus calls kb_status on one KB.
func (c *Client) KBStatus(ctx context.Context, kb string) (Reply, error) {
	return c.CallTool(ctx, "kb_status", map[string]any{"kb": kb})
}

// Search calls search on one KB.
func (c *Client) Search(ctx context.Context, kb, query string) (Reply, error) {
	return c.CallTool(ctx, "search", map[string]any{"kb": kb, "query": query})
}

// ConceptRead calls concept_read on one KB.
func (c *Client) ConceptRead(ctx context.Context, kb, id string) (Reply, error) {
	return c.CallTool(ctx, "concept_read", map[string]any{"kb": kb, "id": id})
}

// Health times one GET /health, anonymous or with the bearer token (the token
// path is the slow one: it computes the capabilities of every KB).
func (c *Client) Health(ctx context.Context, withToken bool) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/health", nil)
	if err != nil {
		return 0, err
	}
	if withToken && c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Minute}
	}
	t0 := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return 0, err
	}
	d := time.Since(t0)
	if resp.StatusCode != http.StatusOK {
		return d, fmt.Errorf("/health: HTTP %d", resp.StatusCode)
	}
	return d, nil
}
