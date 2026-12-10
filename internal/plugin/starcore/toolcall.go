package starcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/google/jsonschema-go/jsonschema"
	"go.starlark.net/starlark"
)

// ToolArguments decodes the JSON object and validates it against the tool's
// params schema; the error names the field.
func ToolArguments(reg *Registration, raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded map[string]any
	if err := dec.Decode(&decoded); err != nil || decoded == nil {
		return nil, errors.New("invalid arguments: expected a JSON object")
	}
	// The schema validates the very values the script receives.
	args := normalize(decoded).(map[string]any)
	var s jsonschema.Schema
	if err := json.Unmarshal(reg.Params, &s); err != nil {
		return nil, fmt.Errorf("invalid schema of tool %s: %w", reg.Name, err)
	}
	rs, err := s.Resolve(&jsonschema.ResolveOptions{})
	if err != nil {
		return nil, fmt.Errorf("invalid schema of tool %s: %w", reg.Name, err)
	}
	if err := rs.Validate(args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	return args, nil
}

// normalize turns every json.Number into an int64 when it is a whole number
// that fits (1e2 included), else a float64: JSON has one number type and the
// schema, like the script, must see the same value. A whole number beyond int64
// (1e30) stays a float64, which the schema still accepts as an integer.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = normalize(e)
		}
	case []any:
		for i, e := range x {
			x[i] = normalize(e)
		}
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			if f == math.Trunc(f) && math.Abs(f) < 1<<62 {
				return int64(f)
			}
			return f
		}
	}
	return v
}

// ToolResultText is the text of a tool's result: None is "ok", a string as it
// is, any other value indented JSON; the text is capped at MaxResultBytes.
func ToolResultText(ctx context.Context, v starlark.Value) (string, error) {
	switch x := v.(type) {
	case starlark.NoneType:
		return "ok", nil
	case starlark.String:
		return CapText(string(x))
	}
	var raw bytes.Buffer
	if err := EncodeJSON(ctx, &raw, v, 0); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw.Bytes(), "", "  "); err != nil {
		return "", &CallError{Kind: Internal, Msg: err.Error()}
	}
	return CapText(out.String())
}

// ToolArgFunc is CallSpec.Arg of a tool called with a JSON object: the
// arguments validated against the tool's schema, handed to the impl as one dict.
func ToolArgFunc(raw json.RawMessage) func(*Registration) (starlark.Tuple, error) {
	return func(reg *Registration) (starlark.Tuple, error) {
		args, err := ToolArguments(reg, raw)
		if err != nil {
			return nil, &CallError{Kind: Failed, Msg: err.Error()}
		}
		v, err := ToStarlark(args)
		if err != nil {
			return nil, &CallError{Kind: Failed, Msg: err.Error()}
		}
		return starlark.Tuple{v}, nil
	}
}

// ToolResultFunc is CallSpec.Result of a tool: the text ToolResultText makes.
func ToolResultFunc(ctx context.Context, v starlark.Value) (any, error) {
	return ToolResultText(ctx, v)
}
