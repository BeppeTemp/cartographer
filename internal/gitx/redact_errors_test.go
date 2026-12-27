package gitx

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A remote with userinfo never reaches error text: the clone and the probes
// name the redacted form, and git output echoing the raw URL is scrubbed.
const credRemote = "http://user:s3cr3t@127.0.0.1:1/x.git"

func TestCloneErrorRedactsRemoteCredentials(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := Clone(ctx, credRemote, filepath.Join(t.TempDir(), "dest"))
	if err == nil {
		t.Fatal("clone of an unreachable remote succeeded")
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("clone error leaks the credential: %v", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1:1/x.git") {
		t.Fatalf("clone error lost the redacted remote: %v", err)
	}
}

// AC-three-small-guards-3: a failed clone of a remote that is not shown names
// neither the password nor its cut form.
func TestCloneErrorOfRemoteNotShown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := Clone(ctx, "https://bot:pa?ss@host.invalid/kb.git", filepath.Join(t.TempDir(), "dest"))
	if err == nil {
		t.Fatal("clone of an unreachable remote succeeded")
	}
	msg := err.Error()
	if strings.Contains(msg, "pa?ss") || strings.Contains(msg, "bot:pa") || !strings.Contains(msg, "[remote not shown]") {
		t.Fatalf("clone error = %v", err)
	}
}

func TestProbeErrorsRedactRemoteCredentials(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := lsRemoteProbe(ctx, credRemote); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("lsRemoteProbe error = %v, want a redacted error", err)
	}
	if _, err := ProbeRemoteContent(ctx, credRemote); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("ProbeRemoteContent error = %v, want a redacted error", err)
	}
}

func TestCloneErrorScrubsRawRemoteFromOutputAndTimeout(t *testing.T) {
	out := cloneError(context.Background(), credRemote, "/d", context.DeadlineExceeded, "fatal: unable to access '"+credRemote+"'")
	if strings.Contains(out.Error(), "s3cr3t") {
		t.Fatalf("cloneError leaks: %v", out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := cloneError(ctx, credRemote, "/d", context.Canceled, ""); strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("timeout cloneError leaks: %v", err)
	}
}

func TestRedactRemoteText(t *testing.T) {
	if got := RedactRemoteText("see "+credRemote+" now", credRemote); strings.Contains(got, "s3cr3t") {
		t.Fatalf("RedactRemoteText = %q", got)
	}
	if got := RedactRemoteText("plain", "git@host:o/r.git"); got != "plain" {
		t.Fatalf("got %q", got)
	}
}

func TestRedactRemoteTextCoversEchoedForms(t *testing.T) {
	remote := "https://u:p4ss@h.example.com/r.git?token=T0K"
	for _, echoed := range []string{remote, "https://h.example.com/r.git?token=T0K"} {
		got := RedactRemoteText("fatal: unable to access '"+echoed+"/': nope", remote)
		if strings.Contains(got, "p4ss") || strings.Contains(got, "T0K") {
			t.Errorf("RedactRemoteText(%q) = %q", echoed, got)
		}
	}
}

func TestScrubWriterRedactsAcrossWrites(t *testing.T) {
	var out strings.Builder
	w := &scrubWriter{w: &out, remote: credRemote}
	line := "fatal: unable to access '" + credRemote + "'\r"
	for i := 0; i < len(line); i += 7 {
		end := i + 7
		if end > len(line) {
			end = len(line)
		}
		_, _ = w.Write([]byte(line[i:end]))
	}
	w.Write([]byte("tail " + credRemote))
	w.Flush()
	if strings.Contains(out.String(), "s3cr3t") || !strings.Contains(out.String(), "127.0.0.1:1/x.git") {
		t.Fatalf("scrubWriter output = %q", out.String())
	}
}

// The last "@" of a remote that is not shown may sit in its query: the token
// before the first one is still a secret.
func TestRedactRemoteText_NotShownWithAtInQuery(t *testing.T) {
	for _, c := range []struct{ remote, secret string }{
		{"https://tok-SECRET@host.example.com/kb.git?mail=a@b", "tok-SECRET"},
		{"https://tok-SECRET@host.example.com/kb.git#a@b", "tok-SECRET"},
		{"https://bot:pa-SECRET@host.example.com/kb.git?mail=a@b", "pa-SECRET"},
		{"https://bot:pa/SECRET@host.example.com/kb.git?mail=a@b", "pa/SECRET"},
		{"https://bot:pa-?SECRET@host.example.com/kb.git?mail=a@b", "pa-?SECRET"},
	} {
		text := "fatal: unable to access 'https://" + c.secret + "@host.example.com/kb.git/': token " + c.secret
		if got := RedactRemoteText(text, c.remote); strings.Contains(got, c.secret) {
			t.Errorf("RedactRemoteText(_, %q) = %q", c.remote, got)
		}
	}
}

// git echoes a URL without its userinfo and with the query: a credential in the
// query of a remote that is not shown goes with it.
func TestRedactRemoteText_NotShownEchoedWithoutUserinfo(t *testing.T) {
	const query = "?mail=a@b&token=SECRET"
	for _, c := range []struct{ remote, echoed string }{
		{"https://tok@host.example.com/kb.git", "https://host.example.com/kb.git"},
		{"https://bot:pa/ss@host.example.com/kb.git", "https://host.example.com/kb.git"},
		{"https://tok@host.example.com/@sub/kb.git", "https://host.example.com/@sub/kb.git"},
		{"https://bot:pa?ss@host.example.com/kb.git", "https://host.example.com/kb.git"},
		{"https://bot:p@a?ss@host.example.com/kb.git", "https://host.example.com/kb.git"},
	} {
		text := "fatal: unable to access '" + c.echoed + query + "/': refused"
		if got := RedactRemoteText(text, c.remote+query); strings.Contains(got, "SECRET") {
			t.Errorf("RedactRemoteText(_, %q) = %q", c.remote+query, got)
		}
	}
}

// What follows the last "@" may begin the userinfo too: replacing that short
// form first would leave the rest of the token.
func TestRedactRemoteText_NotShownShortFormKeepsUserinfoWhole(t *testing.T) {
	const text = "fatal: could not read Password for 'https://bSECRETVALUE@host'"
	for _, remote := range []string{
		"https://bSECRETVALUE@host/kb.git?mail=a@b",
		"https://%62SECRETVALUE@host/kb.git?mail=a@b",
	} {
		if got := RedactRemoteText(text, remote); strings.Contains(got, "SECR") || strings.Contains(got, "VALUE") {
			t.Errorf("RedactRemoteText(_, %q) = %q", remote, got)
		}
	}
}

// A trailing "@" must not turn the bare scheme into a form to replace.
func TestEchoedWithoutUserinfo_TrailingAt(t *testing.T) {
	for _, f := range echoedWithoutUserinfo("https://bot@host.example.com/kb.git?a=@") {
		if f == "https://" {
			t.Errorf("forms hold the bare scheme")
		}
	}
}
