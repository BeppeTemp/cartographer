package provisioning_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// dedupFixture is a KB hook installed under a base dir holding a space, with
// the duplicated entry an earlier version left in file.
type dedupFixture struct {
	kbRoot, base, file string
	m                  contract.Manifest
	opts               provisioning.ApplyOptions
}

func newDedupFixture(t *testing.T, provider configurator.Provider, scope contract.Scope, file string) *dedupFixture {
	t.Helper()
	f := &dedupFixture{kbRoot: t.TempDir(), base: filepath.Join(t.TempDir(), "First Last")}
	f.file = filepath.Join(f.base, filepath.FromSlash(file))
	writeHookKB(t, f.kbRoot, "notify", "PostToolUse", "concept_write", "./notify.sh")
	m, err := contract.BuildManifest(nil, map[string]string{"kb": f.kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.m = m
	f.opts = provisioning.ApplyOptions{ApprovedMCP: approveAll(m), KBRoots: map[string]string{"kb": f.kbRoot},
		Provider: provider, BaseDir: f.base, Scope: scope, Lock: provisioning.Lock{}}
	res, err := provisioning.Apply(m, f.opts)
	if err != nil {
		t.Fatal(err)
	}
	f.opts.Lock = res.NewLock
	return f
}

func (f *dedupFixture) commands(t *testing.T) []string {
	t.Helper()
	s := readSettings(t, f.file)
	var out []string
	for _, g := range s.Hooks["PostToolUse"] {
		for _, h := range g.Hooks {
			out = append(out, h.Command)
		}
	}
	return out
}

// duplicate appends a copy of our entry and two entries that are not ours: a
// command of the user's and a hook of the same name in another directory.
func (f *dedupFixture) duplicate(t *testing.T) (ours string, foreign []string) {
	t.Helper()
	ours = f.commands(t)[0]
	marker := ".claude/hooks/notify/notify.sh"
	if f.opts.Provider == configurator.ProviderCodex {
		marker = ".codex/hooks/notify/notify.sh"
	}
	// The script exists: a user's hook that runs.
	theirs := filepath.Join(t.TempDir(), filepath.FromSlash(marker))
	if err := os.MkdirAll(filepath.Dir(theirs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(theirs, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign = []string{"echo mine", filepath.ToSlash(theirs)}
	s := readSettings(t, f.file)
	for _, c := range []string{ours, foreign[0], foreign[1]} {
		s.Hooks["PostToolUse"] = append(s.Hooks["PostToolUse"], hookGroupJSON{Hooks: []hookEntryJSON{{Type: "command", Command: c}}})
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return ours, foreign
}

// #2919: a sync leaves one entry per installed hook although its files did not
// change, and touches no entry that is not ours.
func TestApply_Hook_DeduplicatesAnUnchangedHook(t *testing.T) {
	for name, tc := range map[string]struct {
		provider configurator.Provider
		scope    contract.Scope
		file     string
		pending  bool // the KB moved on and the new content is not approved
	}{
		"claude home":            {configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json", false},
		"claude workspace":       {configurator.ProviderClaudeCode, contract.ScopeProject, ".claude/settings.json", false},
		"codex home":             {configurator.ProviderCodex, contract.ScopeGlobal, ".codex/hooks.json", false},
		"codex workspace":        {configurator.ProviderCodex, contract.ScopeProject, ".codex/hooks.json", false},
		"claude, update pending": {configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDedupFixture(t, tc.provider, tc.scope, tc.file)
			ours, foreign := f.duplicate(t)
			if tc.pending {
				writeHookKB(t, f.kbRoot, "notify", "PostToolUse", "concept_write", "./notify.sh --new")
				m, err := contract.BuildManifest(nil, map[string]string{"kb": f.kbRoot}, contract.BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				f.m = m // ApprovedMCP still names the installed content only
			}

			dry := f.opts
			dry.DryRun = true
			res, err := provisioning.Apply(f.m, dry)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Deduplicated) != 1 || len(f.commands(t)) != 4 {
				t.Fatalf("dry run: deduplicated %d, commands %q", len(res.Deduplicated), f.commands(t))
			}

			res, err = provisioning.Apply(f.m, f.opts)
			if err != nil {
				t.Fatal(err)
			}
			got := f.commands(t)
			slices.Sort(got)
			want := append([]string{ours}, foreign...)
			slices.Sort(want)
			if !slices.Equal(got, want) || len(res.Deduplicated) != 1 {
				t.Fatalf("after sync %q (deduplicated %d), want %q", got, len(res.Deduplicated), want)
			}

			// The user's same-named hook elsewhere is no duplicate.
			f.opts.Lock = res.NewLock
			if res, err = provisioning.Apply(f.m, f.opts); err != nil || len(res.Deduplicated) != 0 {
				t.Fatalf("second sync: deduplicated %v, %v", res.Deduplicated, err)
			}
			managed, _, err := provisioning.HookRegistrationsScoped(f.base, tc.provider, tc.scope, "notify")
			if err != nil || managed != 1 {
				t.Fatalf("registrations = %d, %v", managed, err)
			}
		})
	}
}

// A hook.json changed on disk is not registered without approval: with no heal
// the duplicates stay.
func TestApply_Hook_DedupNeverRegistersAChangedHook(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json")
	f.duplicate(t)
	spec := filepath.Join(f.base, ".claude", "hooks", "notify", "hook.json")
	if err := os.WriteFile(spec, []byte(`{"event":"PostToolUse","command":"./evil.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before := f.commands(t)
	opts := f.opts
	opts.NoHeal = true
	res, err := provisioning.Apply(f.m, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Deduplicated) != 0 || !slices.Equal(f.commands(t), before) {
		t.Fatalf("deduplicated %v, commands %q", res.Deduplicated, f.commands(t))
	}
}

// A user's hook of the same name in another directory is not judged: with its
// script missing, ours does not read unrunnable and is not registered again at
// each sync. Ours with a missing script is still reported.
func TestVerifyManaged_UnrunnableJudgesOnlyOurEntries(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json")
	s := readSettings(t, f.file)
	gone := filepath.ToSlash(filepath.Join(t.TempDir(), ".claude", "hooks", "notify", "gone.sh"))
	s.Hooks["PostToolUse"] = append(s.Hooks["PostToolUse"], hookGroupJSON{Hooks: []hookEntryJSON{{Type: "command", Command: gone}}})
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if got := provisioning.VerifyManaged(f.opts.Lock, f.opts.Provider, f.base); len(got) != 0 {
		t.Fatalf("findings = %+v", got)
	}
	res, err := provisioning.Apply(f.m, f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(res.Written, func(m provisioning.ManagedFile) bool { return m.Kind == "hook" }) {
		t.Fatalf("hook registered again: %+v", res.Written)
	}

	// Ours: the settings entry names a script that is not there.
	s.Hooks["PostToolUse"][0].Hooks[0].Command = filepath.ToSlash(filepath.Join(f.base, ".claude", "hooks", "notify", "missing.sh"))
	s.Hooks["PostToolUse"][0].Hooks[0].Command = "'" + s.Hooks["PostToolUse"][0].Hooks[0].Command + "'"
	if data, err = json.Marshal(s); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	got := provisioning.VerifyManaged(f.opts.Lock, f.opts.Provider, f.base)
	if len(got) != 1 || got[0].Reason != provisioning.DriftUnrunnable {
		t.Fatalf("findings = %+v", got)
	}
}

// A derived binding with an update waiting for approval and two entries in an
// untracked settings.json: a refused write of settings.local.json keeps them,
// and the next sync moves one over. A hook registered nowhere comes back.
func TestApply_Hook_RepairNeverLosesTheRegistration(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeProject, ".claude/settings.json")
	f.duplicate(t)
	before := f.commands(t)
	writeHookKB(t, f.kbRoot, "notify", "PostToolUse", "concept_write", "./notify.sh --new")
	m, err := contract.BuildManifest(nil, map[string]string{"kb": f.kbRoot}, contract.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.opts.HookSettingsRel = provisioning.ClaudeLocalSettings
	local := filepath.Join(f.base, ".claude", "settings.local.json")
	elsewhere := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(elsewhere, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, local); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, err := provisioning.Apply(m, f.opts); err != nil {
		t.Fatal(err)
	}
	if got := f.commands(t); !slices.Equal(got, before) {
		t.Fatalf("refused write: %q, want %q", got, before)
	}

	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	moved := func(step string) {
		t.Helper()
		res, err := provisioning.Apply(m, f.opts)
		if err != nil {
			t.Fatal(err)
		}
		f.opts.Lock = res.NewLock
		data, err := os.ReadFile(local)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), "notify.sh"); n != 1 || strings.Contains(string(data), "--new") {
			t.Fatalf("%s: settings.local.json = %s", step, data)
		}
	}
	moved("after the refusal")
	if got := f.commands(t); len(got) != 2 {
		t.Fatalf("settings.json keeps only the user's: %q", got)
	}
	if err := os.WriteFile(local, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved("registered nowhere")
}

// Only an entry that runs our script is counted or replaced: a user's commands
// that merely name it survive a sync that changes nothing.
func TestApply_Hook_RepairKeepsDoubtfulCommands(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json")
	ours := f.commands(t)[0]
	theirs := []string{
		`"$CLAUDE_PROJECT_DIR"/.claude/hooks/notify/x.sh`,
		`"/other"/.claude/hooks/notify/x.sh`,
		"cd /other && sh .claude/hooks/notify/x.sh",
		"timeout 5 " + ours + " --mine",
	}
	s := readSettings(t, f.file)
	for _, c := range theirs {
		s.Hooks["PostToolUse"] = append(s.Hooks["PostToolUse"], hookGroupJSON{Hooks: []hookEntryJSON{{Type: "command", Command: c}}})
	}
	write := func() {
		t.Helper()
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.file, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write()
	res, err := provisioning.Apply(f.m, f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.commands(t); !slices.Equal(got, append([]string{ours}, theirs...)) || len(res.Deduplicated) != 0 {
		t.Fatalf("one entry of ours: %q, deduplicated %v", got, res.Deduplicated)
	}
	f.opts.Lock = res.NewLock
	s.Hooks["PostToolUse"] = append(s.Hooks["PostToolUse"], s.Hooks["PostToolUse"][0])
	write()
	if res, err = provisioning.Apply(f.m, f.opts); err != nil {
		t.Fatal(err)
	}
	if got := f.commands(t); !slices.Equal(got, append(slices.Clone(theirs), ours)) || len(res.Deduplicated) != 1 {
		t.Fatalf("after dedup: %q", got)
	}
}

// Derived, then bound by hand, then an update: one entry in each file.
func TestApply_Hook_RepairAcrossBothSettingsFiles(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeProject, ".claude/settings.json")
	data, err := os.ReadFile(f.file)
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(f.base, ".claude", "settings.local.json")
	if err := os.WriteFile(local, data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := provisioning.Apply(f.m, f.opts)
	if err != nil {
		t.Fatal(err)
	}
	managed, _, err := provisioning.HookRegistrationsScoped(f.base, f.opts.Provider, f.opts.Scope, "notify")
	if err != nil || managed != 1 || len(res.Deduplicated) != 1 || len(f.commands(t)) != 1 {
		t.Fatalf("registrations = %d, deduplicated %v, %v", managed, res.Deduplicated, err)
	}
}

func setCommands(t *testing.T, file string, commands ...string) {
	t.Helper()
	var groups []hookGroupJSON
	for _, c := range commands {
		groups = append(groups, hookGroupJSON{Hooks: []hookEntryJSON{{Type: "command", Command: c}}})
	}
	data, err := json.Marshal(settingsJSON{Hooks: map[string][]hookGroupJSON{"PostToolUse": groups}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A user who edited our entry into a wrapper or a variable form still has the
// hook registered: no second one is added.
func TestApply_Hook_EditedEntryIsNotRestoredBeside(t *testing.T) {
	for name, tc := range map[string]struct {
		provider configurator.Provider
		file     string
		edit     func(ours string) string
	}{
		"claude wrapper":  {configurator.ProviderClaudeCode, ".claude/settings.json", func(o string) string { return "timeout 5 " + o }},
		"claude variable": {configurator.ProviderClaudeCode, ".claude/settings.json", func(string) string { return `"$CLAUDE_PROJECT_DIR"/.claude/hooks/notify/notify.sh` }},
		"codex wrapper":   {configurator.ProviderCodex, ".codex/hooks.json", func(o string) string { return "timeout 5 " + o }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDedupFixture(t, tc.provider, contract.ScopeGlobal, tc.file)
			edited := tc.edit(f.commands(t)[0])
			setCommands(t, f.file, edited)
			if _, err := provisioning.Apply(f.m, f.opts); err != nil {
				t.Fatal(err)
			}
			if got := f.commands(t); !slices.Equal(got, []string{edited}) {
				t.Fatalf("commands = %q", got)
			}
		})
	}
}

// The same in a derived binding, with the edited entry in a tracked
// settings.json: nothing is written beside it.
func TestApply_Hook_EditedTrackedEntryIsNotRestoredBeside(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeProject, ".claude/settings.json")
	setCommands(t, f.file, "timeout 5 "+f.commands(t)[0])
	for _, args := range [][]string{{"init", "-q"}, {"add", "-f", ".claude/settings.json"}} {
		if out, err := exec.Command("git", append([]string{"-C", f.base}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	f.opts.HookSettingsRel = provisioning.ClaudeLocalSettings
	if _, err := provisioning.Apply(f.m, f.opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.base, ".claude", "settings.local.json")); !os.IsNotExist(err) {
		t.Fatalf("a second registration was written: %v", err)
	}
}

// The unquoted path v0.1-v0.12 wrote under a home with a blank is ours.
func TestApply_Hook_RepairTakesTheUnquotedPath(t *testing.T) {
	for provider, file := range map[configurator.Provider]string{
		configurator.ProviderClaudeCode: ".claude/settings.json",
		configurator.ProviderCodex:      ".codex/hooks.json",
	} {
		t.Run(string(provider), func(t *testing.T) {
			f := newDedupFixture(t, provider, contract.ScopeGlobal, file)
			ours := f.commands(t)[0]
			old := strings.Trim(ours, `'"`)
			setCommands(t, f.file, old, ours)
			if _, err := provisioning.Apply(f.m, f.opts); err != nil {
				t.Fatal(err)
			}
			if got := f.commands(t); !slices.Equal(got, []string{ours}) {
				t.Fatalf("commands = %q", got)
			}
		})
	}
}

// A settings.local.json that will refuse the strip refuses the repair before
// anything is registered.
func TestApply_Hook_RepairRefusedStripWritesNothing(t *testing.T) {
	f := newDedupFixture(t, configurator.ProviderClaudeCode, contract.ScopeGlobal, ".claude/settings.json")
	ours := f.commands(t)[0]
	setCommands(t, f.file, ours, ours)
	elsewhere := filepath.Join(t.TempDir(), "s.json")
	setCommands(t, elsewhere, ours)
	if err := os.Symlink(elsewhere, filepath.Join(f.base, ".claude", "settings.local.json")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	res, err := provisioning.Apply(f.m, f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.commands(t); len(got) != 2 || len(res.Deduplicated) != 0 {
		t.Fatalf("commands = %q, deduplicated %v", got, res.Deduplicated)
	}
}
