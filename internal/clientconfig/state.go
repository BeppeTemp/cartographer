package clientconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// StateFileName is the machine-written cache next to .cartographer.yaml (D747),
// in the same directory as the client lock files. It holds what the server
// advertised at the last connect or sync, so that a sync that only refreshes
// the cache never touches the file a person edits. Never hand-edited.
const StateFileName = ".cartographer-state.json"

// stateFile is the JSON shape of StateFileName: the server-owned caches and, since
// D906, the list of connected agents, which a person never edits. The two
// opt-outs below were here before the machine file (D1728): the
// machine file is their source of truth, and they are still written here, a copy
// for the older clients that read them from here, until the minor after the one
// that introduced it.
type stateFile struct {
	// KnownKBs is the KB names advertised at the last successful connect/sync.
	KnownKBs []string `json:"known_kbs"`
	// KBChange is the last sync that changed KnownKBs. Absent in a state file
	// written before it, and while nothing was recorded.
	KBChange *KBChange `json:"kb_change,omitempty"`
	// UnnamedKBs are the KBs seen only by a `sync --client` or an unattended
	// run: the next sync somebody reads still has to name the ones no agent
	// receives.
	UnnamedKBs []string `json:"unnamed_kbs,omitempty"`
	// UnnamedLoggedKBs are those of UnnamedKBs an unattended run has logged.
	UnnamedLoggedKBs []string `json:"unnamed_logged_kbs,omitempty"`
	// ServerMountMode and ServerRoutedPath record the mount topology (D187).
	ServerMountMode  string `json:"server_mount_mode,omitempty"`
	ServerRoutedPath string `json:"server_routed_path,omitempty"`
	// Agents are the connected provider names. A pointer, so an absent key (a
	// state file from before D906: read the YAML's list) is told from an empty
	// list (every client disconnected).
	Agents *[]string `json:"agents,omitempty"`
	// SyncTimerOptOut is the operator's `service sync-timer uninstall` (D325).
	// A copy: the machine file holds it now.
	SyncTimerOptOut bool `json:"sync_timer_opt_out,omitempty"`
	// TrayOptOut is the operator's `service tray uninstall` or `service install
	// --no-tray` (D1482): upgrade-repair then does not bring the tray back.
	// A copy, like SyncTimerOptOut.
	TrayOptOut bool `json:"tray_opt_out,omitempty"`
}

// KBChange records what the last sync that changed the KBs the server mounts
// (known_kbs) added and removed. Server-owned, like KnownKBs: written by the sync
// in the save that writes known_kbs, never by a person.
type KBChange struct {
	// At is the time of that sync, RFC 3339.
	At      string   `json:"at"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// StatePath returns the full path to the state file inside dir.
func StatePath(dir string) string { return filepath.Join(dir, StateFileName) }

// loadState reads the state file. ok is false when it is absent or cannot be
// read or parsed: it is a cache, so the caller falls back to the legacy keys of
// the YAML file and the next sync rebuilds it. A corrupt file is reported once
// on stderr rather than failing the command.
func loadState(dir string) (s stateFile, ok bool) {
	data, err := os.ReadFile(StatePath(dir))
	if err == nil {
		if err = json.Unmarshal(data, &s); err == nil {
			return s, true
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		// Not "the next sync rebuilds it": since D906 the file holds the
		// connected agents, which no sync can rebuild. The next save keeps a copy
		// as .bak before replacing it. The opt-outs are in the machine file.
		fmt.Fprintf(os.Stderr, "clientconfig: ignoring %s (%v); the known KBs come back with the next sync, but the connected agents it held do not: run `cartographer connect` again (a copy is kept as %s.bak)\n", StatePath(dir), err, StateFileName)
	}
	return stateFile{}, false
}

// writeState writes the state file when it differs from what is on disk. A
// machine that has never synced, and has no state file yet, gets none.
func writeState(dir string, cfg *Config) error {
	_, err := writeStateChanged(dir, cfg)
	return err
}

// writeStateChanged is writeState and says whether it wrote anything.
func writeStateChanged(dir string, cfg *Config) (bool, error) {
	s := stateFile{KnownKBs: cfg.KnownKBs, KBChange: cfg.KBChange, UnnamedKBs: cfg.UnnamedKBs, UnnamedLoggedKBs: cfg.UnnamedLoggedKBs, ServerMountMode: cfg.ServerMountMode, ServerRoutedPath: cfg.ServerRoutedPath, SyncTimerOptOut: cfg.SyncTimerOptOut, TrayOptOut: cfg.TrayOptOut}
	if cfg.Agents != nil {
		agents := cfg.Agents
		s.Agents = &agents
	}
	if s.KnownKBs == nil {
		s.KnownKBs = []string{}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return false, fmt.Errorf("clientconfig: marshal state: %w", err)
	}
	data = append(data, '\n')
	old, readErr := os.ReadFile(StatePath(dir))
	if readErr != nil && len(s.KnownKBs) == 0 && s.ServerMountMode == "" && s.ServerRoutedPath == "" && s.KBChange == nil && len(s.UnnamedKBs) == 0 && s.Agents == nil && !s.SyncTimerOptOut && !s.TrayOptOut {
		return false, nil
	}
	if bytes.Equal(old, data) {
		return false, nil
	}
	// An unreadable state is about to be replaced by what this save knows,
	// which lacks what only it held: keep the bytes for the operator.
	if readErr == nil && !json.Valid(old) {
		if err := writeAtomic(dir, StateFileName+".bak", old); err != nil {
			return false, err
		}
	}
	return true, writeAtomic(dir, StateFileName, data)
}

// writeAtomic replaces dir/name with data through a temp file and a rename.
func writeAtomic(dir, name string, data []byte) error {
	return writeAtomicMode(dir, name, data, 0o644, false)
}

// writeAtomicMode replaces dir/name through a temp file in the same directory
// and a rename, after an fsync of the temp file, so a crash leaves the old file
// or the new one and never an empty one.
//
// A dotfile manager (stow, yadm) keeps the file as a symlink into its
// repository, and that is the documented case: the link is resolved and the
// target replaced, so the link survives and the repository sees the change.
// This is the operator's own file, written on their own command, unlike the
// client directories of internal/provisioning, where a link is refused because
// it can divert a write into somebody else's checkout (D148).
//
// The mode of an existing file is kept: a file the operator closed to 0600 is
// never loosened. newMode is only for a file that does not exist yet. private
// (the file carries a literal token) takes group and other access away, never
// gives any.
func writeAtomicMode(dir, name string, data []byte, newMode os.FileMode, private bool) error {
	path := filepath.Join(dir, name)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	mode := newMode
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if private {
		mode &^= 0o077
		if mode == 0 {
			mode = 0o600
		}
	}
	safewrite.RemoveStaleTemps(filepath.Dir(path), name+".tmp-")
	tmp, err := os.CreateTemp(filepath.Dir(path), name+".tmp-*")
	if err != nil {
		return fmt.Errorf("clientconfig: create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: write temp: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: chmod temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("clientconfig: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("clientconfig: close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("clientconfig: replace %s: %w", path, err)
	}
	return nil
}
