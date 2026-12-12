package main

import (
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// secretsWarner announces, once per change of the set, which kind: client
// tokens leave secret authority or secret-file visibility implicit: 0.34 makes
// secrets: none the default for them, and `secrets: allow` keeps today's
// behaviour (D2785). It only logs: nothing it sees changes
// what a token may do. A token is named by its id, or "#<index>" when it has
// none, never by a value.
type secretsWarner struct {
	mu   sync.Mutex
	last string // the sorted set last logged, joined; "" when it was empty
}

func newSecretsWarner() *secretsWarner { return &secretsWarner{} }

// check logs when the set of implicit client tokens of cfg differs from the one
// last logged: the warning when it is not empty, one line saying so when it
// emptied; silence when nothing changed, and at start when there is none. A nil
// warner does nothing. cfg must be the auth configuration as written (plugin
// roles expanded, no token dropped), so an index names the same entry as in
// the file.
func (w *secretsWarner) check(cfg config.AuthConfig) {
	if w == nil {
		return
	}
	names := config.ImplicitSecretClients(cfg)
	key := strings.Join(names, "\x00")
	w.mu.Lock()
	defer w.mu.Unlock()
	if key == w.last {
		return
	}
	w.last = key
	if len(names) == 0 {
		log.Print("auth: no client token leaves secrets implicit")
		return
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	log.Printf("auth: client token(s) %s leave secret authority or secret-file visibility implicit; 0.34 makes secrets: none the default for kind: client; add secrets: allow to the rules that need it to keep today's behaviour (set an id on the token if it has none)", strings.Join(quoted, ", "))
}
