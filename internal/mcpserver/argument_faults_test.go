package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

var faultCases = []struct{ tool, args, want string }{
	{"concept_move", `{"from":"a/b","to":"a/c"}`, "unknown argument(s) from, to for tool concept_move"},
	{"concept_move", `{}`, "missing argument(s) source_id, target_id for tool concept_move"},
	{"concept_move", `{"source_id":null,"target_id":"a/c"}`, "argument(s) source_id of tool concept_move must not be null"},
	{"concept_move", `{"source_id":"","target_id":"a/c"}`, "argument source_id of tool concept_move is empty"},
	{"concept_move", `{"moves":[]}`, "argument moves of tool concept_move is an empty list"},
	{"concept_move", `{"moves":[{"source_id":"a/b"}]}`, "missing argument(s) moves[0].target_id for tool concept_move"},
	{"supersede", `{"id":"a/b","by":"a/c"}`, "unknown argument(s) by, id for tool supersede"},
	{"concept_batch", `{"operations":[null]}`, "argument operations[0] of tool concept_batch is null"},
	{"concept_batch", `{"operations":[]}`, "argument operations of tool concept_batch is an empty list"},
	{"concept_batch", `{"operations":"x"}`, "argument operations of tool concept_batch must be an array, not a string"},
	{"concept_batch", `{"operations":[1]}`, "argument operations[0] of tool concept_batch must be an object, not a number"},
	{"concept_batch", `{"operations":[{"op":"delete"}]}`, "missing argument(s) operations[0].id for tool concept_batch"},
	{"concept_batch", `{}`, "missing argument(s) operations for tool concept_batch"},
	{"import_session", `{"action":"add","operations":[]}`, "argument operations of tool import_session is an empty list"},
	{"concept_read", `{}`, "missing argument(s) id for tool concept_read"},
	{"concept_read", `{"concept_id":"a/b"}`, "unknown argument(s) concept_id for tool concept_read"},
	{"concept_read", `{"id":7}`, "argument id of tool concept_read must be a string, not a number"},
	{"concept_new", `{}`, "missing argument(s) id, template for tool concept_new"},
	{"concept_archive", `{}`, "missing argument(s) id, if_match for tool concept_archive"},
}

// A grant of the whole KB hears which argument is wrong; a scoped one gets
// the bytes it got before, but for an empty operation list, which names no page
// (#2936), and neither call runs.
func TestWrongArgumentIsNamedOnlyToAWholeKBGrant(t *testing.T) {
	t.Parallel()
	k := setupTestKB(t)
	k.AuthName = "docs"
	s := New("test")
	RegisterKBTools(s, k, Deps{})
	installPolicy(s, k)
	as := func(maps ...string) context.Context {
		return auth.ContextWithPrincipal(context.Background(), auth.Principal{ID: "w", Policy: auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true, Maps: maps}}}})
	}
	for _, c := range faultCases {
		res := s.callTool(as(), c.tool, json.RawMessage(c.args))
		if want := "forbidden: bad_arguments: " + c.want; !res.IsError || !strings.HasPrefix(res.Content[0].Text, want) {
			t.Errorf("whole KB, %s %s: got %q, want %q", c.tool, c.args, res.Content[0].Text, want)
		}
		scoped := as("manutenzione")
		closed := authorizeTool(auth.PrincipalFromContext(scoped).Policy, k, "docs", c.tool, json.RawMessage(c.args))
		if closed == nil {
			continue
		}
		want := closed.Error()
		if emptyOperations(c.tool, json.RawMessage(c.args)) {
			want = "forbidden: bad_arguments: " + c.want
		}
		if res := s.callTool(scoped, c.tool, json.RawMessage(c.args)); res.Content[0].Text != want {
			t.Errorf("scoped, %s %s: got %q, want %q", c.tool, c.args, res.Content[0].Text, want)
		}
	}
}

func TestRefusedKeyIsQuoted(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("A", 500)
	for args, want := range map[string]string{
		`{"pageId":1}`:        `: "pageId"`,
		`{"id":1,"id":2}`:     `: "id"`,
		`{"a\nb":1}`:          `: "a\nb"`,
		`{"a\u001b\u017f":1}`: `: "a\x1b\u017f"`,
		`{"` + long + `":1}`:  `: "` + long[:maxQuotedName] + `..."`,
	} {
		key, ok := unambiguousArguments(json.RawMessage(args))
		if ok || !strings.HasSuffix(denyAmbiguous(key).Error(), want) {
			t.Errorf("%.60s: got ok=%v %v", args, ok, denyAmbiguous(key))
		}
	}
}
