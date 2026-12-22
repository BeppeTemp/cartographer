package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// maxQuotedName bounds an argument name the caller sent, in an answer.
const maxQuotedName = 64

// boundName cuts a name the caller sent to maxQuotedName runes.
func boundName(s string) string {
	if r := []rune(s); len(r) > maxQuotedName {
		return string(r[:maxQuotedName]) + "..."
	}
	return s
}

// quoteName is boundName in quotes, with control and non-ASCII characters
// escaped: the name in a refusal is exactly what the caller sent.
func quoteName(s string) string { return strconv.QuoteToASCII(boundName(s)) }

type argumentSchema struct {
	Type       any                        `json:"type"`
	Required   []string                   `json:"required"`
	Properties map[string]*argumentSchema `json:"properties"`
	Items      *argumentSchema            `json:"items"`
}

// neededArguments are the arguments the authorization of an exact or multi
// resource call reads: top names those of the argument object, list the
// top-level list it judges and item the fields of each of its elements.
func neededArguments(tool, class string, given map[string]json.RawMessage) (top []string, list string, item []string) {
	switch tool {
	case "concept_batch":
		return nil, "operations", []string{"id"}
	case "import_session":
		if stringField(given, "action") == "add" {
			return nil, "operations", []string{"id"}
		}
	case "concept_move":
		var moves []json.RawMessage
		_ = json.Unmarshal(given["moves"], &moves)
		if len(moves) > 0 || (given["moves"] != nil && given["source_id"] == nil && given["target_id"] == nil) {
			return nil, "moves", []string{"source_id", "target_id"}
		}
		return []string{"source_id", "target_id"}, "", nil
	case "concept_transfer":
		return nil, "moves", []string{"source_id"}
	case "supersede":
		return []string{"source_id", "target_id"}, "", nil
	case "concept_archive":
		return []string{"id"}, "", nil
	case "concept_new":
		return []string{"id", "template"}, "", nil
	case "concept_merge":
		return []string{"satellite_id"}, "", nil
	default:
		if class == resourceExact {
			return []string{exactIDField(tool)}, "", nil
		}
	}
	return nil, "", nil
}

// namedArgumentError replaces a denial that a wrong argument caused with a
// bad_arguments answer that names the argument. The caller of this function has
// checked that the grant covers the whole KB for this kind of call: such a
// caller has nothing outside its scope to learn about. A scoped caller keeps
// the closed answer, except a writer whose operation list is empty (installPolicy,
// #2936): that call names no page, so its faults, sibling arguments included,
// say nothing about one. It never lets a call through: it only words the refusal.
func namedArgumentError(t *Tool, class string, args json.RawMessage, denial error) error {
	if t == nil {
		return denial
	}
	switch msg := denial.Error(); {
	case msg == genericNotFound,
		strings.HasPrefix(msg, "forbidden: "+denyOutsideScope+":"),
		strings.HasPrefix(msg, "forbidden: "+denyMissingID+":"),
		strings.HasPrefix(msg, "forbidden: "+denyBadArguments+":"),
		strings.HasPrefix(msg, "forbidden: "+denyTemplateUnusable+":"):
	default:
		return denial
	}
	if fault := argumentFault(t, class, args); fault != "" {
		return deny(denyBadArguments, fault)
	}
	return denial
}

