package main

import (
	"os/exec"
	"testing"
)

// A local path is quoted for POSIX through sh, and is not printed in a command
// on Windows when it holds a character PowerShell or cmd.exe reads.
func TestPathArgRoundTripsThroughSh(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, in := range []string{"/plain space", "/plain", "it's", "a\nb", "-n", "a\"b$c`d", "x;id", "$(id)", "~", "%x", "a|b", "a&b", "a>b", "a,b", "a=b", "a@b"} {
		arg, ok := pathArg("linux", in)
		if !ok {
			t.Fatalf("linux refused %q", in)
		}
		out, err := exec.Command(sh, "-c", "printf %s "+arg).Output()
		if err != nil || string(out) != in {
			t.Errorf("pathArg(%q) = %q -> %q (%v)", in, arg, out, err)
		}
	}
	for _, in := range []string{"~", "%x", "a,b", "a=b", "a@b", "a b"} {
		if arg, _ := pathArg("linux", in); arg == in {
			t.Errorf("pathArg(%q) left the word bare", in)
		}
	}
}

func TestPathArgWindowsRefusesShellCharacters(t *testing.T) {
	for _, in := range []string{"it's", "a\u2018;calc;\u2019b", "x\u201a", "x\u201b", "a&calc", "a|b", "a`b", "$env:X", "a;b", "a,b", "a\nb", "a\rb", "a\"b", "a>b"} {
		if arg, ok := pathArg("windows", in); ok {
			t.Errorf("windows printed %q as %q", in, arg)
		}
		if hintable("windows", "/fine", in) {
			t.Errorf("hintable accepted %q", in)
		}
	}
	if arg, ok := pathArg("windows", `C:\My KBs\kb-a`); !ok || arg != `'C:\My KBs\kb-a'` {
		t.Errorf("windows path with a space = %q %v", arg, ok)
	}
	if arg, ok := pathArg("windows", "C:/kb-a"); !ok || arg != "C:/kb-a" {
		t.Errorf("plain windows path = %q %v", arg, ok)
	}
}

// A key that came from a KB is printed in a command only as a plain word, on
// every OS.
func TestKeyArgPlainWordsOnly(t *testing.T) {
	for _, in := range []string{"path:data", "repo:org/x", "repo:a.b_c-d"} {
		if got, ok := keyArg(in); !ok || got != in {
			t.Errorf("keyArg(%q) = %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "-n", "path:a b", "x\u2019;calc;\u2018y", "x&calc", "x'y", "$(id)", "a,b", "a=b", "a@b", "~", "%x", "a\nb", "a|b"} {
		if got, ok := keyArg(in); ok {
			t.Errorf("keyArg(%q) printed %q", in, got)
		}
	}
}
