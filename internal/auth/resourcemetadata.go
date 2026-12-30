package auth

// Where an MCP client behind single sign-on logs in (auth.resource_metadata,
// RFC 9728, D-new-sso-metadata): the public document and the address of it in
// the 401. Nothing here validates a token of the authorization server.

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// ResourceMetadata is the compiled auth.resource_metadata section.
// config.ValidateAuthAt judged it: no value holds a quote, a backslash or a
// control character.
type ResourceMetadata struct {
	PublicURL            string
	AuthorizationServers []string
	Scopes               []string
}

func (m *ResourceMetadata) clone() *ResourceMetadata {
	if m == nil {
		return nil
	}
	return &ResourceMetadata{
		PublicURL:            m.PublicURL,
		AuthorizationServers: append([]string(nil), m.AuthorizationServers...),
		Scopes:               append([]string(nil), m.Scopes...),
	}
}

// SetResourceMetadata sets the section in force, nil for none; like the rate
// limit it lives on the store, not in the token snapshot.
func (ts *TokenStore) SetResourceMetadata(m *ResourceMetadata) *TokenStore {
	ts.resourceMeta.Store(m.clone())
	return ts
}

// ResourceMetadataConfig is the section in force, nil without one.
func (ts *TokenStore) ResourceMetadataConfig() *ResourceMetadata {
	return ts.resourceMeta.Load().clone()
}

var mcpEndpointRe = regexp.MustCompile(`^/mcp(/[A-Za-z0-9_-]{1,128})?$`)

// mcpEndpoint returns path when it is the address of an MCP endpoint, else "".
// The name follows config.ValidateKBName (auth does not import config), with a
// length. It never asks whether the KB exists: the answers would then tell a
// caller with no token which KBs are there. path is r.URL.Path, decoded, so an
// encoded quote, line break or slash fails the match.
func mcpEndpoint(path string) string {
	if mcpEndpointRe.MatchString(path) {
		return path
	}
	return ""
}

// serve answers a request for the document and reports whether it did. The
// middleware calls it before the brake on purpose: it reads no token, so it is
// no oracle about one, and it must answer a locked peer too.
func (m *ResourceMetadata) serve(w http.ResponseWriter, r *http.Request) bool {
	if m == nil {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, WellKnownProtectedResourcePath)
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return true
	}
	if rest != "" && mcpEndpoint(rest) == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return true
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		BearerMethods        []string `json:"bearer_methods_supported"`
		Scopes               []string `json:"scopes_supported,omitempty"`
	}{m.PublicURL + rest, m.AuthorizationServers, []string{"header"}, m.Scopes})
	return true
}

// challenge is the WWW-Authenticate value of a 401 on path. Only an MCP
// endpoint points to the document. No escaping is needed: the config
// validation and mcpEndpoint let no quote, backslash or control character
// through.
func (m *ResourceMetadata) challenge(path string) string {
	const realm = `Bearer realm="cartographer"`
	endpoint := mcpEndpoint(path)
	if m == nil || endpoint == "" {
		return realm
	}
	v := realm + `, resource_metadata="` + m.PublicURL + WellKnownProtectedResourcePath + endpoint + `"`
	if len(m.Scopes) > 0 {
		v += `, scope="` + strings.Join(m.Scopes, " ") + `"`
	}
	return v
}
