package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
)

// A remote KB whose clone failed at start is skipped, not fatal (#1963), and
// the clone is attempted again with back-off: a network error that clears must
// not keep the KB out until someone restarts the server. The server has no live
// mount (its tables are built once), so a clone that finally succeeds ends the
// server gracefully with restartToMountExit and its supervisor starts it again,
// now with the KB on disk.

// restartToMountExit is the exit status of that restart: non-zero, because
// launchd (KeepAlive) and systemd (Restart=on-failure) restart a failed process only.
const restartToMountExit = 75

var errRestartToMount = errors.New("a skipped KB is cloned: restart to mount it")

// Back-off bounds of the clone retry; variables so a test shortens them.
var (
	cloneRetryFirst = 30 * time.Second
	cloneRetryMax   = 15 * time.Minute
)

// supervisedEnv is the explicit marker that something restarts this process
// when it exits non-zero: the service definitions set it (launchd, systemd) or
// pass --supervised (the Windows task), and an operator whose container has a
// restart policy sets it.
const supervisedEnv = "CARTOGRAPHER_SUPERVISED"

// supervisedProcess reports whether that is so. The marker wins; the rest are
// the heuristics for a service installed before it existed: a systemd unit
// (INVOCATION_ID), a launchd job (XPC_SERVICE_NAME is its label; a terminal has
// "0" or none), Kubernetes. A bare container is not: `docker run` has no
// restart policy unless the operator gave one, and then sets the marker.
func supervisedProcess(getenv func(string) string) bool {
	if v := getenv(supervisedEnv); v != "" {
		return v == "1" || strings.EqualFold(v, "true")
	}
	if getenv("INVOCATION_ID") != "" || getenv("KUBERNETES_SERVICE_HOST") != "" || getenv("K_SERVICE") != "" {
		return true
	}
	v := getenv("XPC_SERVICE_NAME")
	return v != "" && v != "0" && !strings.HasPrefix(v, "application.")
}

// requestRestartToMount ends the server for its supervisor to start it again
// with the cloned KB, or, run by hand, says a restart is needed and goes on:
// exiting would only stop a server nobody restarts.
func requestRestartToMount(name string, supervised bool, restartCh chan<- struct{}) {
	if !supervised {
		log.Printf("KB %q was cloned on retry: restart the server to mount it (it is not run by a service, so it keeps serving the other KBs)", name)
		return
	}
	log.Printf("KB %q was cloned on retry: the server restarts to mount it", name)
	select {
	case restartCh <- struct{}{}:
	default:
	}
}

// cloneRetry is a remote KB whose clone failed at start.
type cloneRetry struct {
	spec config.KBSpec
	name string
}

// retryClause ends the reason of a refusal: the server does try again, but the
// same answer comes back until someone changes what was refused.
const retryClause = "; a retry succeeds only once this is fixed"

// registryRefusal is a refusal of this server with a fixed text of this
// repository, safe to show a client. A value of it never holds a URL, a path or
// a word the remote printed.
type registryRefusal string

func (r registryRefusal) Error() string { return string(r) }

// scaffoldPushError is a push of a new scaffold that the remote refused or that
// did not reach it. It wraps nothing that precedes a push: a failed fetch would
// read as a refused one.
type scaffoldPushError struct {
	err error
	// published: the default branch is on the remote and only the entry's
	// branch was refused. The next attempt clones it, whatever the remote says
	// to that branch.
	published bool
}

func (e scaffoldPushError) Error() string { return e.err.Error() }

func (e scaffoldPushError) Unwrap() error { return e.err }

