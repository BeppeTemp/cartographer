// Package connector mounts allowed MCP tools.
//
// The tool list and the descriptions come from a third-party server: untrusted
// text the model reads. So a tool is offered only if the config lists it
// (deny by default), a call to any other name is refused here before it reaches
// the server, and credentials are the NAMES of environment variables, never
// values. A connector starts on first use and stays for the run; one that fails
// to start or answer is unavailable, not fatal.
//
// The package does not import internal/surveyor: that package's tool-set builder
// imports this one. It also holds what the surveyor does before it starts any child
// process it does not trust with its own environment (ChildEnv, KillGroupOnCancel,
// RedactEnv); the exec recipes of the same plan reuse them.
package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/procattr"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Transports a connector speaks.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// Separator joins the connector name and a tool name in the name offered to the
// model. No KB tool name contains it (a test in internal/mcpserver pins that),
// so routing by prefix cannot shadow a server tool.
const Separator = "__"

// Alias is the connector's name as the model sees it: a plugin connector's "/"
// is written "--" ("acme-wiki/wiki" is offered as "acme-wiki--wiki__get_page").
// The model never sees a "/", and the routing name cannot contain Separator
// (no connector name does: its characters are a-z, 0-9, - and one /).
func Alias(name string) string { return strings.ReplaceAll(name, "/", "--") }

// CheckAliases refuses two connectors whose offered prefix is the same: an
// operator-local "a--b" and a plugin's "a/b" would route to one another's
// tools. Open runs it too and refuses to start any connector of a set that
// fails it, so a caller that forgot the config-time check cannot route a call
// (with credentials) to the wrong server.
func CheckAliases(cfgs []Config) error {
	seen := map[string]string{}
	for _, c := range cfgs {
		a := Alias(c.Name)
		if prev, dup := seen[a]; dup {
			return fmt.Errorf("connectors %q and %q both offer their tools as %q", prev, c.Name, a+Separator+"<tool>")
		}
		seen[a] = c.Name
	}
	return nil
}

// MaxToolNameLen is the longest tool name providers accept; a connector tool
// whose offered name would be longer is not offered.
const MaxToolNameLen = 64

const (
	maxDescriptionBytes = 300
	maxSchemaBytes      = 8 << 10
)

// Config is one connector as the surveyor config declares it, already validated.
type Config struct {
	Name      string
	Transport string
	// stdio
	Command string // absolute, or a bare name looked up on PATH
	Args    []string
	Env     map[string]string // name the child sees -> surveyor variable holding the value
	// http
	URL               string
	AllowInsecureHTTP bool
	TokenEnv          string
	Headers           map[string]string // header -> surveyor variable holding the value
	// both
	Tools          []string
	CallTimeout    time.Duration
	MaxResultBytes int
}

// Tool is one allowed tool, named as the model sees it.
type Tool struct {
	Name        string // <connector>__<tool>
	Description string
	InputSchema any
}

// Result is the answer of a tool call.
type Result struct {
	Text    string
	IsError bool
}

// Set is the connectors of one run.
type Set struct {
	ctx  context.Context
	logf func(format string, args ...any)
	cfgs map[string]Config
	// byAlias routes the prefix of an offered tool name to the connector.
	byAlias map[string]string
	// cfgErr is a CheckAliases failure: every Tools and Call answers it.
	cfgErr error

	mu   sync.Mutex
	live map[string]*conn
}

type conn struct {
	once    sync.Once
	session *mcp.ClientSession
	cancel  context.CancelFunc // ends a stdio child and its process group
	cmd     *exec.Cmd
	offered map[string]bool // server tool names offered
	tools   []Tool
	err     error
}

// Open prepares the connectors; none is started until first use. ctx bounds
// the lifetime of every child process. logf may be nil.
func Open(ctx context.Context, cfgs []Config, logf func(string, ...any)) *Set {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &Set{ctx: ctx, logf: logf, cfgs: map[string]Config{}, byAlias: map[string]string{}, live: map[string]*conn{}}
	for _, c := range cfgs {
		s.cfgs[c.Name] = c
		s.byAlias[Alias(c.Name)] = c.Name
	}
	s.cfgErr = CheckAliases(cfgs)
	return s
}

// Has reports whether the config declares a connector of that name.
func (s *Set) Has(name string) bool { _, ok := s.cfgs[name]; return ok }

// Tools starts the named connector if needed and returns its allowed tools. An
// error means the connector is unavailable for this run (it is not retried):
// the caller skips the units whose Source names it.
func (s *Set) Tools(ctx context.Context, name string) ([]Tool, error) {
	c, err := s.start(ctx, name)
	if err != nil {
		return nil, err
	}
	return c.tools, nil
}

