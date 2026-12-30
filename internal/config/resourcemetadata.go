package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxAuthorizationServers = 8
	// maxScopesBytes keeps the WWW-Authenticate header far below the 4 KB many
	// proxies allow for all the headers of an answer.
	maxScopesBytes = 1024
)

// publicURLRe is the whole written form of public_url: scheme, host (or a
// bracketed IPv6 address, no zone) and an optional port, nothing else.
var publicURLRe = regexp.MustCompile(`^(https?)://(\[[0-9a-f:.]+\]|[a-z0-9._-]+)(?::([1-9][0-9]{0,4}))?$`)

// validateResourceMetadata judges auth.resource_metadata; nil is valid. No
// error prints a value: a credential pasted by mistake must not reach the log.
//
// TRAP: net/url accepts a quote, "<" and ">" in a host and hides a lone final
// "#", and these values go into a header and a document as written. So the
// written text is checked, not only the parsed address.
func validateResourceMetadata(m *ResourceMetadataSpec) error {
	if m == nil {
		return nil
	}
	if !validPublicURL(m.PublicURL) {
		return fmt.Errorf("resource_metadata: public_url must be https://host[:port] in lower case, with no path, no final slash and no default port")
	}
	if len(m.AuthorizationServers) == 0 {
		return fmt.Errorf("resource_metadata: authorization_servers needs at least one address")
	}
	if len(m.AuthorizationServers) > maxAuthorizationServers {
		return fmt.Errorf("resource_metadata: authorization_servers has more than %d addresses", maxAuthorizationServers)
	}
	for i, s := range m.AuthorizationServers {
		if !validAuthorizationServer(s) {
			return fmt.Errorf("resource_metadata: authorization_servers[%d] must be an https address with no user, no query and no fragment", i)
		}
	}
	for i, s := range m.ScopesSupported {
		if !validScopeToken(s) {
			return fmt.Errorf("resource_metadata: scopes_supported[%d] is not a valid scope", i)
		}
	}
	if len(strings.Join(m.ScopesSupported, " ")) > maxScopesBytes {
		return fmt.Errorf("resource_metadata: scopes_supported is over %d bytes in all", maxScopesBytes)
	}
	return nil
}

func validPublicURL(s string) bool {
	m := publicURLRe.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	scheme, host, port := m[1], m[2], m[3]
	if strings.HasPrefix(host, "[") {
		a, err := netip.ParseAddr(strings.Trim(host, "[]"))
		if err != nil || !a.Is6() || a.Is4In6() || a.String() != strings.Trim(host, "[]") {
			return false
		}
		host = a.String()
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n > 65535 || (scheme == "https" && n == 443) || (scheme == "http" && n == 80) {
			return false
		}
	}
	return scheme == "https" || loopbackHost(host)
}

func validAuthorizationServer(s string) bool {
	for _, c := range []byte(s) {
		if c <= ' ' || c > '~' || strings.IndexByte(`?#"\<>`, c) >= 0 {
			return false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loopbackHost(u.Hostname()))
}

// loopbackHost is the one case http is accepted in, for a trial. host has no
// brackets.
func loopbackHost(host string) bool {
	if host == "localhost" || host == "::1" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Is4() && a.IsLoopback()
}

// validScopeToken is the scope-token of RFC 6750: visible ASCII without the
// quote and the backslash.
func validScopeToken(s string) bool {
	for _, c := range []byte(s) {
		if c <= ' ' || c > '~' || c == '"' || c == '\\' {
			return false
		}
	}
	return s != ""
}