// skipReason is the client-facing reason of a KB that was not cloned: a fixed
// sentence of this repository plus at most the KB's name. The error text itself
// is never shown: it names the clone's destination, a path of the server, and
// for the same reason no sentence holds credDir.
func skipReason(err error, remote, name, credDir string) string {
	var refusal registryRefusal
	if errors.As(err, &refusal) {
		return refusal.Error() + retryClause
	}
	var push scaffoldPushError
	if errors.As(err, &push) {
		// push.err, not err: a joined error also carries a later clone's text.
		out := gitx.RemoteText(push.err)
		if push.published {
			return "the scaffold is on the remote's default branch, but the KB's branch was not pushed: " + kb.Remedy(out) +
				strings.TrimSuffix(pushRefusalAction(out), retryClause) + "; the next attempt clones the KB"
		}
		if lacksCredential(out, remote, name, credDir) {
			return "the scaffold was not pushed: " + missingCredential(name)
		}
		return "the scaffold was not pushed: " + kb.Remedy(out) + pushRefusalAction(out)
	}
	out := gitx.RemoteText(err)
	if lacksCredential(out, remote, name, credDir) {
		return "the clone failed: " + missingCredential(name)
	}
	if remedy := gitx.RemoteRemedy(out); remedy != "" {
		return "the clone failed: " + remedy
	}
	return "the clone failed: the remote did not answer or is not a KB (the server log has the cause)"
}

// missingCredential names the token files that settle a KB with no credential,
// and never the directory that holds them.
func missingCredential(name string) string {
	return fmt.Sprintf("the remote asks for a credential and the server has none for this KB: create %s.%s or %s.%s in the server's credentials directory",
		name, config.CredentialToken, config.DefaultCredentialName, config.CredentialToken)
}

// pushRefusalAction is what settles a refused scaffold push, by the tests of
// writeScaffoldRefusalHints and in its order; "" for a failure a retry may
// clear. It never names the author.
func pushRefusalAction(out string) string {
	switch {
	case gitx.IsIdentityRejection(out):
		return ": " + setIdentityAction + retryClause
	case gitx.IsProtectedBranchRejection(out) && gitx.NamesProtectedBranch(out):
		return ": push with an account allowed to, or ask for the protection to be lifted on this branch" + retryClause
	case gitx.IsProtectedBranchRejection(out):
		return ": if the rule is about the author, " + setIdentityAction + "; otherwise ask for the rule to be lifted on this branch" + retryClause
	case gitx.PermanentPushRemedy(out) != "":
		return retryClause
	}
	return ""
}

// lacksCredential says whether git could not ask for the credential of an http
// remote and the KB has no token file. A rejected credential is not that.
func lacksCredential(out, remote, name, credDir string) bool {
	if !strings.HasPrefix(remote, "http://") && !strings.HasPrefix(remote, "https://") {
		return false
	}
	if _, ok := config.CredentialFile(credDir, name, config.CredentialToken); ok {
		return false
	}
	out = strings.ToLower(out)
	return strings.Contains(out, "terminal prompts disabled") ||
		strings.Contains(out, "could not read username") ||
		strings.Contains(out, "could not read password")
}

// retryClones attempts each failed clone again until it succeeds, with a delay
// that doubles up to cloneRetryMax. On the first success it calls restart and
// returns; it also returns when ctx ends.
func retryClones(ctx context.Context, cfg *config.Config, pending []cloneRetry, skipped *mcpserver.SkippedKBs, restart func(name string)) {
	if len(pending) == 0 {
		return
	}
	delay := cloneRetryFirst
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		for _, r := range pending {
			_, err := ensureClonedKBOn(r.spec.Remote, r.name, cfg.Data, r.spec.BranchOverride, gitEnvForKB(r.name, cfg.CredentialsPath())...)
			if err == nil {
				log.Printf("KB %q (remote %s) cloned on retry", r.name, gitx.RedactRemoteURL(r.spec.Remote))
				restart(r.name)
				return
			}
			log.Printf("ERROR: KB %q (remote %s) is still skipped, the clone failed again (next try in %s): %s",
				r.name, gitx.RedactRemoteURL(r.spec.Remote), min(delay*2, cloneRetryMax),
				cloneFailureLine(err.Error(), loginHint(err, r.spec.Remote, r.name, cfg.CredentialsPath())))
			skipped.Set(mcpserver.SkippedKB{Name: r.name, Reason: skipReason(err, r.spec.Remote, r.name, cfg.CredentialsPath()), Retrying: true})
		}
		delay = min(delay*2, cloneRetryMax)
	}
}
