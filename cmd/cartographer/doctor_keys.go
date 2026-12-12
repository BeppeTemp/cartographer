package main

import (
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

// checkClientTokenSecrets warns of the kind: client tokens of the installed
// service's config file whose rules leave secret authority or secret-file
// visibility implicit: 0.34 makes secrets: none their default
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
		Message: fmt.Sprintf("client token(s) %s leave secret authority or secret-file visibility implicit: 0.34 makes secrets: none the default for kind: client, so they would lose both", strings.Join(quoted, ", ")),
		Fix:     "add secrets: allow to the role rules that need them to keep today's behaviour (write it only once every replica runs 0.33, and remove it before a rollback to 0.32); write an id on a token that has none",
	}}
}
