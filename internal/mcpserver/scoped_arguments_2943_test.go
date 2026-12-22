package mcpserver

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// treeOf is every file under root with its content.
func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// #2943: for every tool a Map-scoped token can call, a missing or mistyped
// argument gets the answer a grant of the whole KB gets, and nothing is written.
// The table is read from the registry: a new tool is covered without a row.
func TestScopedTokenHearsTheSameArgumentFault(t *testing.T) {
	t.Parallel()
	s, k := graphToolKBWithKB(t, map[string]string{"ops/alpha.md": "x\n", "hidden/beta.md": "y\n"})
	full := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}})
	narrow := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: []string{"ops"}}}})
	before := treeOf(t, k.Root)

	s.mu.Lock()
	var tools []*Tool
	for _, tool := range s.tools {
		tools = append(tools, tool)
	}
	s.mu.Unlock()

	// These need the whole KB whatever their arguments say.
	needsWholeKB := []string{"concept_move", "concept_merge", "concept_archive", "concept_transfer", "index_patch"}
	compared := 0
	for _, tool := range tools {
		if c := resourceClassForTool(tool.Name); c == resourceWhole || c == resourceKBWrite {
			continue
		}
		var schema argumentSchema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		cases := []string{`{}`, `{"no_such_argument":1}`}
		for name, p := range schema.Properties {
			wrong := `7`
			if p.Type == "integer" || p.Type == "number" {
				wrong = `"x"`
			}
			cases = append(cases, `{"`+name+`":`+wrong+`}`, `{"`+name+`":null}`, `{"`+name+`":""}`, `{"`+name+`":[]}`)
		}
		for _, args := range cases {
			want, _ := callJSON(t, s, full, tool.Name, args)
			if !strings.HasPrefix(want, "forbidden: "+denyBadArguments+":") {
				continue
			}
			got, isErr := callJSON(t, s, narrow, tool.Name, args)
			if slices.Contains(needsWholeKB, tool.Name) && strings.HasPrefix(got, "forbidden: "+denyNeedsWholeKB) {
				continue
			}
			compared++
			if !isErr || got != want {
				t.Errorf("%s %s: scoped %q, full %q", tool.Name, args, got, want)
			}
		}
	}
	if compared < 100 {
		t.Errorf("only %d answers compared", compared)
	}

	// The cases of the issue.
	for _, c := range []struct{ tool, args, want string }{
		{"concept_batch", `{}`, "missing argument(s) operations for tool concept_batch"},
		{"concept_batch", `{"operations":"x"}`, "argument operations of tool concept_batch must be an array, not a string"},
		{"concept_read", `{}`, "missing argument(s) id for tool concept_read"},
		{"concept_read", `{"id":""}`, "argument id of tool concept_read is empty"},
	} {
		if got, _ := callJSON(t, s, narrow, c.tool, c.args); got != "forbidden: bad_arguments: "+c.want {
			t.Errorf("%s %s: %q", c.tool, c.args, got)
		}
	}

	// absentS is the same KB without hidden/beta: an answer about that id
	// must be the same bytes on both.
	absentS, _ := graphToolKBWithKB(t, map[string]string{"ops/alpha.md": "x\n", "hidden/other.md": "y\n"})
	same := func(tool, args string) string {
		t.Helper()
		got, isErr := callJSON(t, s, narrow, tool, args)
		without, _ := callJSON(t, absentS, narrow, tool, args)
		if !isErr || got != without {
			t.Errorf("%s %s: page there %q, page absent %q", tool, args, got, without)
		}
		return got
	}

	// Sound arguments that reach outside the Map keep the closed answer, and
	// a page that does not exist there reads as one that does.
	for _, c := range []struct{ tool, args, want string }{
		{"concept_read", `{"id":"hidden/beta"}`, genericNotFound},
		{"concept_delete", `{"id":"hidden/beta"}`, genericNotFound},
		{"concept_batch", `{"operations":[{"op":"delete","id":"hidden/beta"}]}`, "forbidden: " + denyOutsideScope + ": an operation is outside the maps, journals or types the token grants"},
		{"supersede", `{"source_id":"hidden/beta","target_id":"ops/alpha"}`, "forbidden: " + denyOutsideScope + ": " + denyHints[denyOutsideScope]},
		{"concept_move", `{"source_id":"hidden/beta","target_id":"ops/beta","rewrite_links":false}`, "forbidden: " + denyOutsideScope + ": " + denyHints[denyOutsideScope]},
	} {
		if got := same(c.tool, c.args); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.tool, c.args, got, c.want)
		}
	}

	// A hidden id beside one fault, for every tool that takes an id.
	const hidden = `"hidden/beta"`
	idValues := map[string]string{
		"id": hidden, "concept_id": hidden, "service_id": hidden, "source_id": hidden,
		"target_id": hidden, "satellite_id": hidden,
		"moves":      `[{"source_id":"hidden/beta","target_id":"ops/beta"}]`,
		"operations": `[{"op":"delete","id":"hidden/beta"}]`,
	}
	covered := map[string]bool{}
	for _, tool := range tools {
		if c := resourceClassForTool(tool.Name); c == resourceWhole || c == resourceKBWrite {
			continue
		}
		var schema argumentSchema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: %v", tool.Name, err)
		}
		for idName, idValue := range idValues {
			if schema.Properties[idName] == nil {
				continue
			}
			covered[tool.Name] = true
			base := `{"` + idName + `":` + idValue
			same(tool.Name, base+`,"no_such_argument":1}`)
			for name, p := range schema.Properties {
				if name == idName {
					continue
				}
				wrong := `7`
				if p.Type == "integer" || p.Type == "number" {
					wrong = `"x"`
				}
				same(tool.Name, base+`,"`+name+`":`+wrong+`}`)
			}
		}
	}
	for _, tool := range []string{"concept_read", "concept_write", "concept_batch", "concept_move", "supersede", "asset_read", "service_get"} {
		if !covered[tool] {
			t.Errorf("%s: no hidden-id case", tool)
		}
	}
	same("concept_batch", `{"operations":[{"op":"delete","id":"hidden/beta"},{"op":"delete","id":7}]}`)

	// Missing and out of scope at once: still refused, and naming only what
	// the caller sent.
	got := same("concept_batch", `{"operations":[{"op":"delete","id":"hidden/beta"},{"op":"delete"}]}`)
	if want := "forbidden: bad_arguments: missing argument(s) operations[1].id for tool concept_batch"; got != want {
		t.Errorf("mixed batch: %q", got)
	}

	// No grant on the KB still hears nothing about the arguments.
	none := restrictedContext(auth.Policy{Permissions: []auth.Permission{{KB: "other", Write: true}}})
	for _, tool := range []string{"concept_read", "concept_batch"} {
		if got, _ := callJSON(t, s, none, tool, `{}`); strings.Contains(got, "argument(s)") {
			t.Errorf("%s: no grant was told %q", tool, got)
		}
	}

	after := treeOf(t, k.Root)
	if len(after) != len(before) {
		t.Errorf("files: %d, were %d", len(after), len(before))
	}
	for p, content := range before {
		if after[p] != content {
			t.Errorf("%s changed", p)
		}
	}
}
