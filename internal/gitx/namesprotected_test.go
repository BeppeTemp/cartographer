package gitx

import "testing"

// #2875: only the remote's own reason names a protected branch, never git's
// framing (the URL, the ref names) and never "unprotected".
func TestNamesProtectedBranch(t *testing.T) {
	const frame = "git push origin main: exit status 1: "
	cases := []struct {
		name, out string
		want      bool
	}{
		{"github", frame + "remote: error: GH006: Protected branch update failed\nTo https://forge.example.com/g/kb-a.git\n ! [remote rejected] main -> main (protected branch hook declined)", true},
		{"gitlab", "remote: GitLab: You are not allowed to push code to protected branches on this project.\n ! [remote rejected] main -> main (pre-receive hook declined)", true},
		{"policy", "remote: rejected by policy: protected\n ! [remote rejected] main -> main (pre-receive hook declined)", true},
		{"parenthesis only", " ! [remote rejected] main -> main (branch is protected)", true},
		{"author reason", frame + "remote: author not a member: Cartographer\nTo https://forge.example.com/g/kb-a.git\n ! [remote rejected] main -> main (pre-receive hook declined)", false},
		{"url with protected", frame + "remote: author not a member: Cartographer\nTo https://forge.example.com/g/protected-kb.git\n ! [remote rejected] main -> main (pre-receive hook declined)", false},
		{"ref with protected", "remote: author not a member\n ! [remote rejected] protected -> protected (pre-receive hook declined)", false},
		{"unprotected", "remote: the branch is unprotected, but the author is not a member\n ! [remote rejected] main -> main (pre-receive hook declined)", false},
		{"bare", "remote: \n ! [remote rejected] main -> main (pre-receive hook declined)", false},
	}
	for _, c := range cases {
		if got := NamesProtectedBranch(c.out); got != c.want {
			t.Errorf("%s: NamesProtectedBranch = %v, want %v", c.name, got, c.want)
		}
	}
}
