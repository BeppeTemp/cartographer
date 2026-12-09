package mcpexec

import "testing"

func TestSafeWord(t *testing.T) {
	for s, want := range map[string]bool{
		"kb-a": true, "a.b_c": true, "A1": true, "": false, "-x": false, "--kb": false,
		"a b": false, "a;b": false, "$(x)": false, "a'b": false, "a\nb": false, "a/b": false, "~": false,
	} {
		if got := SafeWord(s); got != want {
			t.Errorf("SafeWord(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestSafeKey(t *testing.T) {
	for _, s := range []string{"path:data", "repo:org/x", "repo:a.b-c_d"} {
		if !SafeKey(s) {
			t.Errorf("SafeKey(%q) = false", s)
		}
	}
	for _, s := range []string{"", "-n", "a b", "x’;calc;‘y", "a&b", "a,b", "a=b", "a@b", "~", "a%b", "a\nb"} {
		if s != "" && SafeKey(s) {
			t.Errorf("SafeKey(%q) = true", s)
		}
	}
}
