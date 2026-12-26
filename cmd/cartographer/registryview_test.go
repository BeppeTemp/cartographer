package main

import (
	"slices"
	"testing"
)

// AC-kb-registry-37: the entry a KB was born from is what kb_status is given.
func TestRegistryInfoFollowsTheEntries(t *testing.T) {
	f := newFollowFixture(t)
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")), "project: proj-1", `grants: ["ghost:r"]`)

	got, ok := f.lm.registryInfo("kb-p1")
	if !ok || got.Project != "proj-1" || got.Lifecycle != "active" || !slices.Equal(got.Grants, []string{"ghost:r"}) ||
		len(got.Findings) != 1 || got.Findings[0].Code != "unknown_role" {
		t.Errorf("kb-p1: %v %+v", ok, got)
	}
	reg, ok := f.lm.registryInfo("kb-a")
	if !ok || !reg.Registry || reg.Entries != 1 || reg.Mounted != 1 || reg.Head == "" || reg.LastPass == "" {
		t.Errorf("registry: %v %+v", ok, reg)
	}
	if info, ok := f.lm.registryInfo("kb-x"); ok {
		t.Errorf("a KB with no entry: %+v", info)
	}

	// An invalid entry reports its findings alone.
	f.entry(t, "kb-p1", "lifecycle: gone")
	got, ok = f.lm.registryInfo("kb-p1")
	if !ok || got.Lifecycle != "" || got.Project != "" || len(got.Findings) != 1 || got.Findings[0].Code != "bad_lifecycle" {
		t.Errorf("invalid entry: %v %+v", ok, got)
	}
}

// `mounted` counts the KBs the registry created or adopted that are served.
func TestRegistryInfoMounted(t *testing.T) {
	f := newFollowFixture(t)
	_, dir := f.discovered(t, "kb-p2")
	f.mountAt(t, "kb-p2", dir)
	f.start(t)
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "kb-p1")))
	f.entry(t, "kb-p2", "lifecycle: gone")
	mounted := func(when string) {
		t.Helper()
		if reg, _ := f.lm.registryInfo("kb-a"); reg.Mounted != 1 {
			t.Errorf("%s: mounted = %d, want 1", when, reg.Mounted)
		}
	}
	mounted("a KB never adopted")
	f.entry(t, "kb-p1", remoteLine(f.remote(t, "other")))
	if !f.mounted("kb-p1") || !slices.Equal(f.codes("kb-p1"), []string{"remote_mismatch"}) {
		t.Fatalf("mounted %v, findings %v", f.mounted("kb-p1"), f.codes("kb-p1"))
	}
	mounted("an edited remote")
}
