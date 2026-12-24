package secretscan

import (
	"strings"
	"testing"
)

// Test tokens are fake but format-valid and are ALWAYS assembled at runtime
// from parts: a literal token in a source file trips GitHub push protection and
// the privacy net (D259, D1202). The per-format table lives in internal/lint.

func rep(s string, n int) string { return strings.Repeat(s, n) }

func TestFind_SpanIsTheToken(t *testing.T) {
	t.Parallel()
	toks := map[string]string{
		"GitHub token":      "ghp_" + rep("a1B2", 9),
		"AWS access key id": "AKIA" + rep("AB23", 4),
		"Stripe key":        "sk_live_" + rep("aB3d", 6),
	}
	for kind, tok := range toks {
		text := "intro\nkey: " + tok + " and more\n"
		ms := Find(text)
		if len(ms) != 1 || ms[0].Kind != kind || ms[0].Line != 2 {
			t.Fatalf("%s: %+v", kind, ms)
		}
		m := ms[0]
		if m.Start < 0 || m.End > len(text) || m.Start >= m.End || text[m.Start:m.End] != tok {
			t.Errorf("%s: span %d..%d is %q", kind, m.Start, m.End, text[m.Start:m.End])
		}
	}
}

func TestFind_PEMSpan(t *testing.T) {
	t.Parallel()
	key := rep("MIIEowIBAAKCAQEA", 2)
	hdr := "-----BEGIN RSA PRIVATE KEY-----"
	for name, c := range map[string]struct{ text, want string }{
		"with END":    {"before\n" + hdr + "\n" + key + "\n" + key + "\n-----END RSA PRIVATE KEY-----\nafter\n", hdr + "\n" + key + "\n" + key + "\n-----END RSA PRIVATE KEY-----"},
		"without END": {hdr + "\n" + key + "\ntrailing prose\n", hdr + "\n" + key},
		"encrypted":   {hdr + "\nProc-Type: 4,ENCRYPTED\n\n" + key + "\n", hdr + "\nProc-Type: 4,ENCRYPTED\n\n" + key},
	} {
		ms := Find(c.text)
		if len(ms) != 1 || ms[0].Kind != "PEM private key" || c.text[ms[0].Start:ms[0].End] != c.want {
			t.Errorf("%s: %+v", name, ms)
		}
	}
	if ms := Find(hdr + "\n" + rep("A", 32) + "\n"); len(ms) != 0 {
		t.Errorf("placeholder key matched: %+v", ms)
	}
}

// AC-write-cost-graph-cache-3: one token per prefix of the table, so the
// prefix filter of Find cannot drop a format.
func TestFind_EveryPrefixIsFound(t *testing.T) {
	t.Parallel()
	type tc struct{ kind, tok string }
	var cases []tc
	for _, c := range []string{"p", "o", "u", "s"} {
		cases = append(cases, tc{"GitHub token", "gh" + c + "_" + rep("a1B2", 9)})
	}
	for _, p := range []string{"AK" + "IA", "AS" + "IA"} {
		cases = append(cases, tc{"AWS access key id", p + rep("AB23", 4)})
	}
	for _, c := range []string{"a", "b", "p", "r"} {
		cases = append(cases, tc{"Slack token", "xo" + "x" + c + "-" + rep("12aB", 4)})
	}
	for _, c := range []string{"s", "r"} {
		cases = append(cases, tc{"Stripe key", c + "k_" + "live_" + rep("aB3d", 6)})
	}
	cases = append(cases,
		tc{"GitHub token", "github" + "_pat_" + rep("a1", 11) + "_" + rep("b", 1) + rep("2c", 29)},
		tc{"GitLab token", "glp" + "at-" + rep("aB3d", 5)},
		tc{"Anthropic API key", "sk-" + "ant-api03-" + rep("aB3d", 20)},
		tc{"OpenAI API key", "sk-" + "proj-" + rep("aB3d", 10)},
		tc{"OpenAI API key", "sk" + "-" + rep("aB3d", 12)},
		tc{"Google API key", "AI" + "za" + rep("aB3de", 7)},
		tc{"age secret key", "AGE-SECRET" + "-KEY-1" + rep("QPZRY9X8GF", 5) + "QPZRY9X8"},
	)
	for _, c := range cases {
		text := "key: " + c.tok + " end\n"
		ms := Find(text)
		if len(ms) != 1 || ms[0].Kind != c.kind || text[ms[0].Start:ms[0].End] != c.tok {
			t.Errorf("%s token of prefix %.4s: %d matches", c.kind, c.tok, len(ms))
		}
	}
}
