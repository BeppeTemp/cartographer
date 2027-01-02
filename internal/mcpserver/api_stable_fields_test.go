package mcpserver

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The stable tier promises that a release never removes, renames or retypes a
// field of a stable body (docs/api.md §What each tier promises). The generated
// schema follows the Go types, so a field dropped from a type regenerates the
// document and every other contract test stays green. This test pins the field
// keys and JSON types of every stable route in a golden file.
//
// The golden holds one line per `<route pattern>\t<path>\t<type>`: the path is
// `$` for the body and `.key`, `.*` (the values of a map) or `[]` (an array
// element) below it, an event of a stream is `$event:<name>` in place of `$`,
// and a nullable field's type ends in `|null`. `-update` only appends the lines
// the schema has and the golden lacks: a removal or a retype is an edit by hand,
// which shows in review.
const apiStableFieldsGolden = "testdata/api_stable_fields.txt"

// stableFieldLines derives the pinned lines of every stable route from the
// response schemas of the generated document: key "<route>\t<path>", value the
// type.
func stableFieldLines(t *testing.T) map[string]string {
	t.Helper()
	doc := loadOpenAPI(t)
	schemas := doc["components"].(jsonObj)["schemas"].(jsonObj)
	out := map[string]string{}
	for _, rt := range apiRoutes {
		if rt.Tier != tierStable {
			continue
		}
		op, _ := docPaths(doc)[routePath(rt)].(jsonObj)["get"].(jsonObj)
		if op == nil {
			t.Errorf("stable route %s is not in the document", rt.Pattern)
			continue
		}
		content, _ := op["responses"].(jsonObj)["200"].(jsonObj)["content"].(jsonObj)
		before := len(out)
		add := func(root string, sch any) {
			walkStableSchema(schemas, sch, root, nil, func(path, typ string) { out[rt.Pattern+"\t"+path] = typ })
		}
		if js, ok := content["application/json"].(jsonObj); ok {
			add("$", js["schema"])
		}
		if es, ok := content["text/event-stream"].(jsonObj); ok {
			events, _ := es["x-events"].(jsonObj)
			for name, sch := range events { // a stream without typed events has no lines: the check below fails it
				add("$event:"+name, sch)
			}
		}
		if len(out) == before {
			t.Errorf("stable route %s has no typed body in the document: its fields cannot be pinned", rt.Pattern)
		}
	}
	return out
}

// walkStableSchema calls emit with the path and JSON type of the schema and of
// everything below it. seen holds the $refs being expanded, which cuts a
// recursive type.
func walkStableSchema(schemas jsonObj, sch any, path string, seen []string, emit func(path, typ string)) {
	s, _ := sch.(jsonObj)
	if ref, ok := s["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		for _, r := range seen {
			if r == name {
				emit(path, "object")
				return
			}
		}
		walkStableSchema(schemas, schemas[name], path, append(seen, name), emit)
		return
	}
	typ, _ := s["type"].(string)
	if list, ok := s["type"].([]any); ok { // ["array","null"]: a nullable field
		var names []string
		for _, e := range list {
			if n, _ := e.(string); n != "null" {
				names = append(names, n)
			}
		}
		typ = strings.Join(names, "/") + "|null"
	}
	if typ == "" {
		typ = "any"
	}
	emit(path, typ)
	switch strings.TrimSuffix(typ, "|null") {
	case "array":
		walkStableSchema(schemas, s["items"], path+"[]", seen, emit)
	case "object":
		props, _ := s["properties"].(jsonObj)
		for k, v := range props {
			walkStableSchema(schemas, v, path+"."+k, seen, emit)
		}
		if extra, ok := s["additionalProperties"].(jsonObj); ok {
			walkStableSchema(schemas, extra, path+".*", seen, emit)
		}
	}
}

// readStableGolden returns the golden's lines in file order, comments and blank
// lines left out.
func readStableGolden(t *testing.T) (keys []string, types map[string]string) {
	t.Helper()
	f, err := os.Open(filepath.FromSlash(apiStableFieldsGolden))
	if err != nil {
		if os.IsNotExist(err) && *updateGolden {
			return nil, map[string]string{}
		}
		t.Fatalf("%s: %v; run the test with -update to create it", apiStableFieldsGolden, err)
	}
	defer f.Close()
	types = map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			t.Fatalf("%s:%d: want <route>\\t<path>\\t<type>, got %q", apiStableFieldsGolden, n, line)
		}
		key := parts[0] + "\t" + parts[1]
		if _, dup := types[key]; dup {
			t.Fatalf("%s:%d: %q is listed twice", apiStableFieldsGolden, n, key)
		}
		keys = append(keys, key)
		types[key] = parts[2]
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return keys, types
}

// AC-K103-10: the pinned list holds last_token, tokens and tokens[] of /changes
// and of the changes event.
func TestAPIContract_StableFieldsArePinned(t *testing.T) {
	derived := stableFieldLines(t)
	keys, golden := readStableGolden(t)

	for _, key := range keys {
		route, path, _ := strings.Cut(key, "\t")
		got, ok := derived[key]
		switch {
		case !ok:
			t.Errorf("%s: the field %s is gone: a stable field was removed, renamed or retyped: that is a new API version (docs/api.md §What each tier promises)", route, path)
		case got != golden[key]:
			t.Errorf("%s: the field %s is %s, the golden pins %s: a stable field was removed, renamed or retyped: that is a new API version (docs/api.md §What each tier promises)", route, path, got, golden[key])
		}
	}

	var added []string
	for key := range derived {
		if _, ok := golden[key]; !ok {
			added = append(added, key)
		}
	}
	sort.Strings(added)
	if len(added) == 0 {
		return
	}
	if !*updateGolden {
		for _, key := range added {
			route, path, _ := strings.Cut(key, "\t")
			t.Errorf("%s: the field %s (%s) is not in %s: run `go test ./internal/mcpserver -run TestAPIContract_StableFieldsArePinned -args -update` to append it", route, path, derived[key], apiStableFieldsGolden)
		}
		return
	}
	var sb strings.Builder
	if len(keys) == 0 {
		sb.WriteString("# The fields of the stable /api/v1 routes: <route>\\t<path>\\t<JSON type> (TestAPIContract_StableFieldsArePinned).\n" +
			"# A release never removes, renames or retypes one (docs/api.md). The test appends new lines with -update;\n" +
			"# a removal or a retype is an edit by hand, which shows in review.\n")
	}
	for _, key := range added {
		route, path, _ := strings.Cut(key, "\t")
		fmt.Fprintf(&sb, "%s\t%s\t%s\n", route, path, derived[key])
	}
	f, err := os.OpenFile(filepath.FromSlash(apiStableFieldsGolden), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(sb.String()); err != nil {
		t.Fatal(err)
	}
	t.Logf("appended %d line(s) to %s", len(added), apiStableFieldsGolden)
}
