package starcore

import (
	"context"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

// AC-PSS-2: the arguments of a tool are validated against its schema, the error
// names the failing field, and a whole number reaches the script as an int.
func TestToolArgumentsAreValidatedByTheSchema(t *testing.T) {
	reg := &Registration{Name: "t", Params: []byte(`{"type":"object","properties":{"n":{"type":"integer"},"s":{"type":"string"}},"required":["n"],"additionalProperties":false}`)}

	args, err := ToolArguments(reg, []byte(`{"n": 1e2, "s": "x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := args["n"].(int64); !ok || n != 100 {
		t.Fatalf("n = %#v, want int64 100", args["n"])
	}
	for raw, want := range map[string]string{
		`{}`:               "n",
		`{"n": "x"}`:       "n",
		`{"n": 1, "z": 2}`: "z",
		`[1]`:              "expected a JSON object",
		`null`:             "expected a JSON object",
	} {
		_, err := ToolArguments(reg, []byte(raw))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want one naming %q", raw, err, want)
		}
	}
	if _, err := ToolArguments(reg, nil); err == nil {
		t.Error("an empty body is {} and misses the required n")
	}
}

func TestToolResultText(t *testing.T) {
	ctx := context.Background()
	if got, _ := ToolResultText(ctx, starlark.None); got != "ok" {
		t.Errorf("None = %q, want ok", got)
	}
	if got, _ := ToolResultText(ctx, starlark.String("hi")); got != "hi" {
		t.Errorf("string = %q", got)
	}
	d := starlark.NewDict(1)
	_ = d.SetKey(starlark.String("a"), starlark.MakeInt(1))
	if got, err := ToolResultText(ctx, d); err != nil || got != "{\n  \"a\": 1\n}" {
		t.Errorf("dict = %q, %v", got, err)
	}
	if _, err := ToolResultText(ctx, starlark.String(strings.Repeat("x", MaxResultBytes+1))); err == nil {
		t.Error("a result over the cap is refused")
	}
}
