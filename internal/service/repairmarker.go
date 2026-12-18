package service

import (
	"os"
	"path/filepath"
)

// repairMarkerName is the file, under StateDir, that says the job is unloaded
// because a binary switch of `upgrade-repair` unloaded it and did not load it
// again (#2885), not because its user stopped it: the next upgrade-repair
// starts it. Stop and Uninstall clear it, a deliberate stop supersedes it.
const repairMarkerName = "upgrade-repair-stopped"

// RepairMarkerPath is the marker's path; a variable so tests point it at a temp dir.
var RepairMarkerPath = func() (string, error) {
	dir, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, repairMarkerName), nil
}

// SetRepairMarker records that the job is about to be unloaded by a switch.
func SetRepairMarker() error {
	p, err := RepairMarkerPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("upgrade-repair unloaded the service\n"), 0o600)
}

// ClearRepairMarker removes the marker and reports whether it was there.
func ClearRepairMarker() bool {
	p, err := RepairMarkerPath()
	if err != nil {
		return false
	}
	return os.Remove(p) == nil
}
