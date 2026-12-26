package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
)

const watchUsage = `usage: cartographer watch --kb <kb> [--scope <prefix>] [--since <cursor>] [--once] [--output text|json]
       cartographer watch --url <url> [--token-env <VAR>] --kb <kb> ...

Follows one KB live through the server's event stream (GET /api/v1/kbs/<kb>/events,
which needs api.enabled: true on the server) and prints one line per concept
that changes, for an agent's monitor or a script. It reconnects by itself and
resumes from the last cursor it printed; pass that cursor to --since to resume
a later run. Nothing is written to disk.

text lines:  change <cursor> <kb> <id> <added|modified|deleted|...> <author>
             reset <cursor> <kb> <reason>   (events were lost: read changes_since)
json lines:  {"event":"change"|"reset", "cursor", "kb", "id", "change", "author", "at", "reason"}
A server that gives no cursor (an older one) makes a reconnection print
"reset - <kb> reconnected".

--scope keeps the concepts whose id starts with the prefix (forum/ or forum/general).
Lines of one batch share its cursor: resume from a cursor only once its last
line is handled. --once exits 0 after the first batch it prints a line for.
flags: --url --token-env --ca-file --allow-insecure-http as for call
exit:  0 stopped (Ctrl-C, or --once), 2 usage, configuration, or a refusal of the
       server that a retry cannot fix (token, KB, API off)`

// watchUndecodedMax is how many events in a row may fail to decode: the
// reconnection resumes from the same cursor and gets the same event again.
const watchUndecodedMax = 3

// watchRetryAfterMax bounds a Retry-After, whatever the server or a proxy says.
const watchRetryAfterMax = 5 * time.Minute

// watchBackoffMax bounds the wait between reconnections after a failure.
var watchBackoffMax = 60 * time.Second

// cmdWatch is `cartographer watch`: it reads the per-KB event stream and
// prints the changed concepts. Like call, it never writes a file.
func cmdWatch(args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	scope := fs.String("scope", "", "keep only the concepts whose id starts with this prefix")
	since := fs.String("since", "", "cursor to resume from (the second field of a line printed earlier)")
	once := fs.Bool("once", false, "exit after the first line printed")
	output := fs.String("output", "text", "text or json")
	direct := addDirectFlags(fs)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, watchUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "Error: "+format+"\n", a...)
		return 2
	}
	kbs := splitCommaList(direct.KBs)
	if fs.NArg() != 0 || len(kbs) != 1 || strings.TrimSpace(kbs[0]) == "" {
		fs.Usage()
		return 2
	}
	if *output != "text" && *output != "json" {
		return fail("--output must be text or json")
	}
	cursor := strings.TrimSpace(*since)
	if cursor == "-" {
		cursor = "" // what a reset line with no cursor prints
	}
	if strings.Trim(cursor, "0123456789abcdef.") != "" {
		return fail("--since takes a cursor printed by an earlier run, not %q", cursor)
	}
	kb := strings.TrimSpace(kbs[0])
	if kb == kbSelectionAll || strings.ContainsFunc(kb, unicode.IsSpace) {
		return fail("--kb %q is not the name of one KB: watch follows one KB per run", kb)
	}
	// --kb names the KB to follow here, not a narrowing of a provider's scope:
	// the target is resolved without it.
	f := *direct
	f.KBs = nil
	f.PickServer, f.KBArg = true, kb
	tgt, err := resolveTarget(&f, "", "")
	if err != nil {
		return fail("%v", err)
	}
	if tgt.TokenErr != nil {
		return fail("%v", tgt.TokenErr)
	}
	// The server knows the KB by its bare name.
	if s, bare, ok := clientconfig.SplitQualified(kb); ok && s == tgt.Server {
		kb = bare
	}
	if err := client.CheckServerURL(tgt.View.ServerURL, tgt.View.AllowInsecureHTTP); err != nil {
		return fail("%v", err)
	}
	base, err := client.ServerBase(tgt.View.ServerURL)
	if err != nil {
		return fail("%v", err)
	}
	base.Path = strings.TrimSuffix(base.Path, "/") + "/api/v1/kbs/" + url.PathEscape(kb) + "/events"

	ctx, stop := notifyInterrupt(os.Interrupt)
	defer stop()
	w := &watcher{
		url: base.String(), token: tgt.Token, kb: kb, scope: *scope, cursor: cursor,
		once: *once, json: *output == "json", out: os.Stdout, log: os.Stderr,
		hc: client.HTTPClient(&http.Client{}, tgt.View.AllowInsecureHTTP),
	}
	return w.run(ctx)
}

