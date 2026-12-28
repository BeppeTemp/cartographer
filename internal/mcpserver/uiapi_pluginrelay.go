package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/componentproto"
	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// The relay: a plugin's Atlas page (D2793) has no network and no credential, so
// the Atlas makes its calls (D100000). POST /plugins/<plugin>/call
// runs one tool of that plugin, registered atlas=True and read-only, through the
// KB server's own callTool as the signed-in caller: authorization, the write veto,
// the audit pair, the scope and the pin's permissions are the ones of an MCP call.
//
// It is the one POST of the UI API and is deliberately not an entry of apiRoutes
// (read-only by construction, serveAPI answers 405 to any other method): it is a
// single branch of handleUIAPI, and every other POST keeps that 405.

const (
	// RelayHeader is the custom header the relay requires: a cross-site form or
	// a no-cors request cannot set it.
	RelayHeader = "X-Cartographer-Relay"

	relayMaxBody   = 64 << 10 // the request body
	relayMaxResult = 1 << 20  // the result text (starcore.MaxResultBytes, which mcpserver does not link)
	relayMaxError  = 4 << 10  // the error text handed back

	relayTooLarge = "the tool's result is too large"

	codeOriginNotAllowed = "origin_not_allowed"
	codeRelayHeader      = "relay_header_required"
	codeCrossSite        = "cross_site"
	codeNotAtlasCallable = "not_atlas_callable"
	codeResultTooLarge   = "result_too_large"
)

// relayKinds is the explicit admit list of token kinds the relay takes: a
// person's token (the zero kind loads as human). A kind added to auth is closed
// here until someone admits it on purpose; the auth-off local principal is let
// through separately (relayAdmits).
func relayKinds() []auth.Kind { return []auth.Kind{auth.KindHuman} }

// relayAdmits reports whether the principal may use the relay: not a token bound
// to a plugin, and a kind of relayKinds (or the local principal).
func relayAdmits(p auth.Principal) bool {
	if strings.HasPrefix(p.ID, auth.PluginPrefix) {
		return false
	}
	if p.Local {
		return true
	}
	for _, k := range relayKinds() {
		if p.Kind == k || (p.Kind == "" && k == auth.KindHuman) {
			return true
		}
	}
	return false
}

// relayPlugin returns the plugin of a relay path (<prefix>/plugins/<plugin>/call).
func relayPlugin(path string) (string, bool) {
	rest := strings.Trim(strings.TrimPrefix(path, UIAPIPrefix), "/")
	segs := strings.Split(rest, "/")
	if len(segs) == 3 && segs[0] == "plugins" && segs[1] != "" && segs[2] == "call" {
		return segs[1], true
	}
	return "", false
}

// relayCallKey marks the call of a plugin page: the page decodes the result, so
// no notice is appended to it.
type relayCallKey struct{}

type uiPluginCallRequest struct {
	KB   string          `json:"kb"`
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

func relayRefuse(w http.ResponseWriter, status int, code, msg string) {
	writeUIError(w, status, code, msg, "")
}

// uiPluginCall is POST /plugins/<plugin>/call. The order of the checks is fixed:
// method, headers, token kind, body, served page, KB, tool, then atlas and read-only.
func (m *MultiKBServer) uiPluginCall(w http.ResponseWriter, r *http.Request, plugin string) {
	ms := m.setFor(r.Context())
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		relayRefuse(w, http.StatusMethodNotAllowed, uiCodeMethodNotAllow, "this route takes POST")
		return
	}
	// OriginGuard lets a request with no Origin through (a non-browser client);
	// this route is for the Atlas alone, so it asks for one, equal to the Host.
	if origin := r.Header.Get("Origin"); origin == "" || origin == "null" || !originAllowed(origin, r.Host) {
		relayRefuse(w, http.StatusForbidden, codeOriginNotAllowed, "origin not allowed")
		return
	}
	if v := r.Header.Get("Sec-Fetch-Site"); v != "" && v != "same-origin" {
		relayRefuse(w, http.StatusForbidden, codeCrossSite, "cross-site request")
		return
	}
	if r.Header.Get(RelayHeader) != "1" {
		relayRefuse(w, http.StatusForbidden, codeRelayHeader, RelayHeader+": 1 is required")
		return
	}
	if !requireJSON(w, r) {
		return
	}
	if !relayAdmits(auth.PrincipalFromContext(r.Context())) {
		relayRefuse(w, http.StatusForbidden, componentproto.CodeWrongTokenKind, "this route takes a person's token")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, relayMaxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		relayRefuse(w, http.StatusRequestEntityTooLarge, uiCodeInvalidRequest, "request body too large")
		return
	}
	var req uiPluginCallRequest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err != nil || dec.Decode(&req) != nil || dec.More() || req.KB == "" || req.Tool == "" || !relayArgsOK(req.Args) {
		relayRefuse(w, http.StatusBadRequest, uiCodeInvalidRequest, `body must be {"kb": ..., "tool": ..., "args": {...}}`)
		return
	}
	// One answer for a plugin without a page, a KB the caller does not see and a
	// tool the plugin does not register there: no oracle.
	srv, ok := ms.servers[req.KB]
	if m.pages.pages[plugin] == nil || !ok || srv.kbRef == nil || !uiKBVisible(r.Context(), srv.kbRef) {
		writeUINotFound(w)
		return
	}
	// The registered tool's own Plugin, never a name prefix: core.ToolName maps
	// "-" to "_", so two plugins can share a prefix.
	served := core.ToolName(plugin, req.Tool)
	srv.mu.Lock()
	t := srv.tools[served]
	var tool Tool
	if t != nil {
		tool = *t
	}
	srv.mu.Unlock()
	if t == nil || tool.Plugin != plugin {
		writeUINotFound(w)
		return
	}
	if !tool.Atlas || !tool.ReadOnly {
		relayRefuse(w, http.StatusForbidden, codeNotAtlasCallable, "this tool is not callable from the plugin's page")
		return
	}
	args := req.Args
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	// The page gets the tool's result alone (relayCallKey).
	ctx, cancel := context.WithCancel(context.WithValue(r.Context(), relayCallKey{}, true))
	defer cancel()
	var stream *relayStream
	if acceptsRelayStream(r.Header) {
		if stream = newRelayStream(w, cancel); stream != nil {
			ctx = core.WithPageSink(ctx, stream)
		}
	}
	res := srv.callTool(ctx, served, args)
	var text strings.Builder
	for _, b := range res.Content {
		text.WriteString(b.Text)
	}
	if stream != nil && stream.close() {
		stream.finish(res, text.String())
		return
	}
	switch {
	case res.IsError:
		writeUIJSON(w, http.StatusOK, map[string]string{"error": cutUTF8(text.String(), relayMaxError)})
	case text.Len() > relayMaxResult:
		relayRefuse(w, http.StatusRequestEntityTooLarge, codeResultTooLarge, relayTooLarge)
	default:
		writeUIJSON(w, http.StatusOK, map[string]string{"result": text.String()})
	}
}

// relayArgsOK: args is absent or a JSON object.
func relayArgsOK(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(raw, &obj) == nil && obj != nil
}

// cutUTF8 cuts s to at most n bytes, never inside a rune.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[:len(s)-1]
	}
	return s
}
