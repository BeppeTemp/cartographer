package lint

import (
	"strings"
	"testing"
	"time"
)

const escPage = `# T\n\n## Setup\n\nRun it.\n\n- one\n- two\n`

// AC-write-guards-1 and AC-write-guards-16: the signature, and the legitimate
// uses of the two characters that are not reported.
func TestEscapedNewlineFindings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"one json line", escPage, true},
		{"crlf", `# T\r\n\r\n## A\r\n\r\nText.`, true},
		{"mid-line before capital", "Intro.\\nNext sentence here.\\nAnd Another one.", true},
		{"single hit", `# T\n## A`, false},
		{"escaped backslash", `# T\\n## A\\n- x`, false},
		{"inside a fence", "# T\n\n```\n" + escPage + "\n```\n", false},
		{"inside a span", "# T\n\nUse `\\n\\n## A\\n- x` here.\n", false},
		{"clean page", "# T\n\n## A\n\ntext\n", false},
		{"lone escaped quote", "# T\n\nHe said \\\"hi\\\" twice.\n", false},
		// AC-write-guards-16: legitimate uses of the two characters.
		{"windows path", `Open C:\data\new\notes now.`, false},
		{"unc path", `Share \\srv\netshare\nfs is mounted.`, false},
		{"latex", "$\\nabla f \\neq 0$ and $\\nu$.", false},
		{"regex explained in lines", "# T\n\n## Regex\n\nSplit on \\n\\n to get blocks.\nThen go on.\n", false},
	}
	for _, c := range cases {
		got := escapedNewlineFindings("a.md", c.body)
		if (len(got) == 1) != c.want {
			t.Errorf("%s: findings = %v, want reported %v", c.name, got, c.want)
		}
		if c.want && len(got) == 1 {
			f := got[0]
			if f.Check != "escaped_newlines" || f.Count < 2 || f.Fix == nil || f.Fix.Kind != FixUnescapeNewlines || f.Fix.Field != "body" || f.Fix.To != "" {
				t.Errorf("%s: finding = %+v", c.name, f)
			}
		}
		if !c.want {
			// AC-write-guards-16: a repair leaves the page as it is, because it
			// has no finding to act on; UnescapeNewlines alone is not asked.
			if len(got) != 0 {
				t.Errorf("%s: reported", c.name)
			}
		}
	}
}

// The message is constant: the write gate compares findings by it.
func TestEscapedNewlineMessageIsConstant(t *testing.T) {
	t.Parallel()
	a := escapedNewlineFindings("a.md", escPage)
	b := escapedNewlineFindings("a.md", escPage+`- three\n- four\n`)
	if len(a) != 1 || len(b) != 1 || a[0].Message != b[0].Message || a[0].Count >= b[0].Count {
		t.Fatalf("a=%v b=%v", a, b)
	}
}

func TestUnescapeNewlines(t *testing.T) {
	t.Parallel()
	got, ok := UnescapeNewlines(`# T\n\nHe said \"hi\".\r\n- a`)
	if !ok || got != "# T\n\nHe said \"hi\".\n- a" {
		t.Fatalf("got %q %v", got, ok)
	}
	// Idempotent: the result has no hit.
	if again, ok := UnescapeNewlines(got); ok || again != got {
		t.Fatalf("second run = %q %v", again, ok)
	}
	// Code is left as written; an escaped backslash is not a hit.
	in := "a\\nB\\n`x\\ny`\n\\\\n"
	got, ok = UnescapeNewlines(in)
	if !ok || got != "a\nB\n`x\\ny`\n\\\\n" {
		t.Fatalf("got %q %v", got, ok)
	}
	// AC-write-guards-2: \" alone is not touched, and not reported.
	lone := "say \\\"hi\\\"\n"
	if got, ok := UnescapeNewlines(lone); ok || got != lone {
		t.Fatalf("lone quote rewritten: %q", got)
	}
	if len(escapedNewlineFindings("a.md", lone)) != 0 {
		t.Fatal("lone quote reported")
	}
	// The unescaped page no longer carries the signature.
	if f := escapedNewlineFindings("a.md", strings.Repeat("x", 3)+"\n"); len(f) != 0 {
		t.Fatal("clean")
	}
	fixed, _ := UnescapeNewlines(escPage)
	if len(escapedNewlineFindings("a.md", fixed)) != 0 || strings.Contains(fixed, `\n`) {
		t.Fatalf("fixed = %q", fixed)
	}
}

func TestEscapedNewlinesRegistry(t *testing.T) {
	t.Parallel()
	s, ok := Spec("escaped_newlines")
	if !ok || s.AutoRepairSafe || !s.ExplicitRepairOnly || !s.OnWrite || !s.AvoidableAtWrite || len(s.FixKinds) == 0 {
		t.Fatalf("spec = %+v", s)
	}
	for _, sp := range registry {
		if sp.ExplicitRepairOnly && (sp.AutoRepairSafe || len(sp.FixKinds) == 0) {
			t.Errorf("%s: explicit-only must be fixable and not auto-safe", sp.Name)
		}
		if sp.ExplicitRepairOnly != (sp.Name == "escaped_newlines") {
			t.Errorf("%s: ExplicitRepairOnly = %v", sp.Name, sp.ExplicitRepairOnly)
		}
	}
	// AC-write-guards-4 and -17: never in the unattended set, still fixable.
	for _, c := range AutoRepairOrder {
		if c == "escaped_newlines" {
			t.Fatal("in AutoRepairOrder")
		}
	}
	found := false
	for _, c := range FixableChecks {
		found = found || c == "escaped_newlines"
	}
	if !found || !ExplicitRepairOnly("escaped_newlines") || ExplicitRepairOnly("repeated_link") {
		t.Fatal("FixableChecks / ExplicitRepairOnly")
	}
}

// A body of \n\" repeated has as many line breaks as \" cuts: the merge of the
// two lists must stay linear. The check is the ratio of the time on 4n
// repetitions to the time on n (about 4 when linear, about 16 when quadratic),
// not an absolute bound that a loaded or race-instrumented host can exceed.
func TestUnescapeNewlinesLargeBodyIsFast(t *testing.T) {
	t.Parallel()
	const n = 16 << 10
	mk := func(reps int) string { return "# T\\n\\n" + strings.Repeat(`\n\"`, reps) }
	best := func(body string) time.Duration {
		var min time.Duration
		for i := 0; i < 5; i++ {
			start := time.Now()
			got, ok := UnescapeNewlines(body)
			d := time.Since(start)
			if !ok || !strings.HasPrefix(got, "# T\n\n\n\"") || strings.Contains(got, `\`) {
				t.Fatalf("unexpected output %q", got[:20])
			}
			if i == 0 || d < min {
				min = d
			}
		}
		return min
	}
	small, large := best(mk(n)), best(mk(4*n))
	if small <= 0 {
		small = time.Microsecond
	}
	if ratio := float64(large) / float64(small); ratio > 8 {
		t.Fatalf("UnescapeNewlines is not linear: %d reps took %v, %d reps took %v (ratio %.1f)", n, small, 4*n, large, ratio)
	}
}
