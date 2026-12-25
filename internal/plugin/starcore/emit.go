package starcore

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
	"go.starlark.net/starlark"
)

// maxEmitBytes caps the text of one emit; the total of a call is MaxResultBytes,
// counted by the sink.
const maxEmitBytes = 64 << 10

// PageEmitBuiltin is emit(text): partial text for the page that called the tool.
// Only a server side has a page, so only ToolOptions adds it.
func PageEmitBuiltin() *starlark.Builtin { return starlark.NewBuiltin("emit", pageEmit) }

// pageEmit hands text to the sink of the call. The sink is on the context, not on
// the CallCtx, because the context is what plugins.call passes on: the exports of
// a chain share it, and its total.
func pageEmit(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	c, err := CallPhase(thread, b.Name())
	if err != nil {
		return nil, err
	}
	var v starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &v); err != nil {
		return nil, err
	}
	text, ok := starlark.AsString(v)
	switch {
	case !ok:
		return nil, fmt.Errorf("emit: text must be a string, not %s", v.Type())
	case !utf8.ValidString(text):
		return nil, errors.New("emit: text is not valid UTF-8")
	case len(text) > maxEmitBytes:
		return nil, fmt.Errorf("emit: at most %d bytes at a time", maxEmitBytes)
	}
	sink := core.PageSinkFrom(c.Ctx)
	if text == "" || sink == nil {
		return starlark.None, nil
	}
	// Any other error is dropped: a sink that can no longer send cancels the
	// call's context, and the call must end as cancelled, not as a script error.
	if err := sink.Emit(text); errors.Is(err, core.ErrPartialsOverCap) {
		return nil, LimitErr("emit: more than %d bytes sent to the page in one call", MaxResultBytes)
	}
	return starlark.None, nil
}
