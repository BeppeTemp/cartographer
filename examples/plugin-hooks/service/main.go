// Command service is the example hook service of the example-governance plugin:
// one HTTP server that answers the audit_sink and secret_resolver points of
// docs/hooks.md. It stands in for the two systems a company wires in their
// place, and each stand-in is one function to replace:
//
//   - storeEvents appends the audit events to a JSON-lines file: replace it with
//     the call to the SIEM's ingestion API;
//   - lookupSecret reads a JSON file of key -> value: replace it with the call to
//     the vault (a Key Vault, a secrets manager), authenticated as the service.
//
// Run it next to Meridian, on loopback (http is accepted only to a loopback
// host; anything else must be https):
//
//	go run ./examples/plugin-hooks/service -listen 127.0.0.1:8090 \
//	  -token-file $HOME/.config/example-governance/token \
//	  -events $HOME/example-governance/events.jsonl \
//	  -secrets $HOME/example-governance/secrets.json
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// protocolVersion is the hook protocol this service speaks (docs/hooks.md
// §Transport and versioning). A request of another version is refused, and the
// server counts that as a failure of the hook.
const protocolVersion = 1

// maxBody bounds what the service reads from Meridian.
const maxBody = 8 << 20

type service struct {
	token   string // the bearer Meridian sends: the content of the hook's credential file
	events  string // the JSON-lines file standing in for the SIEM
	secrets string // the JSON file standing in for the vault

	mu   sync.Mutex
	seen map[string]bool // ids (or hashes) already stored: delivery is at least once
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8090", "address to serve on")
	tokenFile := flag.String("token-file", "", "file holding the bearer token Meridian sends (required)")
	events := flag.String("events", "events.jsonl", "JSON-lines file the audit events are appended to")
	secrets := flag.String("secrets", "secrets.json", "JSON object of key to value the resolver answers from")
	flag.Parse()
	tok, err := os.ReadFile(*tokenFile)
	if err != nil || strings.TrimSpace(string(tok)) == "" {
		log.Fatalf("-token-file: a file with the bearer token is required: %v", err)
	}
	s := &service{token: strings.TrimSpace(string(tok)), events: *events, secrets: *secrets, seen: map[string]bool{}}
	srv := &http.Server{Addr: *listen, Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("example-governance hooks on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}

func (s *service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /audit", s.guard("audit_sink", s.audit))
	mux.HandleFunc("POST /secret", s.guard("secret_resolver", s.secret))
	return mux
}

// guard checks what every point shares: the bearer, the point and the protocol
// version of the headers. A refusal is a non-2xx status, which Meridian counts as
// a failure of the hook and handles by the entry's failure_policy.
func (s *service) guard(point string, next func(http.ResponseWriter, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Cartographer-Hook") != point || r.Header.Get("Cartographer-Hook-Version") != fmt.Sprint(protocolVersion) {
			http.Error(w, "wrong point or protocol version", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
		if err != nil {
			http.Error(w, "unreadable body", http.StatusBadRequest)
			return
		}
		next(w, body)
	}
}

// auditBatch is the audit_sink request (docs/hooks.md §audit_sink). Each event
// is kept as Meridian sent it, hash and signature included, so the external
// store can verify the chain.
type auditBatch struct {
	Version   int               `json:"version"`
	Events    []json.RawMessage `json:"events"`
	FirstHash string            `json:"first_hash"`
	LastHash  string            `json:"last_hash"`
	Gap       bool              `json:"gap"`
}

// audit stores the batch and acknowledges its last hash: only an ack equal to
// last_hash moves Meridian's cursor, so a batch that fails here is sent again.
func (s *service) audit(w http.ResponseWriter, body []byte) {
	var b auditBatch
	if err := json.Unmarshal(body, &b); err != nil || b.Version != protocolVersion || b.LastHash == "" {
		http.Error(w, "not an audit_sink request", http.StatusBadRequest)
		return
	}
	if b.Gap {
		// Entries were removed by retention before they were delivered, or the
		// cursor is not in the log: record it, the store has a hole there.
		log.Printf("audit: gap before %s", b.FirstHash)
	}
	if err := s.storeEvents(b.Events); err != nil {
		log.Printf("audit: store: %v", err)
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]any{"version": protocolVersion, "ack": b.LastHash})
}

// storeEvents appends each event not stored yet, keyed by its id (or its hash,
// for an entry written before versioned events). Replace it with the SIEM call.
func (s *service) storeEvents(events []json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.events, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	var key struct {
		ID   string `json:"id"`
		Hash string `json:"hash"`
	}
	var fresh []string
	for _, e := range events {
		key.ID, key.Hash = "", ""
		if err := json.Unmarshal(e, &key); err != nil {
			f.Close()
			return err
		}
		k := key.ID
		if k == "" {
			k = key.Hash
		}
		if s.seen[k] {
			continue
		}
		if _, err := f.Write(append(append([]byte{}, e...), '\n')); err != nil {
			f.Close()
			return err
		}
		fresh = append(fresh, k)
	}
	if err := f.Close(); err != nil {
		return err
	}
	for _, k := range fresh {
		s.seen[k] = true
	}
	return nil
}

// secretQuery is the secret_resolver request (docs/hooks.md §secret_resolver).
type secretQuery struct {
	Version   int    `json:"version"`
	KB        string `json:"kb"`
	ConceptID string `json:"concept_id"`
	Name      string `json:"name"`
	Key       string `json:"key"`
	Principal struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"principal"`
}

// errNoSecret is an answer, not a failure: the resolver denies the reference.
var errNoSecret = errors.New("no such secret")

// secret answers the value of the reference's key, or denies it. The core has
// already checked that the caller may resolve secrets in this KB; this is where a
// company adds its own rule (here: a Surveyor never gets a secret).
func (s *service) secret(w http.ResponseWriter, body []byte) {
	var q secretQuery
	if err := json.Unmarshal(body, &q); err != nil || q.Version != protocolVersion || q.Key == "" {
		http.Error(w, "not a secret_resolver request", http.StatusBadRequest)
		return
	}
	if q.Principal.Kind == "surveyor" {
		writeJSON(w, map[string]any{"version": protocolVersion, "decision": "deny", "reason": "secrets are not served to a Surveyor"})
		return
	}
	v, err := s.lookupSecret(q.Key)
	switch {
	case errors.Is(err, errNoSecret):
		writeJSON(w, map[string]any{"version": protocolVersion, "decision": "deny", "reason": "unknown key"})
	case err != nil:
		// The vault is down: a failure, never a value. A resolver is fail_closed.
		log.Printf("secret %s: vault: %v", q.Name, err)
		http.Error(w, "vault unavailable", http.StatusServiceUnavailable)
	default:
		// Logged by name, never by value or key.
		log.Printf("secret %s resolved for %s in %s/%s", q.Name, q.Principal.ID, q.KB, q.ConceptID)
		// No ttl_seconds: Meridian caches nothing and every resolution comes
		// here. Answer "ttl_seconds" once the vault call is in place to save calls.
		writeJSON(w, map[string]any{"version": protocolVersion, "value": v})
	}
}

// lookupSecret reads the key from the JSON file. Replace it with the vault call.
func (s *service) lookupSecret(key string) (string, error) {
	raw, err := os.ReadFile(s.secrets)
	if err != nil {
		return "", err
	}
	var all map[string]string
	if err := json.Unmarshal(raw, &all); err != nil {
		return "", err
	}
	v, ok := all[key]
	if !ok {
		return "", errNoSecret
	}
	return v, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