// watcher is one `cartographer watch` run.
type watcher struct {
	url, token, kb, scope string
	cursor                string
	once, json            bool
	out, log              io.Writer
	hc                    *http.Client
	retry                 time.Duration // the server's retry: field
	announced             bool
	frames                int // the changes and reset events of the current connection
	undecoded             int // events in a row that did not decode
	// followed: a hello or a reset was read. lost: the current connection
	// follows one of those and had no cursor to resume from, so what changed in
	// between is not sent.
	followed, lost bool
}

// errWatchDone ends the run with exit 0 (--once printed its line); errWatchEnd
// is an end the server announced (max_age, shutdown): reconnect and resume.
var (
	errWatchDone = errors.New("done")
	errWatchEnd  = errors.New("the server ended the stream")
)

// watchFatal is a refusal a reconnection cannot fix.
type watchFatal struct{ msg string }

func (e *watchFatal) Error() string { return e.msg }

func (w *watcher) run(ctx context.Context) int {
	backoff := time.Duration(0)
	for {
		w.frames = 0
		err := w.connect(ctx)
		if w.frames > 0 {
			backoff = 0 // the stream worked: a later drop starts the back-off again
		}
		if ctx.Err() != nil || errors.Is(err, errWatchDone) {
			return 0
		}
		var fatal *watchFatal
		if errors.As(err, &fatal) {
			fmt.Fprintf(w.log, "Error: %s\n", fatal.msg)
			return 2
		}
		var wait time.Duration
		var rl *watchRetryAfter
		switch {
		case errors.Is(err, errWatchEnd): // reconnect at the server's pace
			backoff, wait = 0, w.retry
			if wait <= 0 {
				wait = time.Second // a server that sent no retry: field
			}
		case errors.As(err, &rl):
			wait = rl.after
		default:
			backoff = min(max(2*backoff, max(w.retry, time.Second)), watchBackoffMax)
			wait = backoff
			fmt.Fprintf(w.log, "watch: %v; reconnecting in %s\n", err, wait.Round(time.Second))
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(wait):
		}
	}
}

// watchRetryAfter is a 429 or 503 with the server's own wait.
type watchRetryAfter struct{ after time.Duration }

func (e *watchRetryAfter) Error() string { return "the server asks to wait" }

// connect opens one stream and reads it until it ends.
func (w *watcher) connect(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url, nil)
	if err != nil {
		return &watchFatal{err.Error()}
	}
	req.Header.Set("Accept", "text/event-stream")
	if w.token != "" {
		req.Header.Set("Authorization", "Bearer "+w.token)
	}
	if w.cursor != "" {
		req.Header.Set("Last-Event-ID", w.cursor)
	}
	w.lost = w.followed && w.cursor == ""
	resp, err := w.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return &watchFatal{"the server refused the token (401): check the client's token, or pass --token-env"}
	case http.StatusForbidden:
		return &watchFatal{"the token may not read KB " + w.kb + " (403)"}
	case http.StatusNotFound:
		return &watchFatal{"no event stream for KB " + w.kb + " (404): the KB is unknown to this token, or the server's REST API is off (api.enabled: true)"}
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		after := 5 * time.Second
		ra := resp.Header.Get("Retry-After")
		if s, err := strconv.Atoi(ra); err == nil && s > 0 {
			after = time.Duration(min(s, int(watchRetryAfterMax/time.Second))) * time.Second // capped before it can overflow
		} else if at, err := http.ParseTime(ra); err == nil { // a proxy's HTTP date
			after = min(max(time.Until(at), time.Second), watchRetryAfterMax)
		}
		fmt.Fprintf(w.log, "watch: the server is busy (%d); retrying in %s\n", resp.StatusCode, after)
		return &watchRetryAfter{after}
	default:
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
			return &watchFatal{fmt.Sprintf("the server refused the request (HTTP %d)", resp.StatusCode)}
		}
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		return &watchFatal{fmt.Sprintf("the server answered %q, not an event stream", ct)}
	}
	return w.read(resp.Body)
}

