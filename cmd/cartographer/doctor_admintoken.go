package main

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/BeppeTemp/cartographer/internal/config"
)

// checkAdminTokenExposure warns of an admin token usable on a non-loopback
// listener, from the installed service's config file only. It reads the bytes
// the way checkUnknownKeys does (no config.Load, no ${ENV} expansion, no
// validation), so a machine without the token variables still reads the file;
// a file it cannot read or decode gives nothing, and no decode error text, and
// no token value, ever reaches a finding. It does not see --http, --tokens or
// their environment variables: the start log is the authoritative surface.
func checkAdminTokenExposure() []doctorFinding {
	path := serverConfigPathFn()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		HTTP string `yaml:"http"`
		Auth struct {
			Mode   string             `yaml:"mode"`
			Tokens []config.TokenSpec `yaml:"tokens"`
			Roles  []config.RoleSpec  `yaml:"roles"`
		} `yaml:"auth"`
	}
	if yaml.Unmarshal(data, &doc) != nil || doc.HTTP == "" || config.IsLoopbackListenAddr(doc.HTTP) {
		return nil
	}
	on, err := resolveAuth(config.AuthConfig{Mode: doc.Auth.Mode, Tokens: doc.Auth.Tokens})
	if err != nil || !on {
		return nil
	}
	n := adminTokenCount(scopedTokensWithRoles(doc.Auth.Tokens, doc.Auth.Roles), time.Now())
	if n == 0 {
		return nil
	}
	return []doctorFinding{{
		Check: "admin-token-exposed", Severity: doctorWarning, Path: path,
		Message: fmt.Sprintf("%d admin token(s) (no scopes or roles) on %s, an address reachable beyond this machine: an admin token writes to every KB and reads its secrets", n, escapeControl(doc.HTTP)),
		Fix:     "give clients tokens with roles or scopes (docs/transport-auth.md §Roles and fine-grained permissions); keep the admin token off the network, or listen on a loopback address behind a proxy",
	}}
}
