package client

import (
	"net/http"
	"strings"
	"testing"
)

// AC-bridges-always-answer-1
// AC-bridges-always-answer-4
func TestClassify(t *testing.T) {
	cases := []struct {
		body    string
		want    Kind
		answers bool
	}{
		{`{"jsonrpc":"2.0","id":1,"result":null}`, Response, true},
		{`{"jsonrpc":"2.0","id":"a","error":{}}`, Response, true},
		{`{"jsonrpc":"2.0","id":null,"error":{}}`, Response, false},
		{`{"jsonrpc":"2.0","result":{}}`, Response, false},
		{`{"jsonrpc":"2.0","method":"notifications/x"}`, Call, false},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, Call, false},
		{` [{"jsonrpc":"2.0","id":1,"result":{}},{"jsonrpc":"2.0","method":"x"}]`, Batch, false},
		{`[{"jsonrpc":"2.0","method":"x"},{"jsonrpc":"2.0","id":1,"method":"ping"}]`, CallBatch, false},
		{`{"id":1,"result":{}}`, NotJSONRPC, false},
		{`{"jsonrpc":"1.0","id":1,"result":{}}`, NotJSONRPC, false},
		{`{"method":"x"}`, NotJSONRPC, false},
		{`{"jsonrpc":"2.0","method":1}`, NotJSONRPC, false},
		{`{"jsonrpc":"2.0","method":null}`, NotJSONRPC, false},
		{`{"jsonrpc":"2.0","id":1}`, NotJSONRPC, false},
		{`{"jsonrpc":"2.0","id":1,"error":"x"}`, NotJSONRPC, false},
		{`{"jsonrpc":"2.0","id":1,"error":null}`, NotJSONRPC, false},
		{`{"error":"login required"}`, NotJSONRPC, false},
		{`[]`, NotJSONRPC, false},
		{`[1]`, NotJSONRPC, false},
		{`[[{"jsonrpc":"2.0","method":"x"}]]`, NotJSONRPC, false},
		{`null`, NotJSONRPC, false},
		{`1`, NotJSONRPC, false},
		{`"login required"`, NotJSONRPC, false},
		{`<html></html>`, NotJSONRPC, false},
		{``, NotJSONRPC, false},
	}
	for _, c := range cases {
		if got, a := Classify([]byte(c.body)), Answers([]byte(c.body)); got != c.want || a != c.answers {
			t.Errorf("%q: kind %v, answers %v, want %v, %v", c.body, got, a, c.want, c.answers)
		}
	}
}

// AC-bridges-always-answer-1
func TestNoResponseReason(t *testing.T) {
	cases := []struct{ name, contentType, body, want string }{
		{"limit", "application/json", strings.Repeat("a", 1<<20+1), "answered HTTP 200 with more than 1 MiB (application/json)"},
		{"empty", "application/json", " \n", "answered HTTP 200 with an empty body (application/json)"},
		{"html", "text/html; charset=utf-8", "<html>", "(text/html)"},
		{"no content type", "", "<html>", "(no content type)"},
		{"control character", "text/\x1bhtml", "<html>", `(text/\x1bhtml)`},
		{"not a response", "application/json", `{"jsonrpc":"2.0","method":"x"}`, "not a JSON-RPC response"},
		{"response", "application/json", `{"jsonrpc":"2.0","id":null,"error":{}}`, ""},
	}
	for _, c := range cases {
		resp := &http.Response{StatusCode: 200, Header: http.Header{}}
		if c.contentType != "" {
			resp.Header.Set("Content-Type", c.contentType)
		}
		got := NoResponseReason(resp, []byte(c.body), 1<<20)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: reason %q, want %q", c.name, got, c.want)
		}
	}
}
