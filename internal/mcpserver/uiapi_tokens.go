package mcpserver

import (
	"net/http"
	"time"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// SetTokenRoster gives GET /tokens/last-use the list of the tokens in force
// (the token store's Roster). Without it, as with authentication off, the route
// answers enabled: false.
func (m *MultiKBServer) SetTokenRoster(fn func() []auth.TokenInfo) { m.tokenRoster = fn }

type uiTokenLastUse struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	ExpiresAt string `json:"expires_at,omitempty"`
	LastUse   string `json:"last_use,omitempty"` // absent: the retained log never shows it
}

// GET /tokens/last-use — each live token with the time of its last audited
// request, derived from the audit log by (*audit.Log).LastUse: the cost is the
// segments that changed since the previous call, the route polls nothing and
// writes nothing of its own. The log names every principal, so it is for an
// admin only (404 otherwise, as uiAudit). since is the oldest timestamp still
// retained: a token with no last_use was not seen since then. enabled is false
// with no audit sink or no roster.
func (m *MultiKBServer) uiTokensLastUse(w http.ResponseWriter, r *http.Request) {
	if !auth.PrincipalFromContext(r.Context()).Policy.Admin {
		writeUINotFound(w)
		return
	}
	if m.tokenRoster == nil || m.apiAudit == nil {
		writeUIJSON(w, http.StatusOK, map[string]interface{}{"enabled": false, "tokens": []uiTokenLastUse{}})
		return
	}
	m.apiAudit.mu.Lock()
	log := m.apiAudit.auditLog
	m.apiAudit.mu.Unlock()
	if log == nil {
		writeUIJSON(w, http.StatusOK, map[string]interface{}{"enabled": false, "tokens": []uiTokenLastUse{}})
		return
	}
	uses, since, err := log.LastUse()
	if err != nil {
		writeUIInternal(w, "audit: last use", err)
		return
	}
	roster := m.tokenRoster()
	rows := make([]uiTokenLastUse, 0, len(roster))
	for _, t := range roster {
		row := uiTokenLastUse{ID: t.ID, Kind: string(t.Kind)}
		if !t.ExpiresAt.IsZero() {
			row.ExpiresAt = t.ExpiresAt.UTC().Format(time.RFC3339)
		}
		if u, ok := uses[t.ID]; ok {
			row.LastUse = u.Last.UTC().Format(time.RFC3339)
		}
		rows = append(rows, row)
	}
	body := map[string]interface{}{"enabled": true, "tokens": rows}
	if !since.IsZero() {
		body["since"] = since.UTC().Format(time.RFC3339)
	}
	writeUIJSON(w, http.StatusOK, body)
}
