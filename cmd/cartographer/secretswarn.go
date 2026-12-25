package main

import (
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// secretsWarner announces, once per change of the set, which kind: client
// tokens the secrets: none default of their kind took secret authority or
// secret-file visibility from; `secrets: allow` keeps them, `secrets: none`
// silences the line (D2785). It only logs: nothing it sees changes
// what a token may do. A token is named by its id, or "#<index>" when it has
// none, never by a value.
type secretsWarner struct {
	mu   sync.Mutex
	last string // the sorted set last logged, joined; "" when it was empty
}

func newSecretsWarner() *secretsWarner { return &secretsWarner{} }

// check logs when the set of such client tokens of cfg differs from the one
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
		log.Print("auth: no client token is left without secrets by an omitted key")
		return
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	log.Printf("auth: client token(s) %s lack secret authority or secret-file visibility on at least one KB, by the default of a kind: client token since 0.34; write secrets: allow on the rules that need them, or secrets: none to silence this line (set an id on a token that has none; a token with scopes: needs them replaced by a role first)", strings.Join(quoted, ", "))
}
