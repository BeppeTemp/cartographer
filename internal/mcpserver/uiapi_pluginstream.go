package mcpserver

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/plugin/core"
)

// The relay's stream (D-new-plugin-page-stream): when the Atlas accepts
// newline-delimited JSON, what a tool emits reaches the page while the call
// runs, as {"partial"} lines followed by one {"result"} or {"error"} line.
// Nothing is written before the first emit, so a tool that never emits is
// answered as a plain call. It follows sseWriter (apistream.go) for the
// deadlines, and shares no type with it: it is one response to one POST.

const (
	relayStreamType = "application/x-ndjson"
	// relayStreamPending is the most text the server holds for one page.
	relayStreamPending = 256 << 10
	// relayStreamLine is the most text of one partial line, and
	// relayStreamLineEncoded the most that line may take once JSON-escaped.
	relayStreamLine        = 64 << 10
	relayStreamLineEncoded = 128 << 10
)

// relayStreamWrite is the deadline of a write to the page; a var so tests
// shorten it.
var relayStreamWrite = 10 * time.Second

// acceptsRelayStream reports whether Accept names the stream's media type.
func acceptsRelayStream(h http.Header) bool {
	for _, v := range h.Values("Accept") {
		for _, part := range strings.Split(v, ",") {
			if t, _, err := mime.ParseMediaType(part); err == nil && t == relayStreamType {
				return true
			}
		}
	}
	return false
}

// relayStream is the core.PageSink of one relayed call. Emit only queues; a
// goroutine writes. A page that cannot keep up breaks the stream, which cancels
// the call.
type relayStream struct {
	w      http.ResponseWriter
	rc     *http.ResponseController
	cancel context.CancelFunc
	wake   chan struct{} // one pending tick is enough
	stop   chan struct{} // closed when the call has returned
	done   chan struct{} // closed when the writer has returned

	mu      sync.Mutex
	pending []byte    // text not yet written, the line being written included
	total   int       // bytes emitted by the whole call
	broken  bool      // nothing more may be written
	drainBy time.Time // once stopping, the one deadline of what is left

	started bool // the headers are sent; owned by the writer, then the handler
}

// newRelayStream starts the stream of a call, or returns nil when w cannot
// stream, in which case the call is answered as a plain one.
func newRelayStream(w http.ResponseWriter, cancel context.CancelFunc) *relayStream {
	rc := http.NewResponseController(w)
	// The zero deadline is the probe: an armed one would expire during a long
	// call and cut a plain answer.
	if !canFlush(w) || rc.SetWriteDeadline(time.Time{}) != nil {
		return nil
	}
	// TRAP (as in apistream.go): the server's ReadTimeout is a read deadline on
	// the connection that may stay armed while a handler runs; it would cancel
	// the request context and kill a long stream.
	_ = rc.SetReadDeadline(time.Time{})
	s := &relayStream{
		w: w, rc: rc, cancel: cancel,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	go s.run()
	return s
}

// Emit implements core.PageSink. It never waits for the page.
func (s *relayStream) Emit(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(text) > relayMaxResult-s.total {
		return core.ErrPartialsOverCap
	}
	s.total += len(text)
	if s.broken {
		return nil
	}
	if len(s.pending)+len(text) > relayStreamPending {
		s.breakLocked()
		return nil
	}
	s.pending = append(s.pending, text...)
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *relayStream) breakLocked() {
	s.broken, s.pending = true, nil
	s.cancel()
}

func (s *relayStream) run() {
	defer close(s.done)
	for {
		select {
		case <-s.wake:
			s.drain()
		case <-s.stop:
			s.drain()
			return
		}
	}
}

// drain writes the pending text, one line at a time. A line stays in pending
// until it is written, so that it counts against relayStreamPending.
func (s *relayStream) drain() {
	for {
		s.mu.Lock()
		text := string(s.pending[:min(len(s.pending), relayStreamLine+4)])
		deadline := s.drainBy
		s.mu.Unlock()
		if text == "" {
			return
		}
		n, line := partialLine(text)
		if deadline.IsZero() {
			deadline = time.Now().Add(relayStreamWrite)
		}
		err := s.write(line, deadline)
		s.mu.Lock()
		if err != nil {
			s.breakLocked()
		}
		if s.broken {
			s.mu.Unlock()
			return
		}
		s.pending = s.pending[n:]
		s.mu.Unlock()
	}
}

// partialLine encodes the head of text as a partial line and returns how many
// bytes of text it took. It never cuts inside a rune; text that JSON escapes
// heavily makes a shorter line.
func partialLine(text string) (int, []byte) {
	piece := cutUTF8(text, relayStreamLine)
	for {
		line := relayLine("partial", piece)
		if len(line) <= relayStreamLineEncoded {
			return len(piece), line
		}
		piece = cutUTF8(piece, len(piece)/2)
	}
}

// relayLine is one line of the stream: {"<key>":"<text>"} and its newline.
func relayLine(key, text string) []byte {
	raw, _ := json.Marshal(map[string]string{key: text}) // a map of strings always encodes
	return append(raw, '\n')
}

func (s *relayStream) write(line []byte, deadline time.Time) error {
	if err := s.rc.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if !s.started {
		h := s.w.Header()
		h.Set("Content-Type", relayStreamType)
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(http.StatusOK)
		s.started = true
	}
	if _, err := s.w.Write(line); err != nil {
		return err
	}
	return s.rc.Flush()
}

// close ends the writer once the call has returned, and waits for it: what is
// still queued has one write deadline in all. It reports whether anything was
// emitted; if not, nothing was written and the answer is the plain one.
func (s *relayStream) close() (emitted bool) {
	s.mu.Lock()
	s.drainBy = time.Now().Add(relayStreamWrite)
	emitted = s.total > 0
	s.mu.Unlock()
	close(s.stop)
	<-s.done
	return emitted
}

// finish writes the last line of a stream that is still whole. Only after close.
func (s *relayStream) finish(res ToolResult, text string) {
	if s.broken {
		return
	}
	line := relayLine("result", text)
	switch {
	case res.IsError:
		line = relayLine("error", cutUTF8(text, relayMaxError))
	case len(text) > relayMaxResult:
		line = relayLine("error", relayTooLarge) // the 413 can no longer be sent
	}
	_ = s.write(line, time.Now().Add(relayStreamWrite))
}