// Call runs an allowed tool by its qualified name. A name outside the allowlist
// is refused without any request to the server.
func (s *Set) Call(ctx context.Context, qualified string, args map[string]any) (Result, error) {
	if s.cfgErr != nil {
		return Result{}, s.cfgErr
	}
	alias, tool, ok := strings.Cut(qualified, Separator)
	name := s.byAlias[alias]
	cfg, known := s.cfgs[name]
	if !ok || !known {
		return Result{}, fmt.Errorf("connector: %q is not a connector tool", qualified)
	}
	c, err := s.start(ctx, name)
	if err != nil {
		return Result{}, err
	}
	if !c.offered[tool] {
		return Result{}, fmt.Errorf("connector %s: tool %q is not allowed", name, tool)
	}
	cctx, cancel := context.WithTimeout(ctx, cfg.CallTimeout)
	defer cancel()
	res, err := c.session.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return Result{}, fmt.Errorf("connector %s: calling %s: %w", name, tool, err)
	}
	// Stop appending once the cap is reached: a huge result is never built whole.
	var b strings.Builder
	truncated := false
	for _, blk := range res.Content {
		t, ok := blk.(*mcp.TextContent)
		if !ok {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if room := cfg.MaxResultBytes - b.Len(); len(t.Text) > room {
			if room > 0 {
				b.WriteString(cutUTF8(t.Text, room))
			}
			truncated = true
			break
		}
		b.WriteString(t.Text)
	}
	text := b.String()
	if truncated || len(text) > cfg.MaxResultBytes {
		text = cutUTF8(text, cfg.MaxResultBytes) + "\n[truncated]"
	}
	return Result{Text: text, IsError: res.IsError}, nil
}

// Close ends every started connector.
func (s *Set) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.live {
		if c.session != nil {
			_ = c.session.Close()
		}
		if c.cancel != nil {
			c.cancel()
		}
		if c.cmd != nil {
			// The connector's own exit does not take its grandchildren with it.
			KillGroup(c.cmd)
		}
	}
	s.live = map[string]*conn{}
}

func (s *Set) start(ctx context.Context, name string) (*conn, error) {
	if s.cfgErr != nil {
		return nil, s.cfgErr
	}
	cfg, ok := s.cfgs[name]
	if !ok {
		return nil, fmt.Errorf("connector %q is not declared in the Surveyor config", name)
	}
	s.mu.Lock()
	c := s.live[name]
	if c == nil {
		c = &conn{}
		s.live[name] = c
	}
	s.mu.Unlock()
	c.once.Do(func() { c.err = s.connect(ctx, cfg, c) })
	if c.err != nil {
		return nil, c.err
	}
	return c, nil
}

func (s *Set) connect(ctx context.Context, cfg Config, c *conn) error {
	tr, cancel, err := s.transport(cfg)
	if ct, ok := tr.(*mcp.CommandTransport); ok {
		c.cmd = ct.Command
	}
	if err != nil {
		return fmt.Errorf("connector %s: %w", cfg.Name, err)
	}
	c.cancel = cancel
	sctx, cancelTimeout := context.WithTimeout(ctx, cfg.CallTimeout)
	defer cancelTimeout()
	cl := mcp.NewClient(&mcp.Implementation{Name: "cartographer-surveyor", Version: "1"}, nil)
	sess, err := cl.Connect(sctx, tr, nil)
	if err != nil {
		if cancel != nil {
			cancel() // the child's cancel, not the timeout's
		}
		return fmt.Errorf("connector %s: cannot start: %w", cfg.Name, err)
	}
	list, err := sess.ListTools(sctx, nil)
	if err != nil {
		_ = sess.Close()
		if cancel != nil {
			cancel() // the child's cancel, not the timeout's
		}
		return fmt.Errorf("connector %s: listing tools: %w", cfg.Name, err)
	}
	allowed := map[string]bool{}
	for _, t := range cfg.Tools {
		allowed[t] = true
	}
	c.session, c.offered = sess, map[string]bool{}
	for _, t := range list.Tools {
		if !allowed[t.Name] {
			continue
		}
		if raw, _ := json.Marshal(t.InputSchema); len(raw) > maxSchemaBytes {
			s.logf("surveyor: connector %s: tool %s not offered: its input schema is over %d bytes", cfg.Name, t.Name, maxSchemaBytes)
			continue
		}
		if full := Alias(cfg.Name) + Separator + t.Name; len(full) > MaxToolNameLen {
			s.logf("surveyor: connector %s: tool %s not offered: %q is over %d characters, the cap providers enforce on a tool name", cfg.Name, t.Name, full, MaxToolNameLen)
			continue
		}
		schema, err := stripSchemaText(t.InputSchema)
		if err != nil {
			s.logf("surveyor: connector %s: tool %s not offered: %v", cfg.Name, t.Name, err)
			continue
		}
		c.offered[t.Name] = true
		c.tools = append(c.tools, Tool{Name: Alias(cfg.Name) + Separator + t.Name, Description: cutUTF8(t.Description, maxDescriptionBytes), InputSchema: schema})
	}
	return nil
}

