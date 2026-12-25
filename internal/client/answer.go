package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Kind is what a body is under JSON-RPC 2.0. The two stdio bridges decide what
// reaches stdout with this one rule, so they cannot drift.
type Kind int

const (
	NotJSONRPC Kind = iota // nothing below: never relayed
	Call                   // a request or a notification: it has a string method
	Response               // a result or an error object; the id may be null
	Batch                  // a non-empty array with at least one response
	CallBatch              // a non-empty array of calls only
)

// Classify applies the rule to body. Every object needs "jsonrpc":"2.0"; one
// with a method is a call, whatever else it holds.
func Classify(body []byte) Kind {
	var batch []json.RawMessage
	if json.Unmarshal(body, &batch) != nil {
		return classifyObject(body)
	}
	if len(batch) == 0 { // [] and null
		return NotJSONRPC
	}
	kind := CallBatch // may be an event of a request's stream (MCP 2025-03-26)
	for _, e := range batch {
		switch classifyObject(e) {
		case NotJSONRPC:
			return NotJSONRPC
		case Response:
			kind = Batch
		}
	}
	return kind
}

func classifyObject(body []byte) Kind {
	var m map[string]json.RawMessage
	var version string
	if json.Unmarshal(body, &m) != nil || json.Unmarshal(m["jsonrpc"], &version) != nil || version != "2.0" {
		return NotJSONRPC
	}
	if method, ok := m["method"]; ok {
		if method[0] != '"' {
			return NotJSONRPC
		}
		return Call
	}
	_, result := m["result"]
	var e map[string]json.RawMessage
	if result != (json.Unmarshal(m["error"], &e) == nil && e != nil) {
		return Response
	}
	return NotJSONRPC
}

// Answers reports whether body is a response a client can match to its request:
// one with an id that is not null. The id is not compared.
func Answers(body []byte) bool {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	return Classify(body) == Response && json.Unmarshal(body, &m) == nil &&
		len(m.ID) > 0 && string(m.ID) != "null"
}

// Unmatched describes a response that Answers refuses, with the server's
// message. The text is the server's: the caller escapes or scrubs it.
func Unmatched(body []byte) string {
	var m struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &m) != nil || m.Error == nil {
		return "a response without an id"
	}
	return "an error without an id: " + m.Error.Message
}

// NoResponseReason says why the body of resp answers no request, or "" when it
// is a JSON-RPC response. The caller reads at most limit+1 bytes, so that a cut
// body is told apart from a truncated one. The body is never quoted: it belongs
// to whoever stands in front of the server and can carry names or tokens.
func NoResponseReason(resp *http.Response, body []byte, limit int) string {
	prefix := fmt.Sprintf("answered HTTP %d with ", resp.StatusCode)
	switch {
	case len(body) > limit:
		return prefix + fmt.Sprintf("more than %d MiB (%s)", limit>>20, mediaType(resp))
	case len(bytes.TrimSpace(body)) == 0:
		return prefix + "an empty body (" + mediaType(resp) + ")"
	case Classify(body) == Response:
		return ""
	}
	return prefix + "a body that is not a JSON-RPC response (" + mediaType(resp) +
		"); a login or maintenance page of a proxy in front of the server answers this way"
}

// BrokenOffReason is the reason for a body whose read failed with err.
func BrokenOffReason(resp *http.Response, err error) string {
	return fmt.Sprintf("answered HTTP %d with a body that broke off (%s): %v", resp.StatusCode, mediaType(resp), err)
}

// mediaType is the answer's media type without its parameters, fit to print.
func mediaType(resp *http.Response) string {
	media, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if media = Escape(strings.TrimSpace(media)); media == "" {
		return "no content type"
	}
	return media
}
