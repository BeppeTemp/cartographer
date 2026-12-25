package kbregistry

import (
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/repoindex"
)

type remote struct {
	scheme string // only http and git, which a prefix must name itself
	local  bool
	key    string // host[:port]/path, or the cleaned path of a local repository
}

var scpRe = regexp.MustCompile(`^(?:([^@/\s]+)@)?([^:/\s]+):(.+)$`)

var defaultPorts = map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}

// parseRemote judges segments decoded and uncleaned; its errors never echo a credential.
func parseRemote(raw string) (remote, error) {
	bad := fmt.Errorf("not a git remote the registry accepts")
	if raw == "" || strings.HasPrefix(raw, "-") || raw != strings.TrimSpace(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return remote{}, bad
	}
	// git takes what follows an "@[", anywhere, decoded or not, as the host.
	if decoded, err := url.PathUnescape(raw); strings.Contains(raw, "@[") || (err == nil && strings.Contains(decoded, "@[")) {
		return remote{}, bad
	}
	var r remote
	var path, host, port, scheme string
	switch {
	case filepath.IsAbs(raw) || strings.HasPrefix(raw, "/"):
		r.local, path = true, filepath.ToSlash(raw)
	case strings.Contains(raw, "://"):
		u, err := url.Parse(raw)
		if err != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
			return remote{}, bad
		}
		if _, pw := u.User.Password(); pw {
			return remote{}, bad
		}
		scheme, path = strings.ToLower(u.Scheme), u.Path
		host, port = u.Hostname(), u.Port()
		if strings.ContainsFunc(host, nonASCII) {
			return remote{}, bad
		}
		host = strings.ToLower(host)
		switch scheme {
		case "file":
			if u.Host != "" {
				return remote{}, bad
			}
			r.local = true
			// file:///C:/x names the path C:/x.
			if t := strings.TrimPrefix(path, "/"); filepath.VolumeName(t) != "" {
				path = t
			}
		case "https", "http", "ssh", "git":
			// git decodes ssh and git URLs first: a "%2F" would end the host there.
			authority, _, _ := strings.Cut(raw[strings.Index(raw, "://")+3:], "/")
			if strings.HasPrefix(host, "-") || ((scheme == "ssh" || scheme == "git") && strings.Contains(authority, "%")) {
				return remote{}, bad
			}
		default:
			return remote{}, bad
		}
	default:
		m := scpRe.FindStringSubmatch(raw)
		// git reads a ":path" as <helper>::<address>, a bracket as the host.
		if m == nil || strings.ContainsAny(m[1]+m[2], "[]") || strings.Contains(m[1], ":") || strings.HasPrefix(m[2], "-") || strings.ContainsFunc(m[2], nonASCII) ||
			strings.HasPrefix(m[3], ":") || strings.ContainsAny(raw, "?#") {
			return remote{}, bad
		}
		var err error
		if path, err = url.PathUnescape(m[3]); err != nil {
			return remote{}, bad
		}
	}
	segments := strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/"), "/")
	if slices.ContainsFunc(segments, func(s string) bool { return s == "" || s == "." || s == ".." }) {
		return remote{}, bad
	}
	if r.local {
		r.key = filepath.ToSlash(filepath.Clean(path))
		return r, nil
	}
	n, err := repoindex.NormalizeRemote(raw)
	if err != nil {
		return remote{}, bad
	}
	r.key = string(n)
	// NormalizeRemote drops the port and leaves an IPv6 host unbracketed.
	if port != "" && port != defaultPorts[scheme] {
		r.key = net.JoinHostPort(host, port) + strings.TrimPrefix(r.key, host)
	}
	if scheme == "http" || scheme == "git" {
		r.scheme = scheme
	}
	return r, nil
}

// nonASCII guards the lowering of a host: Go folds U+0130 to "i", git does not.
func nonASCII(r rune) bool { return r > unicode.MaxASCII }

func RemoteKey(raw string) (string, error) {
	r, err := parseRemote(raw)
	return r.key, err
}

type Remotes []remote

func ParseRemotes(raw []string) (Remotes, error) {
	var out Remotes
	for i, s := range raw {
		r, err := parseRemote(s)
		if err != nil || r.key == "/" {
			return Remotes{}, fmt.Errorf("registry.remotes[%d]: want a git URL down to a group or a repository, with no password, query or fragment", i)
		}
		out = append(out, r)
	}
	return out, nil
}

func (rs Remotes) Allows(raw string) bool {
	r, err := parseRemote(raw)
	return err == nil && slices.ContainsFunc(rs, func(p remote) bool {
		return p.local == r.local && (r.scheme == "" || r.scheme == p.scheme) &&
			(r.key == p.key || strings.HasPrefix(r.key, p.key+"/"))
	})
}
