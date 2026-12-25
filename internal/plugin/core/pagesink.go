package core

import (
	"context"
	"errors"
)

// PageSink receives the partial text a server script emits (D-new-plugin-page-stream).
// It owns the total of one call: the exports of a chain reach the same sink, so
// they count once. Emit must not wait for the reader, or a slow page would hold
// the script.
type PageSink interface{ Emit(text string) error }

// ErrPartialsOverCap is what Emit returns, or wraps, when the text would pass
// the total a call may send to its page.
var ErrPartialsOverCap = errors.New("too much partial text for the page")

type pageSinkKey struct{}

// WithPageSink puts s on the context of a call. Only the relay of a plugin's
// page does it: with no sink, emit does nothing.
func WithPageSink(ctx context.Context, s PageSink) context.Context {
	return context.WithValue(ctx, pageSinkKey{}, s)
}

// PageSinkFrom is the sink of the call, nil when there is none.
func PageSinkFrom(ctx context.Context) PageSink {
	s, _ := ctx.Value(pageSinkKey{}).(PageSink)
	return s
}
