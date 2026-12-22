package mcpserver

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// Leases (D2891): named, expiring claims a KB's writers take to share
// work (one agent answers a thread, one job runs at a time). They live in the
// server's memory, never in git: a restart frees them all, and the TTL bounds
// how long a crashed holder blocks the others. A lost race is a result, not an
// error, so a plugin script (Starlark has no try/except) can act on it.
const (
	leaseDefaultTTL = 5 * time.Minute
	leaseMaxTTL     = time.Hour
	leaseMaxPerKB   = 1024
	leaseMaxName    = 256
	leaseMaxHolder  = 128
	leaseMaxToken   = 64
	// leaseMaxPerOwner bounds what one principal holds, so one caller cannot
	// take the whole table and renew it forever.
	leaseMaxPerOwner = leaseMaxPerKB / 4
)

// leaseNow is the clock of the lease table; a test moves it.
var leaseNow = time.Now

type lease struct {
	Name    string    `json:"name"`
	Holder  string    `json:"holder"`
	Expires time.Time `json:"expires_at"`
	token   string
	owner   string        // the principal that took it, for its quota
	ttl     time.Duration // what a renewal without ttl_seconds extends by
}

type leaseTable struct {
	mu sync.Mutex
	m  map[string]*lease
}

func newLeaseTable() *leaseTable { return &leaseTable{m: map[string]*lease{}} }

// live returns the unexpired lease of name, dropping an expired one.
func (t *leaseTable) live(name string, now time.Time) *lease {
	l := t.m[name]
	if l != nil && !now.Before(l.Expires) {
		delete(t.m, name)
		return nil
	}
	return l
}

func (t *leaseTable) sweep(now time.Time) {
	for n := range t.m {
		t.live(n, now)
	}
}

type leaseArgs struct {
	Action     string `json:"action"`
	Name       string `json:"name"`
	Holder     string `json:"holder"`
	TTLSeconds *int   `json:"ttl_seconds"` // nil: not given
	Token      string `json:"token"`
	Prefix     string `json:"prefix"`
}

func (a leaseArgs) check() error {
	switch a.Action {
	case "acquire", "release":
		if a.Name == "" || len(a.Name) > leaseMaxName {
			return fmt.Errorf("name is required, at most %d bytes", leaseMaxName)
		}
	case "list":
	default:
		return fmt.Errorf("action must be acquire, release or list")
	}
	if a.Action == "acquire" && a.Token == "" && (strings.TrimSpace(a.Holder) == "" || len(a.Holder) > leaseMaxHolder) {
		return fmt.Errorf("holder is required to acquire, at most %d bytes", leaseMaxHolder)
	}
	if len(a.Token) > leaseMaxToken || len(a.Prefix) > leaseMaxName {
		return fmt.Errorf("token is at most %d bytes, prefix at most %d", leaseMaxToken, leaseMaxName)
	}
	if a.Action == "release" && a.Token == "" {
		return fmt.Errorf("token is required to release: the one acquire returned")
	}
	if hasControl(a.Name) || hasControl(a.Holder) {
		return fmt.Errorf("name and holder may not hold control characters")
	}
	if a.TTLSeconds != nil && (*a.TTLSeconds < 1 || *a.TTLSeconds > int(leaseMaxTTL/time.Second)) {
		return fmt.Errorf("ttl_seconds must be 1 to %d", int(leaseMaxTTL/time.Second))
	}
	return nil
}

// hasControl reports a control character or a Unicode line separator: names and holders are shown to
// other agents, one per line.
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0
}

