package main

import (
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// A remote that holds a credential in its query, or a password with no path, is
// mounted under a name without it: neither the log nor the skipped KBs show it.
func TestBootstrapKBs_RemoteCredentialIsNotInTheNameOrTheLog(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	t.Setenv("K_SERVICE", "")
	cfg := poolConfig(t.TempDir(),
		config.KBSpec{Remote: "http://127.0.0.1:1/team/kb.git?private_token=FAKEQUERYTOKEN"},
		config.KBSpec{Remote: "http://bot:FAKEPASSWORD@127.0.0.1:1"},
		config.KBSpec{Remote: "http://t?FAKEHIDDEN@127.0.0.1:1/team/kb.git"},
	)
	bs := bootstrapKBs(cfg, func(string) {})
	for _, secret := range []string{"FAKEQUERYTOKEN", "FAKEPASSWORD", "FAKEHIDDEN"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("%s is in the log:\n%s", secret, buf.String())
		}
		for _, name := range bs.skipped.Names() {
			if row, _ := bs.skipped.Lookup(name); strings.Contains(name+row.Reason, secret) {
				t.Errorf("%s is in the skipped KB %q: %s", secret, name, row.Reason)
			}
		}
	}
	if len(bs.skipped.Names()) == 0 {
		t.Fatalf("no KB was skipped; log:\n%s", buf.String())
	}
}

// `kb clone` of such a remote names no credential in what it prints.
func TestCmdKBClone_RemoteCredentialIsNotInTheError(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	for _, remote := range []string{
		"http://127.0.0.1:1/team/kb.git?private_token=FAKEQUERYTOKEN",
		"http://bot:FAKEPASSWORD@127.0.0.1:1",
		"http://t?FAKEHIDDEN@127.0.0.1:1/team/kb.git",
	} {
		var code int
		errOut := withStderr(t, func() {
			withStdout(t, func() {
				code = cmdKBClone([]string{remote, "--data", t.TempDir(), "--config", t.TempDir() + "/c.yaml"})
			})
		})
		if code == 0 {
			t.Errorf("%s: cloned", remote)
		}
		for _, secret := range []string{"FAKEQUERYTOKEN", "FAKEPASSWORD", "FAKEHIDDEN"} {
			if strings.Contains(errOut, secret) {
				t.Errorf("%s: %s is in the error:\n%s", remote, secret, errOut)
			}
		}
	}
}
