package main

import (
	"os/exec"
	"testing"
)

func TestShellQuoteRoundTripsThroughSh(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, in := range []string{"path:plain space key", "path:plain", "it's", "a\nb", "a\tb", "-n", "--flag x", "a\"b$c`d", ""} {
		out, err := exec.Command(sh, "-c", "printf %s "+shellArg(in)).Output()
		if err != nil || string(out) != in {
			t.Errorf("shellArg(%q) = %q -> %q (%v)", in, shellArg(in), out, err)
		}
	}
	if shellArg("path:plain") != "path:plain" {
		t.Error("plain key was quoted")
	}
}
