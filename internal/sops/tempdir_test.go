package sops

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestHermeticEnv_MissingTempDirIsNamed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, missing)
	}
	_, _, err := hermeticEnv(nil)
	if err == nil || !strings.Contains(err.Error(), "TMPDIR of the server must be") {
		t.Fatalf("hermeticEnv = %v", err)
	}
	// D1278: the folder is for the server log, not for the caller.
	if strings.Contains(err.Error(), missing) {
		t.Errorf("public text carries a server path: %v", err)
	}
	if got := Detail(err); !strings.Contains(got, missing) {
		t.Errorf("Detail = %q, lacks the folder", got)
	}
}
