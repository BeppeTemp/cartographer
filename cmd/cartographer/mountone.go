package main

import (
	"crypto/ed25519"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/artifactsig"
	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kb"
	"github.com/BeppeTemp/cartographer/internal/mcpserver"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/sqlindex"
)

// mountedKB is one KB mountOne opened and wired. The zero value (nil kb) is
// "nothing mounted".
type mountedKB struct {
	kb     *kb.KB
	signer ed25519.PrivateKey // nil when the KB's artifacts are unsigned
	index  *sqlindex.Index    // nil when deferred, or when it could not be opened
}

// mountSkip is why mountOne did not mount a KB. reason is shown to clients and
// names no server path.
type mountSkip struct {
	reason string
	// openErr is set when the KB would not open. It names the path: for the log.
	openErr error
	// refused marks a KB whose settings.yaml does not let it mount (D903).
	refused bool
}

// mountOptions is what differs between the start and a later mount. The zero
// value admits the KB and indexes it at once.
type mountOptions struct {
	// admit is asked once the KB is opened and configured, before it is signed,
	// scanned or indexed. False leaves it unmounted; admit reports why.
	admit func() bool
	// deferIndex leaves index nil: the caller runs openMountIndex itself.
	deferIndex bool
}

// mountOne judges, opens, configures and wires one KB. It never exits the
// process: the caller logs a skip and decides what a skip or a fatal error
// costs. What concerns the whole mount set is the caller's: a directory already
// served is checked BEFORE the call, since mountOne writes to the KB it opens;
// duplicate and reserved names go through opts.admit.
func mountOne(cfg *config.Config, m kbMount, credDir string, local bool, opts mountOptions) (mounted mountedKB, skip *mountSkip, fatal error) {
	// The foreign check runs BEFORE openMountedKB: kb.Open writes into
	// .git/info/exclude of whatever it opens, which would touch the code
	// repository this check exists to leave alone.
	foreignVerdict := judgeMount(m)
	if reason := foreignReasonFor(cfg, m, foreignVerdict); reason != "" {
		return mountedKB{}, &mountSkip{reason: reason}, nil
	}
	k, err := openMountedKB(m.Path)
	if err != nil {
		reason := "the path is not a KB: create it with `cartographer kb create`, or fix kbs[].path"
		if _, statErr := os.Stat(m.Path); statErr != nil {
			reason = "path missing: moved? update kbs[].path"
		}
		return mountedKB{}, &mountSkip{reason: reason, openErr: err}, nil
	}
	name := m.Name
	k.SetForeignTree(foreignVerdict, cfg.AllowForeign(name))
	k.SyncInWindow = kb.DefaultSyncInWindow
	k.SyncOutDebounce = kb.SyncOutDebounceFor(os.Getenv)
	k.GitEnv = gitEnvForKB(name, credDir)
	k.SetIdentitiesOnly(cfg.GitIdentitiesOnly)
	if n, e, ok := cfg.IdentityFor(name); ok {
		k.SetDefaultIdentity(n, e)
	} else if local && !cfg.HasIdentityEntry(name) {
		// A personal install commits as the user who runs it, never as the
		// technical local-admin identity (D1974); with none
		// to derive, a write to a KB with a remote is refused.
		k.SetIdentityRequired(true)
		if n, e, ok := localIdentFn(m.Path); ok {
			k.SetDefaultIdentity(n, e)
			log.Printf("KB %q commits as %s <%s>, the git identity of the user running the server", name, n, e)
		} else if reason := k.NoteIdentityMissing(); reason != "" {
			// Only a KB with a remote refuses a write for the missing identity
			// (IdentityRefusal): for one without, the warning would be false.
			if _, remote := k.HasRemote(); remote {
				log.Printf("warning: KB %q has no git identity: %s", name, reason)
			}
		}
	}
	k.SetBranchOverride(m.Spec.BranchOverride)
	k.SetSopsAgeKeyResolver(func() string { return resolveSopsAgeKeyFile(credDir, name) })
	k.CredentialsDir = credDir
	// The KB's settings.yaml is brought up to date first (D903): a retired
	// key is dropped, in one commit of its own, and a KB that still asks for
	// the server git profile does not mount at all.
	if refusal := realignKBSettings(k, name); refusal != "" {
		return mountedKB{}, &mountSkip{reason: refusal, refused: true}, nil
	}
	// The KB's own settings.yaml wins over kbs[] (D746): resolve it first,
	// then every policy read below sees the effective spec. A later pull
	// or edit re-resolves through k.SettingsReload.
	serverSpec := m.Spec
	spec := applyKBPolicy(k, cfg, serverSpec, name, false)
	k.SetHooks(func() {
		k.SettingsReload = func(k *kb.KB) { applyKBPolicy(k, cfg, serverSpec, name, true) }
	})
	k.Discovered = m.Discovered
	if opts.admit != nil && !opts.admit() {
		return mountedKB{}, nil, nil
	}
	if spec.Remote != "" {
		warnRemoteChanged(k, name, spec.Remote)
	}
	signer, signed, err := loadArtifactSigner(credDir, name)
	if err != nil {
		return mountedKB{}, nil, fmt.Errorf("KB %q artifact signing seed invalid: %v", name, err)
	}
	if signed {
		log.Printf("KB %q provisioning artifact signing enabled (key ID %s)", name, artifactsig.KeyID(signer.Public().(ed25519.PublicKey)))
	}
	if _, scanErr := contract.BuildManifest(nil, map[string]string{name: k.Root}, contract.BuildOptions{
		SkillDiagnostic: func(message string) { log.Printf("warning: %s", message) },
	}); scanErr != nil {
		log.Printf("warning: KB %q MCP descriptor scan: %v", name, scanErr)
	}
	mounted = mountedKB{kb: k, signer: signer}
	if !opts.deferIndex {
		mounted.index = openMountIndex(k)
	}
	return mounted, nil, nil
}

// openMountIndex opens the KB's SQLite search index and reconciles it with
// out-of-band changes. Best-effort: nil means the in-memory index is used.
func openMountIndex(k *kb.KB) *sqlindex.Index {
	sqlPath := filepath.Join(k.Root, ".cartographer", "index.db")
	ix, err := sqlindex.Open(sqlPath)
	if err != nil {
		log.Printf("sqlindex: open %s: %v (falling back to in-memory)", sqlPath, err)
		return nil
	}
	log.Printf("sqlindex: opened %s", sqlPath)

	if stats, err := mcpserver.EnsureSQLIndexFresh(k, ix); err != nil {
		log.Printf("sqlindex: reconcile %s: %v", sqlPath, err)
	} else if stats.Indexed > 0 || stats.Updated > 0 || stats.Removed > 0 {
		log.Printf("sqlindex: reconciled at startup: indexed=%d updated=%d removed=%d", stats.Indexed, stats.Updated, stats.Removed)
	}
	return ix
}
