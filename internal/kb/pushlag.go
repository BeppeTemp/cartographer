package kb

import (
	"strings"
	"time"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// PushLagThreshold is how long a commit may wait for its push before humans'
// surfaces (/health, status, doctor, the tray) report it. A push is debounced
// and retried, so a transient failure that heals within it stays quiet; a push
// whose state is "failed" is reported at once.
const PushLagThreshold = 3 * time.Minute

// PushLag is the part of a KB's git status a human must see: commits that
// are not on the remote and have not left on their own.
type PushLag struct {
	// State is the push state (GitStatus.State) at the time of the reading.
	State string
	// Unpushed is the number of commits not pushed; 0 when the push failed but
	// the comparison with the remote is unknown.
	Unpushed int
	// Error and ErrorNeutral are GitStatus.LastError and LastErrorNeutral, in
	// full: the caller picks the wording for its reader (statusError) and
	// reduces it with Remedy.
	Error, ErrorNeutral string
	// Remedy is Remedy of the failure, decided on the whole output of git.
	Remedy string
}

// PushLagFrom decides whether s is worth showing: the state is "failed" or a
// rewritten remote stopped the KB, or
// commits are unpushed and the oldest of them (oldest, when hasOldest) is at
// least threshold old at now. The age comes from the server's own commit time,
// never from a time a client declared.
func PushLagFrom(s GitStatus, oldest time.Time, hasOldest bool, now time.Time, threshold time.Duration) (PushLag, bool) {
	n := 0
	if s.UnpushedCommits != nil {
		n = *s.UnpushedCommits
	}
	failed := s.State == "failed" || s.rewritten
	aged := n > 0 && hasOldest && now.Sub(oldest) >= threshold
	if !failed && !aged {
		return PushLag{}, false
	}
	return PushLag{State: s.State, Unpushed: n, Error: s.LastError, ErrorNeutral: s.LastErrorNeutral, Remedy: s.LastRemedy}, true
}

// PushLag reads the KB's push state against the remote-tracking ref (no
// network) and reports whether humans should be told.
func (k *KB) PushLag(now time.Time) (PushLag, bool) {
	return k.pushLagOf(k.GitStatusSnapshot(), now)
}

// PushCheck is PushLag for the periodic pass, with retry saying whether
// RetryPush has something to look at, both from one reading. retry is false
// when there is no repository, no remote, or a tracking ref with nothing ahead.
// A stored "failed" or "degraded" state always asks for it: the reading clears
// a failure that is over only in its own copy.
func (k *KB) PushCheck(now time.Time) (lag PushLag, ok, retry bool) {
	s := k.GitStatusSnapshot()
	k.gitStatusMu.RLock()
	stored := k.gitStatus.State
	k.gitStatusMu.RUnlock()
	nothing := s.State == "disabled" || s.State == "no_remote" ||
		s.UnpushedCommits != nil && *s.UnpushedCommits == 0
	lag, ok = k.pushLagOf(s, now)
	return lag, ok, !nothing || stored == "failed" || stored == "degraded"
}

func (k *KB) pushLagOf(s GitStatus, now time.Time) (PushLag, bool) {
	var (
		oldest    time.Time
		hasOldest bool
	)
	if s.UnpushedCommits != nil && *s.UnpushedCommits > 0 && s.State != "failed" {
		if branch, _ := gitx.Branch(k.Root); branch != "" {
			if at, ok, err := gitx.OldestUnpushedAt(k.Root, "origin", branch); err == nil {
				oldest, hasOldest = at, ok
			}
		}
	}
	return PushLagFrom(s, oldest, hasOldest, now, PushLagThreshold)
}

// Remedy classifies a git status error into one fixed sentence a human can
// act on, and never returns any of the error's own text: git and forge output
// carries remote lines, URLs with userinfo and ssh hosts, and this sentence
// goes out on /health. "" when there is no error to classify. No sentence
// names a cartographer command, so it is the same for every reader (D1101).
func Remedy(errText string) string {
	switch {
	case strings.TrimSpace(errText) == "":
		return ""
	case strings.HasPrefix(errText, ErrHistoryRewritten.Error()):
		return "the remote's history was rewritten: the server's operator has to decide before the KB takes writes again"
	// The texts of ErrRebaseStatePresent. First: the error may quote git's own
	// failure after it.
	case strings.Contains(errText, "a git rebase is in progress"), strings.Contains(errText, "holds no rebase (only an autostash)"):
		return "a git rebase was left open in the clone: the server's operator has to finish it or abort it"
	case strings.Contains(errText, "the remote gave no reason for declining"):
		// sync_status inferred the identity from local evidence Remedy cannot
		// see: say so, and never contradict it.
		return "the remote gave no reason; identity is likely (see sync_status)"
	case gitx.IsIdentityRejection(errText):
		return "the remote refused the push because of who authored or committed its commits"
	case gitx.IsProtectedBranchRejection(errText):
		// Protected only when the remote's own reason says so (D100011);
		// any other decline is one of its own rules, with no command named.
		if gitx.NamesProtectedBranch(errText) {
			return "the remote refused the push: the branch is protected"
		}
		return "the remote refused the push by one of its own rules (a hook or a push rule)"
	}
	// A push refused for a reason a retry does not change (write access, a
	// repository rule, a required signature, the size limit, a declining hook):
	// the rule's fixed sentence, without the remote's line it is quoted with in
	// kb_status.
	if r := gitx.PermanentPushRemedy(errText); r != "" {
		return r
	}
	if r := gitx.RemoteRemedy(errText); r != "" {
		return r
	}
	return "the push failed; the cause is in the server's log"
}
