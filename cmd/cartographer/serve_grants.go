package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/hooks"
)

// The limits of one answer; any violation discards all of it.
const (
	maxGrants    = 256
	maxGrantMaps = 32
)

// grantsHookFrom returns the grants hook of the registry as an auth.GrantsHook,
// nil when none is configured (buildServerHooks refuses a second one). It is on
// the path of every request of a proxy token, so it answers from a cache, makes
// one call at a time per key, and the registry's breaker bounds a hook that is
// down. It runs in the auth middleware, never under a KB lock.
//
// fail_closed here means NO EXTERNAL GRANTS, not a 503: every failure leaves
// the person the static policy, and an expired answer is never served instead.
func grantsHookFrom(reg *hooks.Registry) auth.GrantsHook {
	list := reg.ForPoint(hooks.PointGrants)
	if len(list) == 0 {
		return nil
	}
	return newGrantsCache(reg, list[0]).resolve
}

func newGrantsCache(reg *hooks.Registry, hook hooks.Hook) *grantsCache {
	return &grantsCache{
		reg: reg, hook: hook, now: time.Now,
		m:       map[[sha256.Size]byte]grantsEntry{},
		flights: map[[sha256.Size]byte]*grantsFlight{},
		logged:  map[[sha256.Size]byte]string{},
	}
}

type grantsEntry struct {
	perms []auth.Permission
	exp   time.Time
}

// grantsFlight is one call in progress. Its result is read after done closes.
type grantsFlight struct {
	done  chan struct{}
	perms []auth.Permission
	err   error
	// canceled: the call ended with its own request, so it says nothing about
	// the hook and a waiter makes the call again.
	canceled bool
}

type grantsCache struct {
	reg  *hooks.Registry
	hook hooks.Hook
	now  func() time.Time

	mu      sync.Mutex
	m       map[[sha256.Size]byte]grantsEntry
	flights map[[sha256.Size]byte]*grantsFlight
	logged  map[[sha256.Size]byte]string // the set last logged per key
}

func (c *grantsCache) resolve(r *http.Request, via auth.Principal, id auth.Identity) ([]auth.Permission, error) {
	groups := append([]string{}, id.Groups...) // never null on the wire
	slices.Sort(groups)
	key := sha256.Sum256([]byte(fmt.Sprintf("%q\x00%q\x00%q", via.ID, id.User, groups)))
	for {
		c.mu.Lock()
		if e, ok := c.m[key]; ok && c.now().Before(e.exp) {
			c.mu.Unlock()
			return e.perms, nil
		}
		f, waiting := c.flights[key]
		if !waiting {
			f = &grantsFlight{done: make(chan struct{})}
			c.flights[key] = f
		}
		c.mu.Unlock()
		if !waiting {
			c.fly(r, via, id.User, groups, key, f)
			return f.perms, f.err
		}
		select {
		case <-f.done:
		case <-r.Context().Done():
			return nil, nil
		}
		if !f.canceled {
			return f.perms, f.err
		}
	}
}

// fly makes the call of one flight and releases its waiters.
func (c *grantsCache) fly(r *http.Request, via auth.Principal, user string, groups []string, key [sha256.Size]byte, f *grantsFlight) {
	defer func() {
		c.mu.Lock()
		delete(c.flights, key)
		c.mu.Unlock()
		close(f.done)
	}()
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	// Taken before the call, so a slow answer does not lengthen the revocation bound.
	now := c.now()
	out := c.reg.Decide(r.Context(), c.hook.Name, hooks.Request{Check: checkGrantsAnswer, Fields: map[string]any{
		"peer":      peer,
		"token_id":  via.ID,
		"principal": map[string]any{"id": "user:" + user, "user": user, "groups": groups},
	}})
	f.canceled = errors.Is(out.Err, hooks.ErrCanceled)
	switch {
	case out.Decision == hooks.Deny && out.Unavailable:
		// The registry logs the failure and the breaker transitions, a
		// malformed answer included (checkGrantsAnswer).
	case out.Decision == hooks.Deny:
		f.err = auth.ErrGrantsDenied
	case out.Err != nil:
	case out.DryRun:
		// Observed is for this log line only: nothing of it is applied.
		if out.Observed.Decision == hooks.Deny {
			return // the registry logged the would-be deny
		}
		perms, err := parseGrantsAnswer(out.Observed)
		if err != nil {
			return // unreachable: the call's Check refused it
		}
		c.logChange(key, user, " (dry run, not applied)", perms)
	default:
		perms, err := parseGrantsAnswer(out.Answer)
		if err != nil {
			return // unreachable: the call's Check refused it
		}
		f.perms = perms
		c.store(key, grantsEntry{perms: perms, exp: now.Add(c.hook.CacheTTL)})
		c.logChange(key, user, "", perms)
	}
}

