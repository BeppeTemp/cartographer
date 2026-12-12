package mcpexec

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

const maskVal = "s3cr3t-value-1"

func maskRun(t *testing.T, values []string, chunks ...string) string {
	t.Helper()
	var buf bytes.Buffer
	m := NewMaskWriter(&buf, values)
	for _, c := range chunks {
		if n, err := m.Write([]byte(c)); err != nil || n != len(c) {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// AC-secrets-run-31
func TestMaskWriter_ReplacesAcrossBoundaries(t *testing.T) {
	in := "a " + maskVal + " b " + maskVal + "\n"
	want := "a <redacted> b <redacted>\n"
	if got := maskRun(t, []string{maskVal}, in); got != want {
		t.Fatalf("whole = %q", got)
	}
	for off := 0; off <= len(in); off++ {
		if got := maskRun(t, []string{maskVal}, in[:off], in[off:]); got != want {
			t.Fatalf("split at %d = %q", off, got)
		}
	}
	var chunks []string
	for i := 0; i < len(in); i++ {
		chunks = append(chunks, in[i:i+1])
	}
	if got := maskRun(t, []string{maskVal}, chunks...); got != want {
		t.Fatalf("byte by byte = %q", got)
	}
}

func TestMaskWriter_TrimmedFormAndMultiLine(t *testing.T) {
	v := "line-one-secret\nline-two-secret\n"
	got := maskRun(t, []string{v}, "x line-one-secret\nline-two-secret y line-two-secret z\n")
	if strings.Contains(got, "secret") {
		t.Fatalf("leak: %q", got)
	}
	// the right-trimmed form, with a CRLF ending
	if got := maskRun(t, []string{"abcdefgh\r\n"}, "p abcdefgh q"); got != "p <redacted> q" {
		t.Fatalf("trimmed = %q", got)
	}
	// a short line of a multi-line value is not masked alone
	if got := maskRun(t, []string{"abc\nlongerline-xyz"}, "abc"); got != "abc" {
		t.Fatalf("short line = %q", got)
	}
}

func TestMaskWriter_PrefixAndOverlap(t *testing.T) {
	vals := []string{"abcdef", "abcdefghij"}
	if got := maskRun(t, vals, "abcdefghij abcdef abcdefgh"); got != "<redacted> <redacted> <redacted>gh" {
		t.Fatalf("prefix values = %q", got)
	}
	if got := maskRun(t, []string{"aabaab"}, "aaabaab"); got != "a<redacted>" {
		t.Fatalf("overlap = %q", got)
	}
	// a shorter value that could grow into a longer one waits for the longer
	if got := maskRun(t, vals, "abcdef", "ghij"); got != "<redacted>" {
		t.Fatalf("grow = %q", got)
	}
}

func TestMaskWriter_BinaryAndIdentity(t *testing.T) {
	bin := string([]byte{0, 1, 2, 0xff, 0xfe, '\n'})
	if got := maskRun(t, []string{maskVal}, bin); got != bin {
		t.Fatalf("binary = %q", got)
	}
	if got := maskRun(t, nil, "plain ", maskVal); got != "plain "+maskVal {
		t.Fatalf("no value = %q", got)
	}
	if got := maskRun(t, []string{""}, "x"); got != "x" {
		t.Fatalf("empty value = %q", got)
	}
}

// AC-secrets-run-32
func TestMaskWriter_HeldTailCloseAbortNeverTime(t *testing.T) {
	var buf bytes.Buffer
	m := NewMaskWriter(&buf, []string{maskVal})
	m.Write([]byte("ok s3cr3t"))
	if buf.String() != "ok " {
		t.Fatalf("emitted %q, want the tail held", buf.String())
	}
	time.Sleep(50 * time.Millisecond)
	if buf.String() != "ok " {
		t.Fatalf("a timer flushed the held tail: %q", buf.String())
	}
	m.Close()
	if buf.String() != "ok s3cr3t" {
		t.Fatalf("Close = %q, want the tail flushed", buf.String())
	}

	buf.Reset()
	m = NewMaskWriter(&buf, []string{maskVal})
	m.Write([]byte("ok s3cr3t"))
	m.Abort()
	m.Write([]byte("-value-1"))
	m.Close()
	if buf.String() != "ok " {
		t.Fatalf("Abort = %q, want the tail dropped", buf.String())
	}

	// a value ending the stream is replaced at Close, not held forever
	if got := maskRun(t, []string{maskVal}, "end "+maskVal); got != "end <redacted>" {
		t.Fatalf("value at end = %q", got)
	}
}

// AC-secrets-run-33
func TestMaskWriter_SplitBetweenStreamsPasses(t *testing.T) {
	var out, errb bytes.Buffer
	mo, me := NewMaskWriter(&out, []string{maskVal}), NewMaskWriter(&errb, []string{maskVal})
	mo.Write([]byte(maskVal[:6]))
	me.Write([]byte(maskVal[6:]))
	mo.Close()
	me.Close()
	if out.String()+errb.String() != maskVal {
		t.Fatalf("got %q + %q: the pinned limit changed", out.String(), errb.String())
	}
}

func TestMaskWriter_ConcurrentWriters(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		var buf bytes.Buffer
		m := NewMaskWriter(&buf, []string{maskVal})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m.Write([]byte("x " + maskVal[:5]))
				m.Write([]byte(maskVal[5:] + " "))
			}
			m.Close()
			if strings.Contains(buf.String(), maskVal) {
				t.Errorf("leak")
			}
		}()
	}
	wg.Wait()
}