// argumentFault says what is wrong with the arguments of a call, naming the
// argument, or "" when their shape is sound or they are not valid JSON.
func argumentFault(t *Tool, class string, args json.RawMessage) string {
	if !json.Valid(args) {
		return ""
	}
	var given map[string]json.RawMessage
	if json.Unmarshal(args, &given) != nil {
		return fmt.Sprintf("the arguments of tool %s must be an object, not %s", t.Name, jsonKind(args))
	}
	var schema argumentSchema
	if json.Unmarshal(t.InputSchema, &schema) != nil {
		return ""
	}
	if unknown, props := unknownArguments(t, args); len(unknown) > 0 {
		for i := range unknown {
			unknown[i] = boundName(unknown[i])
		}
		return fmt.Sprintf("unknown argument(s) %s for tool %s", strings.Join(unknown, ", "), t.Name) + didYouMean(unknown, props)
	}
	names := make([]string, 0, len(given))
	for n := range given {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if fault := typeFault(t.Name, n, schema.Properties[n], given[n]); fault != "" {
			return fault
		}
	}
	top, list, item := neededArguments(t.Name, class, given)
	if list != "" {
		var elements []json.RawMessage
		if raw, ok := given[list]; ok && !isNull(raw) {
			if json.Unmarshal(raw, &elements) != nil {
				return fmt.Sprintf("argument %s of tool %s must be an array, not %s", list, t.Name, jsonKind(raw))
			}
			if len(elements) == 0 {
				return fmt.Sprintf("argument %s of tool %s is an empty list", list, t.Name)
			}
		}
		top = append(top, list)
	}
	if fault := presenceFault(t.Name, "", given, schema.Required, top); fault != "" {
		return fault
	}
	if list == "" {
		return ""
	}
	var itemRequired []string
	if s := schema.Properties[list]; s != nil && s.Items != nil {
		itemRequired = s.Items.Required
	}
	var elements []json.RawMessage
	_ = json.Unmarshal(given[list], &elements)
	for i, raw := range elements {
		at := fmt.Sprintf("%s[%d]", list, i)
		var fields map[string]json.RawMessage
		if isNull(raw) {
			return fmt.Sprintf("argument %s of tool %s is null", at, t.Name)
		}
		if json.Unmarshal(raw, &fields) != nil {
			return fmt.Sprintf("argument %s of tool %s must be an object, not %s", at, t.Name, jsonKind(raw))
		}
		if fault := presenceFault(t.Name, at+".", fields, itemRequired, item); fault != "" {
			return fault
		}
	}
	return ""
}

// typeFault checks a value against the type its schema declares, and the
// elements of a list against that of its items. A null is presenceFault's.
func typeFault(tool, name string, s *argumentSchema, raw json.RawMessage) string {
	if s == nil || isNull(raw) {
		return ""
	}
	want, _ := s.Type.(string)
	got := jsonKind(raw)
	if want != "" && got != withArticle(want) && !(want == "integer" && got == "a number") {
		return fmt.Sprintf("argument %s of tool %s must be %s, not %s", name, tool, withArticle(want), got)
	}
	var elements []json.RawMessage
	if s.Items == nil || json.Unmarshal(raw, &elements) != nil {
		return ""
	}
	for i, e := range elements {
		at := fmt.Sprintf("%s[%d]", name, i)
		if isNull(e) {
			return fmt.Sprintf("argument %s of tool %s is null", at, tool)
		}
		if fault := typeFault(tool, at, s.Items, e); fault != "" {
			return fault
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(e, &fields) != nil {
			continue
		}
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if fault := typeFault(tool, at+"."+k, s.Items.Properties[k], fields[k]); fault != "" {
				return fault
			}
		}
	}
	return ""
}

// presenceFault reports the first of: absent arguments, null ones (both among
// the required and the needed), and a needed id that is empty or no string.
func presenceFault(tool, prefix string, given map[string]json.RawMessage, required, needed []string) string {
	all := slices.Concat(required, needed)
	slices.Sort(all)
	var missing, null []string
	for _, n := range slices.Compact(all) {
		switch raw, ok := given[n]; {
		case !ok:
			missing = append(missing, prefix+n)
		case isNull(raw):
			null = append(null, prefix+n)
		}
	}
	switch {
	case len(missing) > 0:
		return fmt.Sprintf("missing argument(s) %s for tool %s", strings.Join(missing, ", "), tool)
	case len(null) > 0:
		return fmt.Sprintf("argument(s) %s of tool %s must not be null", strings.Join(null, ", "), tool)
	}
	for _, n := range needed {
		var v string
		switch raw := given[n]; {
		case raw[0] == '[': // a list, judged by its length
		case json.Unmarshal(raw, &v) != nil:
			return fmt.Sprintf("argument %s of tool %s must be a string, not %s", prefix+n, tool, jsonKind(raw))
		case v == "":
			return fmt.Sprintf("argument %s of tool %s is empty", prefix+n, tool)
		}
	}
	return ""
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

func jsonKind(raw json.RawMessage) string {
	switch t := bytes.TrimSpace(raw); {
	case len(t) == 0 || string(t) == "null":
		return "null"
	case t[0] == '{':
		return "an object"
	case t[0] == '[':
		return "an array"
	case t[0] == '"':
		return "a string"
	case t[0] == 't' || t[0] == 'f':
		return "a boolean"
	}
	return "a number"
}

func withArticle(kind string) string {
	if kind == "object" || kind == "array" || kind == "integer" {
		return "an " + kind
	}
	return "a " + kind
}
