package mcpserver

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// freeFormArguments are the arguments whose value is the caller's data: below
// them, two keys that differ only in case are two keys.
var freeFormArguments = map[string]bool{
	"frontmatter": true, "frontmatter_append": true, "frontmatter_remove": true,
	"vars": true, "required_fields": true, "field_values": true, "value_synonyms": true,
}

func denyAmbiguous(key string) error {
	return deny(denyBadArguments, "a key given twice in an object is refused, and an argument name is written in lower case: "+quoteName(key))
}

type argumentFrame struct {
	object bool
	// exact: the argument object and the objects of its top-level lists, whose
	// keys are written in lower case. free: inside a freeFormArguments value.
	exact, free bool
	wantKey     bool
	key         string // the last key read, in an object
	seen        map[string]bool
}

// unambiguousArguments reports whether no object of the arguments of a call, at
// any depth, holds a key twice. In the argument object, and in the objects of
// its top-level lists, a key is also written in lower case ASCII; in the other
// objects outside free-form data two keys differing only in case count as the
// same key. Arguments that are not valid JSON are the handler's to report.
// When ok is false, refused is the key that may not stand there.
func unambiguousArguments(args json.RawMessage) (refused string, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber() // a number is skipped, never parsed
	var stack []argumentFrame
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", true
		}
		if n := len(stack); n > 0 && stack[n-1].wantKey {
			if key, ok := tok.(string); ok {
				if !stack[n-1].add(key) {
					return key, false
				}
				continue
			}
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			f := argumentFrame{object: tok == json.Delim('{')}
			f.wantKey = f.object
			if n := len(stack); n == 0 {
				f.exact = f.object
			} else {
				parent := stack[n-1]
				f.free = parent.free || parent.object && freeFormArguments[parent.key]
				// An object that is an element of a top-level list.
				f.exact = f.object && n == 2 && stack[0].object && !parent.object
			}
			stack = append(stack, f)
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
		// A value ended.
		n := len(stack)
		if n == 0 {
			return "", true
		}
		stack[n-1].wantKey = stack[n-1].object
	}
}

// add records a key of the object and reports whether it may stand there.
func (f *argumentFrame) add(key string) bool {
	same := key
	switch {
	case f.exact:
		if !core.IsArgumentName(key) {
			return false
		}
	case !f.free:
		same = strings.Map(foldRune, key)
	}
	if f.seen[same] {
		return false
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	f.seen[same] = true
	f.key, f.wantKey = key, false
	return true
}

// foldRune is the representative of r's Unicode case-folding orbit.
func foldRune(r rune) rune {
	lowest := r
	for x := unicode.SimpleFold(r); x != r; x = unicode.SimpleFold(x) {
		lowest = min(lowest, x)
	}
	return lowest
}
