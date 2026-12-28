package mcpserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/kb"
)

// This file used to carry Cartographer's own MCP wire implementation: the
// JSON-RPC envelope, the two protocol eras and the rules for telling them
// apart, header mirroring, version negotiation and the cacheable-result
// fields. All of that now comes from the official SDK (D168), which serves
// every revision from 2024-11-05 to 2026-07-28 and decides per request, so
// keeping a second interpretation of the spec here would only be one more
// thing to keep in step with it.
//
// What remains is what does not belong to the wire: the result shape tools
// return, and the small JSON-RPC vocabulary the pieces of the HTTP stack that
// sit *outside* the SDK still need — the origin guard, which must refuse a
// request before it ever reaches a session.

// ProtocolVersion20260728 is the revision that replaced the initialize
// handshake with per-request metadata. Cartographer no longer implements it —
// the SDK does — but the roster still labels a row by the era its protocol
// version belongs to, which is the evidence for retiring the older one.
const ProtocolVersion20260728 = "2026-07-28"

// protocolEra labels a client by the generation of the protocol it speaks.
type protocolEra int

const (
	// eraHandshake is the initialize/ping generation, everything up to and
	// including 2025-11-25.
	eraHandshake protocolEra = iota
	// era20260728 is the 2026-07-28 revision.
	era20260728
)

// String returns the human-readable era label: "handshake" for the
// initialize/ping generation, "2026-07-28" for the 2026-07-28 revision.
// The zero value (handshake) is the default.
func (e protocolEra) String() string {
	switch e {
	case era20260728:
		return "2026-07-28"
	default:
		return "handshake"
	}
}

// Response is a JSON-RPC 2.0 response. The SDK owns the wire format; this
// declaration is what the origin guard writes and what tests decode.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents the JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// Standard JSON-RPC 2.0 error codes.
const (
	ErrCodeParseError     = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
)

// errorResponse builds a JSON-RPC error Response.
func errorResponse(id json.RawMessage, code int, msg string) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: msg},
	}
}

// ContentBlock is an MCP content block (type=text).
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolResult is the result of an MCP tools/call.
type ToolResult struct {
	Content []ContentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
	// CommitSHA, if set by gitWrap after a successful write commit, is the
	// resulting commit's SHA (captured under the per-KB git lock, never a
	// later racy HEAD query — D119). It is internal call metadata only:
	// excluded from the wire format (json:"-") and consumed solely by the
	// audit completion event in callTool.
	CommitSHA string `json:"-"`
	// gitWorded marks a text that callerGitText already worded for the caller:
	// twoKBMove.run does not scrub its roots again.
	gitWorded bool
	// CommitSubject, if set by a handler, replaces the commit subject gitWrap
	// derives from the arguments: for a write whose subject needs a figure only
	// the handler knows (kb_repair: the number of concepts changed, D290).
	CommitSubject string `json:"-"`
	// AuditResources, if set by a handler, are added to the resources of the
	// call's completion event: a fact only the handler learns, such as the
	// resolver hooks a secret resolution asked (identifiers, never a value).
	AuditResources map[string]string `json:"-"`
	// crossMoves, if set by a move handler, are the pages that changed address
	// (this KB's current name on both sides): withCrossRewrite retargets the
	// cross-KB links to them after the commit. Never on the wire.
	crossMoves []kb.CrossRetarget
}

// jsonResult builds a ToolResult whose single text block is v as compact JSON.
// Every JSON tool result goes through it (D1185): json.Marshal keeps the HTML
// escaping MarshalIndent had, adds no indentation and no trailing newline; a
// marshal failure is an error result, never an empty text. Text that is not JSON
// (Markdown, stored content returned verbatim) does not use it.
func jsonResult(v any) ToolResult {
	out, err := json.Marshal(v)
	if err != nil {
		return errorResult("encoding the result: " + err.Error())
	}
	return textResult(string(out))
}

// textResult builds a ToolResult with a single text block.
func textResult(text string) ToolResult {
	return ToolResult{
		Content: []ContentBlock{{Type: "text", Text: text}},
	}
}

// errorResult builds a ToolResult that signals an application-level error.
func errorResult(msg string) ToolResult {
	return ToolResult{
		Content: []ContentBlock{{Type: "text", Text: friendlyTypeError(msg)}},
		IsError: true,
	}
}

// emptyIfNil is s, or an empty non-nil slice when s is nil: a list in a result
// is [] when empty, never null (D1327).
func emptyIfNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// goTypeError matches encoding/json's UnmarshalTypeError text for a struct
// field: the JSON kind given, the (dotted) field path and the Go type wanted.
var goTypeError = regexp.MustCompile(`json: cannot unmarshal (\S+) into Go struct field (?:\S*\.)?(\w+) of type (\S+)`)

// friendlyTypeError rewrites a Go type-mismatch error that reached a tool
// result into the argument name and the JSON type expected, so a caller never
// reads a Go struct or Go type name. Any other text is returned unchanged.
func friendlyTypeError(msg string) string {
	return goTypeError.ReplaceAllStringFunc(msg, func(m string) string {
		g := goTypeError.FindStringSubmatch(m)
		return fmt.Sprintf("argument %q must be %s (got %s)", g[2], jsonTypeName(g[3]), g[1])
	})
}

// listMapFault words the first value below the argument at path that is not
// what an object of string lists takes, depth objects deep; "" when all fit. It
// reads the arguments themselves: what encoding/json's error says of the path
// differs between Go versions. The path is cut at 80 characters.
func listMapFault(path string, v any, depth int) string {
	want := "an object"
	switch x := v.(type) {
	case nil:
		return ""
	case map[string]any:
		if depth > 0 {
			for _, key := range slices.Sorted(maps.Keys(x)) {
				if msg := listMapFault(path+"."+key, x[key], depth-1); msg != "" {
					return msg
				}
			}
			return ""
		}
		want = "an array of strings"
	case []any:
		if depth == 0 {
			for i, e := range x {
				if _, ok := e.(string); !ok && e != nil {
					path, want, v = fmt.Sprintf("%s.%d", path, i), "a string", e
					break
				}
			}
			if want != "a string" {
				return ""
			}
		}
	default:
		if depth == 0 {
			want = "an array of strings"
		}
	}
	got := "number"
	switch v.(type) {
	case bool:
		got = "boolean"
	case string:
		got = "string"
	case []any:
		got = "array"
	case map[string]any:
		got = "object"
	}
	return fmt.Sprintf("argument %q must be %s (got %s)", fmt.Sprintf("%.80s", path), want, got)
}

// jsonTypeName names the JSON type a Go type decodes from.
func jsonTypeName(goType string) string {
	switch {
	case goType == "bool":
		return "a boolean"
	case goType == "string":
		return "a string"
	case strings.HasPrefix(goType, "int"), strings.HasPrefix(goType, "uint"):
		return "an integer"
	case strings.HasPrefix(goType, "float"):
		return "a number"
	case strings.HasPrefix(goType, "[]"):
		return "an array"
	case strings.HasPrefix(goType, "map["), strings.HasPrefix(goType, "struct"):
		return "an object"
	}
	return "of type " + goType
}
