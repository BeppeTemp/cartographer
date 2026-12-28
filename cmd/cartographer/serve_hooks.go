package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/audit"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/hooks"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// serverHooks is the registry of the hooks wired in the server config, built
// once at start. Empty when the config has no hooks: the points that consult it
// are then no-ops and the server behaves as without hooks.
var serverHooks *hooks.Registry

// serverBlockingSinks are the audit_sink hooks in blocking mode, for the KB
// servers (nil: none).
var serverBlockingSinks []*hooks.Sink

// serverIdentityHook is the identity point built from serverHooks (nil: none).
var serverIdentityHook auth.IdentityHook

// serverGrantsHook is the grants point built from serverHooks (nil: none).
var serverGrantsHook auth.GrantsHook

// buildServerHooks builds the registry or refuses the start, naming the hook.
// A hook is active only when the operator's entry AND an approved plugin exist:
// approved means pinned by digest in plugins and loaded for the server side.
// hooks.Options.Approved answers only that: the point is checked here against
// the list the manifest declares under components.server.hooks. A plugin that
// lists other points stops the start; one with no list only warns, for one
// release (D100034).
func buildServerHooks(cfg *config.Config, plugins []*core.Plugin) (*hooks.Registry, error) {
	if len(cfg.Hooks) == 0 {
		return nil, nil
	}
	dir := cfg.CredentialsPath()
	if dir == "" {
		return nil, fmt.Errorf("config: hooks: a folder session has no credentials directory to read the hook credentials from (set credentials_dir)")
	}
	loaded := map[string]*core.Plugin{}
	for _, p := range plugins {
		loaded[p.Manifest.Name] = p
	}
	// A plugin that is not loaded keeps the message of hooks.NewRegistry.
	for _, h := range cfg.Hooks {
		p := loaded[h.Plugin]
		if p == nil {
			continue
		}
		switch points := p.Manifest.Components[core.SideServer].Hooks; {
		case points == nil:
			log.Printf("warning: hook %s: plugin %s declares no hooks list under components.server; a later release will refuse to start without it: add hooks: [%s] there, set cartographer: \">=0.34.0\", then vendor the plugin again and pin the new digest", h.Name, h.Plugin, configuredPoints(cfg.Hooks, h.Plugin))
		case !slices.Contains(points, h.Point):
			return nil, fmt.Errorf("config: hooks: hook %q: plugin %q does not implement point %q: its manifest lists %s", h.Name, h.Plugin, h.Point, strings.Join(points, ", "))
		}
	}
	identity := hookNames(cfg.Hooks, hooks.PointIdentity)
	if n := len(identity); n > 1 {
		return nil, fmt.Errorf("config: hooks: %d identity hooks (%s): at most one serves the point", n, strings.Join(identity, ", "))
	}
	if len(identity) == 1 && cfg.Auth.ProxyIdentity == nil {
		return nil, fmt.Errorf("config: hooks: an identity hook needs auth.proxy_identity (it names the user behind a trusted proxy)")
	}
	grants := hookNames(cfg.Hooks, hooks.PointGrants)
	if n := len(grants); n > 1 {
		return nil, fmt.Errorf("config: hooks: %d grants hooks (%s): at most one serves the point", n, strings.Join(grants, ", "))
	}
	if len(grants) == 1 && cfg.Auth.ProxyIdentity == nil {
		return nil, fmt.Errorf("config: hooks: a grants hook needs auth.proxy_identity (it grants to the person behind a trusted proxy)")
	}
	return hooks.NewRegistry(cfg.Hooks, hooks.Options{
		CredentialsDir: dir,
		Approved:       func(plugin, _ string) bool { return loaded[plugin] != nil },
	})
}

// hookNames are the names of the entries on a point, in the order of the file.
func hookNames(entries []hooks.Hook, point string) []string {
	var out []string
	for _, h := range entries {
		if h.Point == point {
			out = append(out, h.Name)
		}
	}
	return out
}

// configuredPoints are the points the config wires to the plugin. The advice
// names them all: a list with one of them only would stop the next start.
func configuredPoints(entries []hooks.Hook, plugin string) string {
	var out []string
	for _, h := range entries {
		if h.Plugin == plugin && !slices.Contains(out, h.Point) {
			out = append(out, h.Point)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// logServerHooks says one line per hook, never a URL's query or a credential.
func logServerHooks(r *hooks.Registry) {
	for _, m := range r.Metrics() {
		h, _ := r.Hook(m.Name)
		log.Printf("hook %s: %s, %s, %s, timeout %s", h.Name, h.Point, h.Mode, h.FailurePolicy, h.Timeout)
	}
}

// startAuditSinks starts one delivery goroutine per audit_sink hook, reading
// the audit chain from the cursor each keeps beside the log, and records the
// blocking ones for the KB servers. The returned stop ends them, each after one
// last delivery attempt bounded by hooks.SinkStopFlush. A sink without an
// audit log refuses the start: it would deliver nothing, silently.
func startAuditSinks(reg *hooks.Registry, l *audit.Log, logPath string) (stop func(), err error) {
	list := reg.ForPoint(hooks.PointAuditSink)
	if len(list) == 0 {
		return func() {}, nil
	}
	if l == nil {
		return nil, fmt.Errorf("config: hooks: %q is an audit_sink, but this server keeps no audit log", list[0].Name)
	}
	src := func(cursor string, limit int) ([]hooks.SinkEvent, bool, error) {
		es, gap, err := l.EventsAfter(cursor, limit)
		out := make([]hooks.SinkEvent, 0, len(es))
		for _, e := range es {
			b, mErr := json.Marshal(e)
			if mErr != nil {
				return nil, false, mErr
			}
			out = append(out, hooks.SinkEvent{Hash: e.Hash, Entry: b})
		}
		return out, gap, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	serverBlockingSinks = nil
	for _, h := range list {
		sk, err := reg.NewSink(h.Name, src, l.Wake(), filepath.Dir(logPath))
		if err != nil {
			cancel()
			return nil, err
		}
		if h.Blocking {
			serverBlockingSinks = append(serverBlockingSinks, sk)
			log.Printf("hook %s: blocking audit sink: every call waits up to %s for it", h.Name, h.Timeout)
		}
		wg.Add(1)
		go func() { defer wg.Done(); sk.Run(ctx) }()
	}
	return func() { cancel(); wg.Wait() }, nil
}
