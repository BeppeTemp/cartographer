package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/service"
	"github.com/BeppeTemp/cartographer/internal/settingschema"
)

// serverConfigPathFn is the server config.yaml the installed service reads, ""
// when there is none to read. A variable so a test names the file.
var serverConfigPathFn = func() string {
	p, err := service.NewManager().EffectiveConfigPath("")
	if err != nil {
		return ""
	}
	return p
}

// checkUnknownKeys: a key of the client .cartographer.yaml or of the server
// config.yaml that no table knows. Both loaders keep going past it (a key a
// newer release adds must not stop an older one), so a typo does nothing and
// says nothing; doctor is where it shows, with the nearest known key. A file
// that is absent or unreadable is another check's finding, not this one's.
func checkUnknownKeys(dir string) []doctorFinding {
	var out []doctorFinding
	for _, f := range []struct {
		name, path string
		unknown    func([]byte) []settingschema.Unknown
	}{
		{"client", clientconfig.Path(dir), clientconfig.UnknownKeys},
		{"server", serverConfigPathFn(), config.UnknownKeys},
	} {
		data, err := os.ReadFile(f.path)
		if f.path == "" || err != nil {
			continue
		}
		for _, u := range f.unknown(data) {
			fix := "remove the key, or correct its name"
			if u.Hint != "" {
				fix = fmt.Sprintf("rename it to %s", u.Hint)
			}
			out = append(out, doctorFinding{
				Check: "unknown-keys", Severity: doctorWarning, Path: f.path,
				Message: fmt.Sprintf("%s config: unknown key %s (line %d): it is ignored", f.name, escapeControl(u.Path), u.Line),
				Fix:     fix,
			})
		}
	}
	return out
}

// checkServerConfigReadable says once that the server config exists but cannot
// be read, so the checks that read it (unknown keys, token secrets, admin token
// exposure) were skipped, not passed. An absent file or no installed service is
// silent: there is nothing to skip. The OS error text is not printed (it can
// carry the path twice and nothing else useful).
func checkServerConfigReadable() []doctorFinding {
	path := serverConfigPathFn()
	if path == "" {
		return nil
	}
	if _, err := os.ReadFile(path); err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return []doctorFinding{{
		Check: "server-config", Severity: doctorInfo, Path: path,
		Message: fmt.Sprintf("server config %s cannot be read: its checks (unknown keys, client token secrets, admin token exposure) were skipped", escapeControl(path)),
		Fix:     "make the file readable by this user, or run doctor as the user the service runs as",
	}}
}

// checkClientTokenSecrets warns of the kind: client tokens of the installed
// service's config file that the secrets: none default of their kind took
// secret authority or secret-file visibility from
// (config.ImplicitSecretClients). The file is read leniently
// (config.AuthTokensFromYAML: no ${NAME} expansion, no validation), so a
// machine without the token variables still sees the finding, and a role a
// plugin supplies (from:) is not expanded here. A file that is absent or does
// not decode is another check's finding; a remote server's tokens are not
// visible. A token is named by its id or "#<index>", never by a value.
func checkClientTokenSecrets() []doctorFinding {
	path := serverConfigPathFn()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	a, err := config.AuthTokensFromYAML(data)
	if err != nil {
		return nil
	}
	names := config.ImplicitSecretClients(a)
	if len(names) == 0 {
		return nil
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = escapeControl(fmt.Sprintf("%q", n))
	}
	return []doctorFinding{{
		Check: "client-token-secrets", Severity: doctorWarning, Path: path,
		Message: fmt.Sprintf("client token(s) %s lack secret authority or secret-file visibility on at least one KB, by the default of a kind: client token since 0.34", strings.Join(quoted, ", ")),
		Fix:     "write secrets: allow on the role rules that need them, or secrets: none to close this finding (set an id on a token that has none; a token with scopes: needs them replaced by a role first)",
	}}
}