// sameToken compares a token in constant time.
func sameToken(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func newLeaseToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// acquire grants name to holder for the principal owner, renews it for the
// token's owner, or reports who holds it.
func (t *leaseTable) acquire(a leaseArgs, owner string) map[string]any {
	ttl := leaseDefaultTTL
	if a.TTLSeconds != nil {
		ttl = time.Duration(*a.TTLSeconds) * time.Second
	}
	now := leaseNow().UTC()
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.live(a.Name, now)
	switch {
	case l != nil && a.Token != "" && sameToken(a.Token, l.token): // renewal
		if a.TTLSeconds != nil {
			l.ttl = ttl
		}
		l.Expires = now.Add(l.ttl)
		return map[string]any{"acquired": true, "renewed": true, "name": l.Name, "holder": l.Holder, "token": l.token, "expires_at": l.Expires}
	case l != nil:
		out := map[string]any{"acquired": false, "name": l.Name, "holder": l.Holder, "expires_at": l.Expires}
		if a.Token != "" { // a renewal that lost the claim
			out["reason"] = "token_not_current"
		}
		return out
	case a.Token != "":
		// The token's lease expired or was never this one: renewing it would
		// hand a lost claim back without the caller knowing it lapsed.
		return map[string]any{"acquired": false, "name": a.Name, "reason": "token_not_current"}
	}
	if len(t.m) >= leaseMaxPerKB {
		t.sweep(now)
		if len(t.m) >= leaseMaxPerKB {
			return map[string]any{"acquired": false, "name": a.Name, "reason": fmt.Sprintf("the KB holds %d leases, the most it may", leaseMaxPerKB)}
		}
	}
	held := 0
	for _, o := range t.m {
		if o.owner == owner && now.Before(o.Expires) {
			held++
		}
	}
	if held >= leaseMaxPerOwner {
		return map[string]any{"acquired": false, "name": a.Name, "reason": fmt.Sprintf("this caller holds %d leases on the KB, the most one caller may", leaseMaxPerOwner)}
	}
	l = &lease{Name: a.Name, Holder: a.Holder, Expires: now.Add(ttl), token: newLeaseToken(), owner: owner, ttl: ttl}
	t.m[a.Name] = l
	return map[string]any{"acquired": true, "renewed": false, "name": l.Name, "holder": l.Holder, "token": l.token, "expires_at": l.Expires}
}

func (t *leaseTable) release(a leaseArgs) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.live(a.Name, leaseNow().UTC())
	if l == nil || !sameToken(l.token, a.Token) {
		out := map[string]any{"released": false, "name": a.Name, "reason": "not_held"}
		if l != nil {
			out["holder"], out["expires_at"], out["reason"] = l.Holder, l.Expires, "held_by_another"
		}
		return out
	}
	delete(t.m, a.Name)
	return map[string]any{"released": true, "name": a.Name}
}

func (t *leaseTable) list(prefix string) map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweep(leaseNow())
	out := []lease{}
	for n, l := range t.m {
		if strings.HasPrefix(n, prefix) {
			out = append(out, *l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]any{"leases": out}
}

func toolLease(t *leaseTable) Tool {
	return Tool{
		Name: "lease",
		Description: "Named, expiring claims writers of this KB take to share work, held in the server's memory (never in git; a restart frees them). " +
			"action acquire {name, holder, ttl_seconds (default 300, at most 3600)}: {acquired: true, token, expires_at} when free, " +
			"or {acquired: false, holder, expires_at} when another holds it (a result, not an error); acquire with the token renews it. " +
			"action release {name, token}: {released}. action list {prefix}: {leases: [{name, holder, expires_at}]}. " +
			"Keep the token: it is the only proof of holding. holder is a label others read, not an identity.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"action":{"type":"string","enum":["acquire","release","list"]},` +
			`"name":{"type":"string","description":"What is claimed, e.g. forum/thread-42"},` +
			`"holder":{"type":"string","description":"Who holds it, shown to others (acquire)"},` +
			`"ttl_seconds":{"type":"integer","minimum":1,"maximum":3600},` +
			`"token":{"type":"string","description":"The token acquire returned (renew, release)"},` +
			`"prefix":{"type":"string","description":"list: only names starting with it"}},` +
			`"required":["action"]}`),
		Handler: func(ctx requestContext, args json.RawMessage) (ToolResult, error) {
			var a leaseArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return errorResult("invalid arguments: " + err.Error()), nil
			}
			if err := a.check(); err != nil {
				return errorResult(err.Error()), nil
			}
			switch a.Action {
			case "acquire":
				return jsonResult(t.acquire(a, auth.PrincipalFromContext(ctx).ID)), nil
			case "release":
				return jsonResult(t.release(a)), nil
			}
			return jsonResult(t.list(a.Prefix)), nil
		},
	}
}
