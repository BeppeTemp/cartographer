package starcore

import (
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// A struct (the event ctx) or a module is walked under the same budget as the
// containers it holds.
func TestCheckRenderableWalksStructs(t *testing.T) {
	var deep starlark.Value = starlark.NewList(nil)
	for i := 0; i < 100000; i++ {
		deep = starlark.NewList([]starlark.Value{deep})
	}
	st := starlarkstruct.FromStringDict(starlark.String("ctx"), starlark.StringDict{"errors": deep})
	for name, v := range map[string]starlark.Value{
		"struct":        st,
		"nested struct": starlarkstruct.FromStringDict(starlark.String("o"), starlark.StringDict{"in": st}),
		"module":        &starlarkstruct.Module{Name: "m", Members: starlark.StringDict{"x": deep}},
		"in a list":     starlark.NewList([]starlark.Value{st}),
	} {
		if err := checkRenderable(v); err == nil || !strings.Contains(err.Error(), "nested more than") {
			t.Errorf("%s: error %v, want the depth cap", name, err)
		}
	}
	plain := starlarkstruct.FromStringDict(starlark.String("ctx"), starlark.StringDict{"a": starlark.MakeInt(1), "b": starlark.String("x")})
	if err := checkRenderable(plain); err != nil {
		t.Errorf("plain struct: %v", err)
	}
}

// The fields of the event ctx are frozen: a handler cannot grow them.
func TestCtxStructIsFrozen(t *testing.T) {
	v, err := CtxStruct(map[string]any{"errors": []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := v.(*starlarkstruct.Struct).Attr("errors")
	l := e.(*starlark.List)
	if err := l.Append(starlark.String("b")); err == nil {
		t.Error("the errors list of the ctx is mutable")
	}
}