func (c *grantsCache) store(key [sha256.Size]byte, e grantsEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[key]; !ok && len(c.m) >= maxIdentityCache {
		now := c.now()
		for k, old := range c.m {
			if !now.Before(old.exp) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= maxIdentityCache {
			return
		}
	}
	c.m[key] = e
}

// logChange says what the hook grants a person when it differs from what was
// last said for that key.
func (c *grantsCache) logChange(key [sha256.Size]byte, user, note string, perms []auth.Permission) {
	list := make([]string, 0, len(perms))
	for _, p := range perms {
		s := p.KB + ":r"
		if p.Write {
			s += "w"
		}
		for _, m := range p.Maps {
			// A map name is the hook's text: no control character reaches the log.
			if strings.IndexFunc(m, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				m = strconv.Quote(m)
			}
			s += "/" + m
		}
		list = append(list, s)
	}
	slices.Sort(list)
	set := strings.Join(list, ", ")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logged[key] == set {
		return
	}
	if len(c.logged) >= maxIdentityCache {
		clear(c.logged)
	}
	c.logged[key] = set
	if set == "" {
		set = "none"
	}
	log.Printf("auth: grants for user %q via hook %s%s: %s", user, c.hook.Name, note, set)
}

// checkGrantsAnswer is the grants point's hooks.Request.Check. A deny carries
// no grants to read.
func checkGrantsAnswer(a hooks.Answer) error {
	if a.Decision == hooks.Deny {
		return nil
	}
	if _, err := parseGrantsAnswer(a); err != nil {
		return fmt.Errorf("malformed grants answer: %w", err)
	}
	return nil
}

// parseGrantsAnswer reads {grants: [{kb, access, maps?}]}. No grants field is
// no external grant. A maps key that is there but empty or null is refused: no
// maps means the whole KB, so a bridge that filtered a person's maps down to
// none would widen them. The answer is judged whole: one bad entry discards it, and
// the error never quotes the body.
func parseGrantsAnswer(a hooks.Answer) ([]auth.Permission, error) {
	raw, ok := a.Raw["grants"]
	if !ok {
		return nil, nil
	}
	var list []struct {
		KB     string          `json:"kb"`
		Access string          `json:"access"`
		Maps   json.RawMessage `json:"maps"` // raw: absent differs from null
	}
	if err := json.Unmarshal(raw, &list); err != nil || list == nil {
		return nil, errors.New("grants is not an array of {kb, access, maps}")
	}
	if len(list) > maxGrants {
		return nil, fmt.Errorf("more than %d grants", maxGrants)
	}
	out := make([]auth.Permission, 0, len(list))
	for i, g := range list {
		var maps []string
		if g.Maps != nil {
			if err := json.Unmarshal(g.Maps, &maps); err != nil || len(maps) == 0 {
				return nil, fmt.Errorf("grant %d: maps is not a non-empty array (omit it for the whole KB)", i)
			}
		}
		if len(maps) > maxGrantMaps {
			return nil, fmt.Errorf("grant %d: more than %d maps", i, maxGrantMaps)
		}
		p, ok := auth.GrantPermission(g.KB, g.Access, maps)
		if !ok {
			return nil, fmt.Errorf("grant %d: invalid kb, access or map", i)
		}
		out = append(out, p)
	}
	return out, nil
}
