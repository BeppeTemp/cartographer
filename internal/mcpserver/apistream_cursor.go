package mcpserver

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"regexp"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// A blind cursor is what the event stream hands a connection that may be shown
// no commit: "b.<nonce>.<HMAC-SHA256(key, nonce, head)>", the head being empty
// for a KB with no commit. It tells the reader nothing about that head: no id,
// with a new nonce every time not whether it moved, and with a key the reader
// does not have not whether it is a sha the reader knows. The server finds the
// head again by hashing its own history. The key is made once per process and
// never stored or logged, so after a restart the cursor names nothing and is
// answered with a reset.
var blindKey = newBlindKey()

var blindShape = regexp.MustCompile(`^b\.([0-9a-f]{32})\.([0-9a-f]{64})$`)

func randomBytes(n int) []byte {
	raw := make([]byte, n)
	_, _ = rand.Read(raw) // never fails (crypto/rand since Go 1.24)
	return raw
}

func newBlindKey() []byte { return randomBytes(32) }

func blindTag(nonce, head string) string {
	mac := hmac.New(sha256.New, blindKey)
	mac.Write([]byte(nonce + "\x00" + head))
	return hex.EncodeToString(mac.Sum(nil))
}

func blindCursor(head string) string {
	nonce := hex.EncodeToString(randomBytes(16))
	return "b." + nonce + "." + blindTag(nonce, head)
}

// resolveBlindCursor is the head a blind cursor was made at. ok false: not a
// blind cursor of this process, or one of a commit that is no longer among the
// last gitx.MaxRangeCommits of the KB.
func resolveBlindCursor(root, cursor string) (head string, ok bool) {
	m := blindShape.FindStringSubmatch(cursor)
	if m == nil {
		return "", false
	}
	nonce, tag := m[1], []byte(m[2])
	matches := func(head string) bool { return hmac.Equal(tag, []byte(blindTag(nonce, head))) }
	if matches("") {
		return "", true
	}
	commits, err := gitx.RecentCommits(root, gitx.MaxRangeCommits)
	if err != nil {
		return "", false
	}
	for _, sha := range commits {
		if matches(sha) {
			return sha, true
		}
	}
	return "", false
}
