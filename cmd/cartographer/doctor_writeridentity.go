package main

// The writer-identity check of `doctor` (#2841): a KB with a remote whose
// writes will be authored by the token. The bridge sends no Cartographer-Author
// when the client config has no `identities` entry that decides and git names
// no identity, and the server then commits as `<token id> <cartographer@host>`
// (D904): a remote whose push rules check the author refuses the push (D1063)
// after the first write. The server cannot know the client's config, so this is
// a client-side finding and not a kb_status field.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// doctorGlobalIdentFn is the global git identity lookup, a variable for tests.
var doctorGlobalIdentFn = gitx.GlobalIdent

// checkWriterIdentity warns once, naming the KBs, for the KBs of the LOCAL
// server that have an origin and whose writes carry no author: no valid
// `identities` entry decides (an entry present but empty or invalid sends none)
// and the global git config names no identity. Silent for a server on another
// machine (its clones are not here), when the server did not answer, and when
// the global config selects the identity per folder (includeIf): the bridge
// resolves it per folder, which doctor does not know.
func checkWriterIdentity(cfg *clientconfig.Config, facts serverFacts, healthErr error) []doctorFinding {
	if healthErr != nil || !isLoopbackURL(cfg.ServerURL) || len(facts.Names) == 0 {
		return nil
	}
	dataDir, _ := doctorServerDirsFn()
	globalKnown, globalChecked, perFolder := false, false, false
	var names []string
	for _, name := range facts.Names {
		if validateKBName(name) != nil {
			continue
		}
		if v, found, _ := cfg.Identity(clientKBName(cfg, name)); found {
			if v != "" {
				continue
			}
		} else {
			if !globalChecked {
				var id string
				id, perFolder = doctorGlobalIdentFn()
				globalKnown, globalChecked = id != "", true
			}
			if globalKnown || perFolder {
				continue
			}
		}
		origin, err := gitx.RemoteURL(filepath.Join(dataDir, name), "origin")
		if err != nil || strings.TrimSpace(origin) == "" {
			continue
		}
		names = append(names, escapeControl(name))
	}
	if len(names) == 0 {
		return nil
	}
	return []doctorFinding{{
		Check:    "writer-identity",
		Severity: doctorWarning,
		Message: fmt.Sprintf("KB %s has a remote and writes to it will be authored by the token (<token id> <cartographer@host>): no identity entry decides and git names no identity here, so no Cartographer-Author is sent. A remote whose push rules check the author or committer refuses that push (an empty identity entry sends no author on purpose: ignore this if that is what you want)",
			strings.Join(names, ", ")),
		Fix: "set the writer identity in .cartographer.yaml: knowledge_bases.default.identity: \"Name <email>\" (or knowledge_bases.<kb>.identity per KB; the older identities: map is still read), or configure git user.name and user.email; then sync. For commits already made, `cartographer kb reauthor <kb> --apply` takes its identity from the server file, git.identities.default (or git.identities.<kb>), not from this key: set that one too",
	}}
}
