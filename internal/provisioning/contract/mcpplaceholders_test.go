package contract

import (
	"strings"
	"testing"
)

func TestParseMCPServerSpecAcceptsAPlaceholderCommand(t *testing.T) {
	for _, c := range []string{`{{repo:tool}}/bin/serve`, `{{path:bin}}`} {
		if _, err := ParseMCPServerSpec("s", []byte(`{"type":"stdio","command":"`+c+`"}`)); err != nil {
			t.Errorf("command %q: %v", c, err)
		}
	}
	for _, c := range []string{`serve{{repo:tool}}`, `bin/{{repo:tool}}`, `{{repo:tool}}; rm`} {
		if _, err := ParseMCPServerSpec("s", []byte(`{"type":"stdio","command":"`+c+`"}`)); err == nil {
			t.Errorf("command %q was accepted", c)
		}
	}
}

func TestExpandMCPSpecIsOnTheParsedStringsAndLeavesTheInputAlone(t *testing.T) {
	spec, err := ParseMCPServerSpec("s", []byte(`{"type":"stdio","command":"srv","args":["{{path:a}}","{{\\path:a}}","{{path:<name>}}"],"env_literal":{"K":"{{path:a}}"}}`))
	if err != nil {
		t.Fatal(err)
	}
	win := `C:\Users\me\"quoted"`
	got, un := ExpandMCPSpec(spec, func(_, _ string) (string, bool) { return win, true })
	if len(un) != 0 || got.Args[0] != win || got.EnvLiteral["K"] != win {
		t.Fatalf("expansion: %+v %v", got, un)
	}
	if got.Args[1] != "{{path:a}}" || got.Args[2] != "{{path:<name>}}" {
		t.Errorf("an escaped placeholder or metasyntax was resolved: %q", got.Args)
	}
	if spec.Args[0] != "{{path:a}}" || spec.EnvLiteral["K"] != "{{path:a}}" {
		t.Errorf("the input was modified: %+v", spec)
	}
	_, un = ExpandMCPSpec(spec, func(string, string) (string, bool) { return "", false })
	if strings.Join(un, ",") != "path:a" {
		t.Errorf("unresolved = %v, want the key once", un)
	}
}
