package client

import "testing"

func TestCheckKBArgs(t *testing.T) {
	allowed := []string{"kb-a"}
	bad := []map[string]any{
		{"target_kb": "kb-b"}, {"Target_KB": "kb-b"}, {"kbs": "kb-b"}, {"kbs": []any{"kb-a", 1}},
		{"x": []any{map[string]any{"to_kb": "kb-b"}}}, {"KB": "kb-b"},
	}
	for _, a := range bad {
		if CheckKBArgs(a, allowed, true) == nil {
			t.Errorf("%v passed", a)
		}
	}
	for _, a := range []map[string]any{
		{"kb": "kb-z"}, {"target_kb": "kb-a"}, {"fm": map[string]any{"source_kb": "kb-a", "other": "kb-b"}},
	} {
		if err := CheckKBArgs(a, allowed, true); err != nil {
			t.Errorf("%v: %v", a, err)
		}
	}
}
