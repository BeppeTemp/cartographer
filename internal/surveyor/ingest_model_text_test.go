package surveyor

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// What the KB receives of a failed model call: the unit's note, the feed_error
// of a Source. Neither holds a word of the endpoint, whatever it repeats.
func modelEndpointEchoing(t *testing.T, key string) (*httptest.Server, func() Model) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte("endpoint words: " + url.QueryEscape(key) + " " + key))
	}))
	t.Cleanup(srv.Close)
	return srv, func() Model {
		var sink logSink
		m, err := NewOpenAI(srv.URL, key, "m", WithRetryDelay(time.Millisecond), WithLogf(sink.logf))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
}

func TestIngestUnitNoteHoldsNoTextOfTheModelEndpoint(t *testing.T) {
	const key = "fakeCANARY+ab/cd=="
	_, model := modelEndpointEchoing(t, key)
	k := newIKB()
	k.src("s/a", nil)
	k.unit("u/1", "s/a", "open", "any", nil)
	in := newInst(t, TierSmall)
	if _, err := in.Run(context.Background(), next(t, in, k), rtFor(k, model(), "docs-aa")); err == nil {
		t.Fatal("the run did not fail")
	}
	body := k.pages["u/1"].body
	if !strings.Contains(body, "Surveyor note") || !strings.Contains(body, "HTTP 400") ||
		strings.Contains(body, "endpoint words") || strings.Contains(body, "CANARY") {
		t.Errorf("the unit's page: %s", body)
	}
}

func TestPollFeedErrorHoldsNoTextOfTheModelEndpoint(t *testing.T) {
	const key = "fakeCANARY+ab/cd=="
	_, model := modelEndpointEchoing(t, key)
	e := newPollEnv(t, Config{})
	_, err := model().Complete(context.Background(), Request{})
	if err == nil {
		t.Fatal("no error")
	}
	e.model.err = err
	_, _, perr := e.poll()
	if perr == nil {
		t.Fatal("the poll did not fail")
	}
	fe, _ := e.feed()["feed_error"].(string)
	if !strings.HasPrefix(fe, "model_failed: entry pg/a.md: ") || !strings.Contains(fe, "HTTP 400") ||
		strings.Contains(fe, "endpoint words") || strings.Contains(fe, "CANARY") || strings.Contains(perr.Error(), "endpoint words") {
		t.Errorf("feed_error %q, run error %q", fe, perr)
	}
}

// A model endpoint that redirects to a Location it chose, with the key in base64:
// neither the unit's note nor the error of the run holds it.
func TestIngestUnitNoteHoldsNoTextOfAModelRedirect(t *testing.T) {
	const key = "fakeCANARY+ab/cd=="
	b64 := base64.StdEncoding.EncodeToString([]byte(key))
	for name, location := range map[string]string{
		"unparseable": "http://[" + b64 + "/x",
		"undialable":  "http://" + strings.ToLower(strings.NewReplacer("+", "-", "/", "_", "=", "").Replace(b64)) + ".invalid:1/x",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(302)
		}))
		m, err := NewOpenAI(srv.URL, key, "m", WithRetryDelay(time.Millisecond), WithLogf(func(string, ...any) {}))
		if err != nil {
			t.Fatal(err)
		}
		k := newIKB()
		k.src("s/a", nil)
		k.unit("u/1", "s/a", "open", "any", nil)
		in := newInst(t, TierSmall)
		_, runErr := in.Run(context.Background(), next(t, in, k), rtFor(k, m, "docs-aa"))
		srv.Close()
		body := k.pages["u/1"].body
		if runErr == nil || !strings.Contains(body, "Surveyor note") || strings.Contains(strings.ToLower(body+runErr.Error()), strings.ToLower(b64[:8])) {
			t.Errorf("%s: run error %v, page %s", name, runErr, body)
		}
	}
}
