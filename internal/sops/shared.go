package sops

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// KeyBinding is the age identity file a mounted KB resolves to.
type KeyBinding struct {
	KB   string
	File string // the resolved identity file
	// Default is true when the file's base name is default.age.
	Default bool
}

// SharedKey is a group of two or more KBs that open their secrets with the
// same age identity. It carries KB names only: no path, no key.
type SharedKey struct {
	KBs []string
	// Default is true when every file of the group is default.age, which is
	// legal by design (D905); otherwise distinct files hold one identity.
	Default bool
}

// IsDefaultKeyFile reports whether path names a default.age file.
func IsDefaultKeyFile(path string) bool { return filepath.Base(path) == "default.age" }

// SharedKeys groups the KBs whose identity files share any public key
// (connected components: a.age={K1} and b.age={K1,K2} are one group). A file
// whose public keys cannot be read, or that has none, is left out; a KB alone
// in its group is not returned. KBs and groups are sorted.
//
// Traps: the private key and the file paths never leave this package. The
// "# public key:" comment is trusted as written (PublicKeys), so an edited or
// stale comment hides or invents a group, acceptable for a warning. Two KBs
// whose key files differ but whose .sops.yaml rules name both recipients are
// not reported: the absence of a group is not isolation.
func SharedKeys(bindings []KeyBinding) []SharedKey {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}
	// Read each file once per call (a local map, no cache across calls): a key
	// file without the comment runs age-keygen from PATH on every PublicKeys.
	read := map[string][]string{}
	keyOwner := map[string]string{} // public key -> first KB seen with it
	byKB := map[string]KeyBinding{}
	for _, b := range bindings {
		if b.KB == "" || b.File == "" {
			continue
		}
		keys, seen := read[b.File]
		if !seen {
			keys = PublicKeys(b.File)
			read[b.File] = keys
		}
		if len(keys) == 0 {
			continue
		}
		if _, ok := parent[b.KB]; !ok {
			parent[b.KB] = b.KB
		}
		byKB[b.KB] = b
		for _, k := range keys {
			if o, ok := keyOwner[k]; ok {
				union(b.KB, o)
			} else {
				keyOwner[k] = b.KB
			}
		}
	}
	groups := map[string][]string{}
	for kb := range byKB {
		r := find(kb)
		groups[r] = append(groups[r], kb)
	}
	var out []SharedKey
	for _, kbs := range groups {
		if len(kbs) < 2 {
			continue
		}
		sort.Strings(kbs)
		def := true
		for _, kb := range kbs {
			if !byKB[kb].Default {
				def = false
			}
		}
		out = append(out, SharedKey{KBs: kbs, Default: def})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].KBs[0] < out[j].KBs[0] })
	return out
}

// Message is the one text of the start log and of doctor. Names are written
// as given: a caller that prints into a terminal escapes them.
func (s SharedKey) Message() string {
	names := strings.Join(s.KBs, ", ")
	if s.Default {
		return fmt.Sprintf("KBs %s open their secrets with default.age. That is how the credentials directory works (D905); give a KB its own <kb>.age if one key must not open the others.", names)
	}
	return fmt.Sprintf("KBs %s have their own key files but they hold the same age identity: one leaked key opens all of them. Create a new key per KB (docs/skills-services-secrets.md §Operational guidance, \"One key per KB\").", names)
}
