package client

import (
	"fmt"
	"slices"
	"strings"
)

// kbArgName reports whether an argument key names a KB or a list of KBs. The
// server decodes keys without regard to case, so the comparison does too.
func kbArgName(key string) bool {
	k := strings.ToLower(key)
	return k == "kb" || k == "kbs" || strings.HasSuffix(k, "_kb") || strings.HasSuffix(k, "_kbs")
}

// CheckKBArgs walks tool arguments and refuses a KB-naming key (kb, kbs, any
// key ending in _kb or _kbs, at any depth, in any case) whose value is not a
// KB of allowed (every element of a list, for a plural key) or is not text.
// With top set, the top-level "kb" key is left to the caller. A KB named
// inside a free-form value is not an argument key: the server's ?kbs= set
// holds that.
func CheckKBArgs(v any, allowed []string, top bool) error {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if !kbArgName(k) {
				if err := CheckKBArgs(val, allowed, false); err != nil {
					return err
				}
				continue
			}
			if top && k == "kb" {
				continue
			}
			names, ok := val.([]any)
			if !ok {
				names = []any{val}
			}
			for _, n := range names {
				name, isText := n.(string)
				if !isText || !slices.Contains(allowed, name) {
					return fmt.Errorf("argument %s names a KB that is not one of the KBs this client serves", k)
				}
			}
		}
	case []any:
		for _, e := range x {
			if err := CheckKBArgs(e, allowed, false); err != nil {
				return err
			}
		}
	case []map[string]any:
		for _, e := range x {
			if err := CheckKBArgs(e, allowed, false); err != nil {
				return err
			}
		}
	}
	return nil
}