// read parses the server-sent events of one connection.
func (w *watcher) read(body io.Reader) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64*1024), 32*1024*1024)
	var id, event string
	var data strings.Builder
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if event != "" {
				if err := w.dispatch(id, event, data.String()); err != nil {
					return err
				}
			}
			id, event = "", ""
			data.Reset()
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			id = value
		case "event":
			event = value
		case "data":
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(value)
		case "retry":
			if ms, err := strconv.Atoi(value); err == nil && ms > 0 {
				w.retry = time.Duration(ms) * time.Millisecond
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF // the connection dropped without an end event
}

// watchChanges is the part of a changes event that watch reads.
type watchChanges struct {
	Head    string `json:"head"`
	Reason  string `json:"reason"`
	Changes struct {
		Truncated bool `json:"truncated"`
		Concepts  []struct {
			ID         string `json:"id"`
			Change     string `json:"change"`
			LastAt     string `json:"last_at"`
			LastAuthor string `json:"last_author"`
		} `json:"concepts"`
	} `json:"changes"`
}

func (w *watcher) dispatch(id, event, data string) error {
	var ev watchChanges
	if event != "end" && json.Unmarshal([]byte(data), &ev) != nil {
		if w.undecoded++; w.undecoded >= watchUndecodedMax {
			return &watchFatal{fmt.Sprintf("a %s event that does not decode, %d times in a row: is the server another version?", event, w.undecoded)}
		}
		return fmt.Errorf("a %s event that does not decode", event)
	}
	if event == "changes" || event == "reset" {
		w.frames++ // a hello alone does not prove the stream works
		w.undecoded = 0
	}
	switch event {
	case "hello":
		// An older server shows no cursor to a token that can read no commit yet:
		// keep the one the run had, so a reconnection still resumes from it.
		if id != "" {
			w.cursor = id
		}
		if !w.announced {
			from := "from " + ev.Head[:min(len(ev.Head), 12)]
			if ev.Head == "" {
				from = "from now: there is no recent change the token can read yet"
			}
			fmt.Fprintf(w.log, "watch: following %s %s (Ctrl-C to stop)\n", w.kb, from)
			w.announced = true
		}
		w.followed = true
		if w.lost {
			w.lost = false
			w.emit(map[string]string{"event": "reset", "cursor": w.cursor, "kb": w.kb, "reason": "reconnected"})
			if w.once {
				return errWatchDone
			}
		}
	case "changes":
		w.cursor = id
		printed := false
		for _, c := range ev.Changes.Concepts {
			if !strings.HasPrefix(c.ID, w.scope) {
				continue
			}
			w.emit(map[string]string{"event": "change", "cursor": id, "kb": w.kb, "id": c.ID,
				"change": c.Change, "author": c.LastAuthor, "at": c.LastAt})
			printed = true
		}
		// The server cut this batch: what it did send is printed, then a reset,
		// whatever --scope says, because the cut may hide a concept in scope.
		if ev.Changes.Truncated {
			w.emit(map[string]string{"event": "reset", "cursor": id, "kb": w.kb, "reason": "truncated"})
			printed = true
		}
		// --once ends after the whole batch: its lines share one cursor, so
		// stopping inside it would lose the rest on a resume.
		if printed && w.once {
			return errWatchDone
		}
	case "reset":
		w.cursor, w.followed = id, true
		if id == "" {
			w.cursor = ev.Head
		}
		w.emit(map[string]string{"event": "reset", "cursor": w.cursor, "kb": w.kb, "reason": ev.Reason})
		if w.once {
			return errWatchDone
		}
	case "end":
		var end struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(data), &end)
		switch end.Reason {
		case "token_expired":
			return &watchFatal{"the token expired or was revoked"}
		case "access_changed":
			return &watchFatal{"access to KB " + w.kb + " changed: the token no longer reads it, or it was unmounted"}
		}
		return errWatchEnd
	}
	return nil
}

// emit prints one line.
func (w *watcher) emit(f map[string]string) {
	if f["event"] == "reset" && f["cursor"] == "" {
		f["cursor"] = "-" // the line keeps its fields; --since takes it
	}
	if w.json {
		raw, _ := json.Marshal(f)
		fmt.Fprintln(w.out, string(raw))
	} else if f["event"] == "reset" {
		fmt.Fprintf(w.out, "reset %s %s %s\n", f["cursor"], f["kb"], escapeControl(f["reason"]))
	} else {
		fmt.Fprintf(w.out, "change %s %s %s %s %s\n", f["cursor"], f["kb"], escapeControl(f["id"]),
			escapeControl(f["change"]), escapeControl(f["author"]))
	}
}
