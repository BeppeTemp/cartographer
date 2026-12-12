package mcpserver

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// pullDescendants calls sync_pull of name with args and returns the decoded
// top-level fields.
func pullDescendants(t *testing.T, f *relFixture, ctx requestContext, name, args string) map[string]json.RawMessage {
	t.Helper()
	text, isErr := callJSON(t, f.srv[name], ctx, "sync_pull", args)
	if isErr {
		t.Fatalf("sync_pull %s: %s", name, text)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func descendantsOf(t *testing.T, out map[string]json.RawMessage) contract.Descendants {
	t.Helper()
	raw, ok := out["descendants"]
	if !ok {
		t.Fatalf("no descendants field: %v", rawKeys(out))
	}
	var d contract.Descendants
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func rawKeys(m map[string]json.RawMessage) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// AC-kb-reach-12: a pull that does not ask returns no descendants field and
// the same body as a KB that groups nothing, and `relations` names no contained KB.
func TestSyncPullDescendantsNotAskedIsToday(t *testing.T) {
	f := subtreeRig(t)
	for _, args := range []string{`{}`, `{"descendants": false}`} {
		out := pullDescendants(t, f, lineageAdmin(), "kb-a", args)
		if _, ok := out["descendants"]; ok {
			t.Errorf("%s: descendants answered without being asked", args)
		}
		if _, ok := out["descendants_unavailable"]; ok {
			t.Errorf("%s: descendants_unavailable answered without being asked", args)
		}
		var rel contract.Relations
		if err := json.Unmarshal(out["relations"], &rel); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rel.Resolved, []string{"kb-z"}) || !reflect.DeepEqual(rel.Closure, []string{"kb-z"}) {
			t.Errorf("%s: relations carry a contained KB: %+v", args, rel)
		}
	}
}

// AC-kb-reach-13: with descendants: true the caller's readable descendants come
// nearest first, a KB the token cannot read is absent, and a KB that groups
// nothing answers an empty array.
func TestSyncPullDescendantsAsked(t *testing.T) {
	f := subtreeRig(t)
	cases := []struct {
		name string
		ctx  requestContext
		kb   string
		want []string
	}{
		{"nested, nearest first", lineageAdmin(), "kb-a", []string{"kb-b", "kb-c"}},
		{"a partial child is listed and groups nothing", principal(rd("kb-a"), oneMap("kb-b"), rd("kb-c")), "kb-a", []string{"kb-b"}},
		{"an unreadable child is absent, and so is its subtree", principal(rd("kb-a"), rd("kb-c")), "kb-a", []string{}},
		{"groups nothing", lineageAdmin(), "kb-c", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := descendantsOf(t, pullDescendants(t, f, tc.ctx, tc.kb, `{"descendants": true}`))
			if d.Names == nil || !reflect.DeepEqual(d.Names, tc.want) || d.Truncated {
				t.Fatalf("descendants = %+v, want %v", d, tc.want)
			}
		})
	}
	// A diamond lists a KB once, at its shortest distance.
	diamond := newTreeFixture(t, []string{"kb-a", "kb-b", "kb-c", "kb-d"},
		map[string][]string{"kb-a": {"kb-b", "kb-c"}, "kb-b": {"kb-d"}, "kb-c": {"kb-d"}}, nil)
	d := descendantsOf(t, pullDescendants(t, diamond, lineageAdmin(), "kb-a", `{"descendants": true}`))
	if !reflect.DeepEqual(d.Names, []string{"kb-b", "kb-c", "kb-d"}) {
		t.Fatalf("diamond: %+v", d)
	}
}

// AC-kb-reach-14: a failed contains read answers descendants_unavailable with
// the artifacts delivered, never an empty list.
func TestSyncPullDescendantsUnavailable(t *testing.T) {
	f := subtreeRig(t)
	relGit(t, f.byName["kb-a"], "update-ref", "-d", "refs/remotes/origin/HEAD")
	out := pullDescendants(t, f, lineageAdmin(), "kb-a", `{"descendants": true}`)
	if string(out["descendants_unavailable"]) != "true" {
		t.Fatalf("descendants_unavailable missing: %v", rawKeys(out))
	}
	if _, ok := out["descendants"]; ok {
		t.Fatal("a failed walk must not answer descendants")
	}
	if _, ok := out["artifacts"]; !ok {
		t.Fatal("the artifacts must still be delivered")
	}
}
