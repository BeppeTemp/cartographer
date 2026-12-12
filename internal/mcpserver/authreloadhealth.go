package mcpserver

// AuthReloadHealth is what the auth reloader reports to /health while a secret
// file it rereads is bad and the server runs on the previous value: the ids of
// the token_file entries ("#<index>" for one with no id) and the names of the
// hooks. Both lists are sorted; names only, never a path, an error text or a
// value.
type AuthReloadHealth struct {
	TokenFiles      []string `json:"token_files,omitempty"`
	HookCredentials []string `json:"hook_credentials,omitempty"`
}

// Degraded says whether anything is reported.
func (h AuthReloadHealth) Degraded() bool {
	return len(h.TokenFiles) > 0 || len(h.HookCredentials) > 0
}

// SetAuthReloadHealth installs the source of the `auth_reload` field of
// /health. The field appears only while something is degraded, and only for an
// admin caller (the names are operational detail, as the KB roster is of
// D1096); it never changes `status` or `ready`: a bad file keeps the server
// serving with the previous secret.
func (m *MultiKBServer) SetAuthReloadHealth(fn func() AuthReloadHealth) { m.authReloadHealth = fn }
