package config

import (
	"strings"
	"testing"
)

// AC-foreign-tree-5: a remote-less kbs[] entry with allow_foreign is the
// override of the discovered folder of that name and warns of nothing; one
// without it keeps the "no remote" warning.
func TestLoadKBAllowForeign(t *testing.T) {
	cfg, err := loadKBsYAML(t, "kbs:\n  - name: code-repo\n    allow_foreign: true\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.KBs) != 1 || !cfg.KBs[0].AllowForeign {
		t.Fatalf("KBs = %+v", cfg.KBs)
	}
	if !cfg.AllowForeign("code-repo") || cfg.AllowForeign("other") {
		t.Errorf("AllowForeign(name) is wrong for %+v", cfg.KBs)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", cfg.Warnings)
	}

	cfg, err = loadKBsYAML(t, "kbs:\n  - name: code-repo\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "no remote") {
		t.Errorf("warnings = %v, want the no-remote warning", cfg.Warnings)
	}
	if cfg.AllowForeign("code-repo") {
		t.Error("an entry without the key allows nothing")
	}

	cfg, err = loadKBsYAML(t, "kbs:\n  - name: code-repo\n    allow_foriegn: true\n")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	if !strings.Contains(joined, "allow_foriegn") {
		t.Errorf("a misspelt key is not warned: %v", cfg.Warnings)
	}
}

// An allow_foreign entry with neither name nor remote names no KB: it is warned
// about, not silently ignored.
func TestLoadKBAllowForeignWithoutNameWarns(t *testing.T) {
	cfg, err := loadKBsYAML(t, "kbs:\n  - allow_foreign: true\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "allow_foreign needs a name") {
		t.Errorf("warnings = %v", cfg.Warnings)
	}
}