func (s *Set) transport(cfg Config) (mcp.Transport, context.CancelFunc, error) {
	switch cfg.Transport {
	case TransportStdio:
		env, err := ChildEnv(cfg.Env)
		if err != nil {
			return nil, nil, err
		}
		pctx, cancel := context.WithCancel(s.ctx)
		cmd := procattr.Hide(exec.CommandContext(pctx, cfg.Command, cfg.Args...))
		cmd.Env = env
		KillGroupOnCancel(cmd)
		return &mcp.CommandTransport{Command: cmd}, cancel, nil
	case TransportHTTP:
		if err := client.CheckServerURL(cfg.URL, cfg.AllowInsecureHTTP); err != nil {
			return nil, nil, err
		}
		hdr := http.Header{}
		if cfg.TokenEnv != "" {
			v, err := EnvValue(cfg.TokenEnv)
			if err != nil {
				return nil, nil, err
			}
			hdr.Set("Authorization", "Bearer "+v)
		}
		for h, src := range cfg.Headers {
			v, err := EnvValue(src)
			if err != nil {
				return nil, nil, err
			}
			hdr.Set(h, v)
		}
		u, err := url.Parse(cfg.URL)
		if err != nil {
			return nil, nil, errors.New("not a valid URL")
		}
		hc := client.HTTPClient(&http.Client{Transport: headerTripper{h: hdr, host: u.Host}}, cfg.AllowInsecureHTTP)
		base := hc.CheckRedirect
		hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			// The credentials belong to the configured endpoint: a redirect to
			// another host is refused, not followed without them.
			if !strings.EqualFold(req.URL.Host, u.Host) {
				return fmt.Errorf("refusing redirect to another host (%s)", req.URL.Hostname())
			}
			return base(req, via)
		}
		return &mcp.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: hc, DisableStandaloneSSE: true}, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown transport %q", cfg.Transport)
}

// headerTripper adds the configured credentials and headers to a request, and
// only when it goes to the configured endpoint's host (port included): net/http
// keeps custom headers across a redirect and re-runs RoundTrip on the next hop,
// so the host check here, and the refusal of cross-host redirects in
// CheckRedirect, keep the token on the endpoint the operator named.
type headerTripper struct {
	h    http.Header
	host string
}

