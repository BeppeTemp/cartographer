package mcpexec

import (
	"io"
	"sort"
	"strings"
	"sync"
)

// maskLineMin is the shortest line of a multi-line value masked on its own.
const maskLineMin = 8

// MaskWriter replaces known secret values in a stream, whatever the sizes of
// the writes that carry them. It is for one stream: stdout and stderr each get
// their own writer, so a value split between the two is not caught (a pinned
// limit, not a bug).
//
// It holds back only the tail of the data that is a proper prefix of some
// value, and emits the rest at once. The held tail is NEVER flushed by a
// timer: a timed flush would emit a prefix of a secret. It leaves only at the
// next write that decides it, at Close (passed through the replacement) or
// never (Abort drops it).
type MaskWriter struct {
	mu       sync.Mutex
	w        io.Writer
	patterns []string // longest first, no empty, no duplicate
	held     []byte
	done     bool
}

// NewMaskWriter masks values in what is written to w. Each value is masked in
// full and right-trimmed of trailing \r and \n (a sops value with a final
// newline is printed by `echo "$X"` without it); the lines of a multi-line
// value of 8 bytes or more are masked too. No usable value makes the writer a
// plain pass-through.
func NewMaskWriter(w io.Writer, values []string) *MaskWriter {
	seen := map[string]bool{}
	var pats []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			pats = append(pats, s)
		}
	}
	for _, v := range values {
		add(v)
		t := strings.TrimRight(v, "\r\n")
		add(t)
		if strings.Contains(t, "\n") {
			for _, line := range strings.Split(t, "\n") {
				line = strings.TrimRight(line, "\r")
				if len(line) >= maskLineMin {
					add(line)
				}
			}
		}
	}
	sort.SliceStable(pats, func(i, j int) bool { return len(pats[i]) > len(pats[j]) })
	return &MaskWriter{w: w, patterns: pats}
}

// Write masks p and writes what is decided to the underlying writer; it
// reports len(p) on success, as the bytes are consumed even when held.
func (m *MaskWriter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return len(p), nil
	}
	if len(m.patterns) == 0 {
		return m.w.Write(p)
	}
	buf := append(m.held, p...)
	m.held = nil
	out, rest := m.scan(buf, false)
	m.held = append([]byte(nil), rest...)
	if len(out) > 0 {
		if _, err := m.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Close ends the stream normally: the held tail, never a complete value, goes
// through the replacement and is flushed.
func (m *MaskWriter) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return nil
	}
	m.done = true
	if len(m.held) == 0 {
		return nil
	}
	out, _ := m.scan(m.held, true)
	m.held = nil
	if len(out) > 0 {
		_, err := m.w.Write(out)
		return err
	}
	return nil
}

// Abort ends the stream after a signal or a kill: the held tail is dropped
// (fail closed) and later writes are discarded.
func (m *MaskWriter) Abort() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.done = true
	m.held = nil
}

// scan replaces the values in buf and returns what can be emitted and the
// tail to hold (none when final).
func (m *MaskWriter) scan(buf []byte, final bool) (out, held []byte) {
	s := string(buf)
	var b strings.Builder
	for i := 0; i < len(s); {
		rest := s[i:]
		if !final && m.properPrefix(rest) {
			return []byte(b.String()), []byte(rest)
		}
		matched := false
		for _, p := range m.patterns {
			if strings.HasPrefix(rest, p) {
				b.WriteString(redactedText)
				i += len(p)
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(s[i])
			i++
		}
	}
	return []byte(b.String()), nil
}

// properPrefix reports whether rest is a proper prefix of some value: more
// data could still complete it.
func (m *MaskWriter) properPrefix(rest string) bool {
	for _, p := range m.patterns {
		if len(rest) < len(p) && strings.HasPrefix(p, rest) {
			return true
		}
	}
	return false
}
