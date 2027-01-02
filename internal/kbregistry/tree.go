package kbregistry

// The rules for the addresses of a tree of KBs (`contains`, D2582). `contains`
// is text written by whoever writes the parent KB: these decide which of its
// addresses are in the root's group, and what is handed to git for each.

import (
	"net"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// TreeRoot is what every address of a tree is judged against. The group is
// always the root's: no KB of the tree can widen it.
type TreeRoot struct {
	scheme, user, host, port string
	scp                      bool
	// group is the key prefix of the root's group, "" when it has none.
	group string
}

// TreeChild is the judgement on one item of `contains`.
type TreeChild struct {
	// Tries are the addresses to contact, in order, all in the root's group.
	// Empty: the KB is outside the group, or Refused.
	Tries []string
	// Address is the first of Tries; for a KB outside the group the declared
	// one; for a refused one only its redacted form, for display.
	Address string
	// Key is the RemoteKey of Address, "" when Refused.
	Key     string
	Refused bool
}

// NewTreeRoot refuses the addresses RemoteKey refuses. A local root has no
// group, and neither has one whose path is one segment.
func NewTreeRoot(address string) (TreeRoot, error) {
	key, err := RemoteKey(address)
	if err != nil {
		return TreeRoot{}, err
	}
	var r TreeRoot
	var p string
	r.scheme, r.user, r.host, r.port, p, r.scp = remoteParts(address)
	local := r.scheme == "file" || filepath.IsAbs(address) || strings.HasPrefix(address, "/")
	if !local && r.host != "" && strings.Contains(strings.Trim(p, "/"), "/") {
		r.group = key[:strings.LastIndex(key, "/")+1]
	}
	return r, nil
}

func (r TreeRoot) inGroup(key string) bool { return r.group != "" && strings.HasPrefix(key, r.group) }

// Child judges the remote of one item of `contains`, as written. A child of the
// root's host is tried first in the root's own form, then as declared if
// declared as a URL, never over a clear-text scheme the root does not use. The
// key judged is that of the address about to be contacted, never that of the
// declared text alone.
func (r TreeRoot) Child(raw string) TreeChild {
	declared := raw
	scheme, _, host, port, p, _ := remoteParts(raw)
	if scheme == "" {
		declared = "https://" + raw
		scheme, _, host, port, p, _ = remoteParts(declared)
	}
	key, err := RemoteKey(declared)
	if err != nil || gitx.ValidateRemote(declared) != nil {
		return TreeChild{Address: gitx.RedactRemoteURL(raw), Refused: true}
	}
	// A user in an http(s) URL is a credential: it never reaches the network.
	if u, err := url.Parse(declared); err == nil && (scheme == "http" || scheme == "https") && u.User != nil {
		u.User = nil
		declared = u.String()
	}
	out := TreeChild{Address: declared, Key: key}
	// An explicit default port says nothing, unless the root names another.
	defaultPort := r.port == "" && port == defaultPorts[scheme]
	if r.group == "" || host != r.host || (port != "" && port != r.port && !defaultPort) {
		return out
	}
	candidates := []string{r.rootForm(strings.TrimSuffix(p, "/"))}
	clearText := (scheme == "http" || scheme == "git") && scheme != r.scheme
	if strings.Contains(raw, ":") && !clearText && declared != candidates[0] {
		candidates = append(candidates, declared)
	}
	for _, c := range candidates {
		k, err := RemoteKey(c)
		if err != nil || !r.inGroup(k) || gitx.ValidateRemote(c) != nil {
			continue
		}
		if len(out.Tries) == 0 {
			out.Address, out.Key = c, k
		}
		out.Tries = append(out.Tries, c)
	}
	return out
}

// rootForm writes the repository at p the way the root's address is written.
func (r TreeRoot) rootForm(p string) string {
	if r.scp {
		if r.user != "" {
			return r.user + "@" + r.host + ":" + p
		}
		return r.host + ":" + p
	}
	u := url.URL{Scheme: r.scheme, Host: r.host, Path: "/" + p}
	if r.port != "" {
		u.Host = net.JoinHostPort(r.host, r.port)
	}
	// A user in an http(s) address is a credential, not carried to a child.
	if r.scheme == "ssh" && r.user != "" {
		u.User = url.User(r.user)
	}
	return u.String()
}

// HTTPOrigin is the scheme, host and port of an http(s) address, "" for another.
func HTTPOrigin(address string) string {
	scheme, _, host, port, _, _ := remoteParts(address)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if port == "" {
		port = defaultPorts[scheme]
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// remoteParts splits an address into its scheme ("ssh" for the scp-like form,
// "" for a bare host/owner/name), user, host, port and path.
func remoteParts(raw string) (scheme, user, host, port, p string, scp bool) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		return strings.ToLower(u.Scheme), u.User.Username(), strings.ToLower(u.Hostname()), u.Port(), strings.TrimPrefix(u.Path, "/"), false
	}
	if before, after, ok := strings.Cut(raw, ":"); ok && !strings.Contains(before, "/") && !filepath.IsAbs(raw) {
		if u, h, ok := strings.Cut(before, "@"); ok {
			return "ssh", u, strings.ToLower(h), "", after, true
		}
		return "ssh", "", strings.ToLower(before), "", after, true
	}
	host, p, _ = strings.Cut(raw, "/")
	return "", "", strings.ToLower(host), "", p, false
}
