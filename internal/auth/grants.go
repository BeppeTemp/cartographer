package auth

// Permissions granted from outside the server configuration, to a person behind
// a proxy token only: it is the one principal with an external identity.

import (
	"regexp"
	"strings"
	"unicode"
)

const maxGrantMap = 64

// grantKBRe is config.ValidateKBName's rule. auth must not import config.
var grantKBRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// GrantsFromGroups reads the group-name convention
// "<prefix><kb>[/<map>]:<r|rw>". A group that does not parse is ignored, never
// an error, and an empty prefix matches nothing.
func GrantsFromGroups(groups []string, prefix string) []Permission {
	if prefix == "" {
		return nil
	}
	var out []Permission
	for _, g := range groups {
		rest, found := strings.CutPrefix(g, prefix)
		colon := strings.LastIndexByte(rest, ':')
		if !found || colon < 0 {
			continue
		}
		kb, m, scoped := strings.Cut(rest[:colon], "/")
		var maps []string
		if scoped {
			maps = []string{m}
		}
		if perm, ok := GrantPermission(kb, rest[colon+1:], maps); ok {
			out = append(out, perm)
		}
	}
	return out
}

// GrantPermission compiles one external grant: level is exactly "r" or "rw",
// and no maps means the whole KB. ok is false, and nothing is granted, when any
// part is invalid: a bad map never falls back to the whole KB.
//
// A grant carries content access and nothing else. ReadOnlyArtifacts and
// NoSecrets are set here explicitly, never left to a default, and there is no
// journal or type selector and no DraftsOnly. An operator who wants more writes
// a static role in group_roles.
func GrantPermission(kb, level string, maps []string) (perm Permission, ok bool) {
	if !grantKBRe.MatchString(kb) || (level != "r" && level != "rw") {
		return Permission{}, false
	}
	for _, m := range maps {
		if !validGrantMap(m) {
			return Permission{}, false
		}
	}
	return Permission{
		KB: kb, Write: level == "rw", Maps: append([]string(nil), maps...),
		ReadOnlyArtifacts: true, NoSecrets: true,
	}, true
}

// validGrantMap accepts one path segment.
func validGrantMap(m string) bool {
	return m != "" && len(m) <= maxGrantMap && !strings.ContainsAny(m, "/:") && strings.IndexFunc(m, unicode.IsSpace) < 0
}