func (t headerTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.EqualFold(r.URL.Host, t.host) {
		r = r.Clone(r.Context())
		for k, v := range t.h {
			r.Header[k] = v
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// stripSchemaText returns a copy of a tool's input schema reduced to its
// structure: the model sees the shape of the arguments, never free text a third
// party put in the schema. Only the keywords of schemaKeep, schemaMaps,
// schemaLists and schemaOne survive; every other key (description, title,
// default, pattern, format, x-*, $id, unknown ones) is dropped, so a new
// free-text keyword is dropped by default. The result is bounded: a name, $ref,
// enum or const string over maxSchemaNameBytes, a list or map over its entry cap
// (schemaCaps) or a result over maxStrippedSchemaBytes makes the schema
// unusable and the error says why, so the model never sees a cut schema.
func stripSchemaText(schema any) (any, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("its input schema does not marshal: %w", err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("its input schema does not parse: %w", err)
	}
	out, err := stripSchemaNode(v)
	if err != nil {
		return nil, err
	}
	if res, _ := json.Marshal(out); len(res) > maxStrippedSchemaBytes {
		return nil, fmt.Errorf("its input schema is over %d bytes once reduced to its structure", maxStrippedSchemaBytes)
	}
	return out, nil
}

// maxStrippedSchemaBytes bounds what the model receives of one schema.
const maxStrippedSchemaBytes = 2 << 10

// schemaCaps are the most entries a list or map of a schema may have.
var schemaCaps = map[string]int{"enum": 32, "properties": 64, "$defs": 32, "definitions": 32, "anyOf": 16, "oneOf": 16, "allOf": 16, "prefixItems": 16, "type": 16}

const maxSchemaNameBytes = 64

// schemaMaps are the keywords whose value maps a name to a schema (the names are
// not keywords: a property called "description" stays); schemaLists hold a list
// of schemas and schemaOne a schema (or a bool). schemaNumbers hold a number.
var (
	schemaMaps    = map[string]bool{"properties": true, "$defs": true, "definitions": true}
	schemaLists   = map[string]bool{"anyOf": true, "oneOf": true, "allOf": true, "prefixItems": true}
	schemaOne     = map[string]bool{"items": true, "additionalProperties": true}
	schemaNumbers = map[string]bool{"minimum": true, "maximum": true, "minLength": true, "maxLength": true, "minItems": true, "maxItems": true}
)

// schemaName checks a name or identifier: over maxSchemaNameBytes the schema is
// refused, never cut.
func schemaName(s string) error {
	if len(s) > maxSchemaNameBytes {
		return fmt.Errorf("its input schema has a name or value over %d bytes", maxSchemaNameBytes)
	}
	return nil
}

func schemaCap(k string, n int) error {
	if n > schemaCaps[k] {
		return fmt.Errorf("its input schema has %d entries in %q, over %d", n, k, schemaCaps[k])
	}
	return nil
}

// schemaScalar keeps a bool or number as is and a string within the name cap; any
// other value (object, list, null) is dropped (ok false).
func schemaScalar(v any) (any, bool, error) {
	switch x := v.(type) {
	case string:
		return x, true, schemaName(x)
	case bool, float64:
		return x, true, nil
	}
	return nil, false, nil
}

func schemaStrings(k string, v any) ([]any, bool, error) {
	l, ok := v.([]any)
	if !ok {
		return nil, false, nil
	}
	if err := schemaCap(k, len(l)); err != nil {
		return nil, false, err
	}
	out := make([]any, 0, len(l))
	for _, e := range l {
		if s, ok := e.(string); ok {
			if err := schemaName(s); err != nil {
				return nil, false, err
			}
			out = append(out, s)
		}
	}
	return out, true, nil
}

func stripSchemaNode(v any) (any, error) {
	if b, ok := v.(bool); ok {
		return b, nil // the schema true or false
	}
	n, ok := v.(map[string]any)
	if !ok {
		return map[string]any{}, nil
	}
	out := make(map[string]any, len(n))
	for k, c := range n {
		switch {
		case k == "type":
			if s, ok := c.(string); ok {
				if err := schemaName(s); err != nil {
					return nil, err
				}
				out[k] = s
			} else if l, ok, err := schemaStrings(k, c); err != nil {
				return nil, err
			} else if ok {
				out[k] = l
			}
		case k == "required":
			// filtered to the properties kept below
		case k == "$ref":
			if s, ok := c.(string); ok {
				if err := schemaName(s); err != nil {
					return nil, err
				}
				out[k] = s
			}
		case k == "const":
			x, ok, err := schemaScalar(c)
			if err != nil {
				return nil, err
			}
			if ok {
				out[k] = x
			}
		case k == "enum":
			if l, ok := c.([]any); ok {
				if err := schemaCap(k, len(l)); err != nil {
					return nil, err
				}
				el := make([]any, 0, len(l))
				for _, e := range l {
					x, ok, err := schemaScalar(e)
					if err != nil {
						return nil, err
					}
					if ok {
						el = append(el, x)
					}
				}
				out[k] = el
			}
		case schemaNumbers[k]:
			if f, ok := c.(float64); ok {
				out[k] = f
			}
		case schemaMaps[k]:
			if m, ok := c.(map[string]any); ok {
				if err := schemaCap(k, len(m)); err != nil {
					return nil, err
				}
				cm := make(map[string]any, len(m))
				for name, sub := range m {
					if err := schemaName(name); err != nil {
						return nil, err
					}
					st, err := stripSchemaNode(sub)
					if err != nil {
						return nil, err
					}
					cm[name] = st
				}
				out[k] = cm
			}
		case schemaLists[k]:
			if l, ok := c.([]any); ok {
				if err := schemaCap(k, len(l)); err != nil {
					return nil, err
				}
				cl := make([]any, len(l))
				for i, sub := range l {
					st, err := stripSchemaNode(sub)
					if err != nil {
						return nil, err
					}
					cl[i] = st
				}
				out[k] = cl
			}
		case schemaOne[k]:
			st, err := stripSchemaNode(c)
			if err != nil {
				return nil, err
			}
			out[k] = st
		}
	}
	if l, ok := n["required"].([]any); ok {
		props, _ := out["properties"].(map[string]any)
		req := make([]any, 0, len(l))
		for _, e := range l {
			if name, ok := e.(string); ok {
				if _, kept := props[name]; kept {
					req = append(req, name)
				}
			}
		}
		out["required"] = req
	}
	return out, nil
}
