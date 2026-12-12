package main

// The shared-age-key check of `doctor`: the same groups the server start logs
// (sops.SharedKeys), for the KBs of the LOCAL server. The finding names KBs
// only: no credentials directory, no key file path, so a doctor report or a
// cartographer-feedback report never carries a server path.

import (
	"os"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/sops"
)

// checkSharedAgeKeys reports the KBs that open their secrets with one age
// identity: an info finding for default.age (legal, D905), a warning for
// distinct key files that hold the same identity. Silent for a server on
// another machine (its key files are not here), when the server did not
// answer and when no KB has secrets. It reads only the public-key comments of
// the identity files and decrypts nothing.
func checkSharedAgeKeys(cfg *clientconfig.Config, facts serverFacts, healthErr error) []doctorFinding {
	if healthErr != nil || !isLoopbackURL(cfg.ServerURL) || len(facts.Names) == 0 {
		return nil
	}
	dataDir, credDir := doctorServerDirsFn()
	var bindings []sops.KeyBinding
	for _, name := range facts.Names {
		if validateKBName(name) != nil {
			continue
		}
		root := filepath.Join(dataDir, name)
		if fi, err := os.Stat(root); err != nil || !fi.IsDir() || !sops.Declared(root) {
			continue
		}
		f := resolveSopsAgeKeyFile(credDir, name)
		if f == "" {
			continue
		}
		bindings = append(bindings, sops.KeyBinding{KB: name, File: f, Default: sops.IsDefaultKeyFile(f)})
	}
	var out []doctorFinding
	for _, g := range sops.SharedKeys(bindings) {
		safe := g
		safe.KBs = make([]string, len(g.KBs))
		for i, n := range g.KBs {
			safe.KBs[i] = escapeControl(n)
		}
		f := doctorFinding{Check: "shared-age-key", Message: safe.Message()}
		if g.Default {
			f.Severity = doctorInfo
			f.Fix = "ignore this if one key for all is what you want, or give a KB its own <kb>.age"
		} else {
			f.Severity = doctorWarning
			f.Fix = "create a new key per KB (docs/skills-services-secrets.md §Operational guidance, \"One key per KB\")"
		}
		out = append(out, f)
	}
	return out
}
