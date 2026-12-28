package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/blocktext"
	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/configurator"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// A removal refused because the client kept saving its file exits 3 like a
// registration, and the lock keeps the artifact for the next sync.
func TestCmdSync_ARemovalRefusedAsChangedExits3AndIsRetried(t *testing.T) {
	for _, tc := range []struct {
		provider, file, content string
		seam                    *func()
		save                    func(content, n string) string
	}{
		{
			"codex", ".codex/config.toml",
			"# cartographer:mcp:extra:begin\n[mcp_servers.extra]\nurl = \"https://example.com/x\"\n# cartographer:mcp:extra:end\n",
			&blocktext.AfterRead,
			func(content, n string) string { return content + "# save " + n + "\n" },
		},
		{
			"claude", ".claude.json",
			`{"mcpServers":{"extra":{"type":"http","url":"https://example.com/x"}}}`,
			&provisioning.AfterJSONRead,
			func(content, n string) string { return strings.Replace(content, "{", `{"save`+n+`":1,`, 1) },
		},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
			defer srv.Close()
			dir := t.TempDir()
			setHome(t, dir)
			cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{tc.provider}, KnownKBs: []string{"alpha"}}
			if err := clientconfig.Save(dir, cfg); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, filepath.FromSlash(tc.file))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			var lockFile provisioning.LockFile
			lockFile.SetProvider(tc.provider, provisioning.Lock{Provider: tc.provider, Managed: []provisioning.ManagedFile{
				{Kind: "mcp", Name: "extra", Path: tc.file, Source: "kb:alpha"},
			}})
			if err := provisioning.WriteLockFile(lockFilePath(dir), lockFile); err != nil {
				t.Fatal(err)
			}
			locked := func() bool {
				lf, err := provisioning.ReadLockFile(lockFilePath(dir))
				if err != nil {
					t.Fatal(err)
				}
				return slices.ContainsFunc(lf.ForProvider(tc.provider).Managed, func(m provisioning.ManagedFile) bool { return m.Name == "extra" })
			}

			previous, saves := *tc.seam, 0
			*tc.seam = func() {
				saves++
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.save(string(data), strconv.Itoa(saves))), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { *tc.seam = previous })
			var code int
			stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
			data, _ := os.ReadFile(path)
			if code != exitPartiallyConnected || !strings.Contains(stderr, "changed by another process") || !locked() || !strings.Contains(string(data), "extra") {
				t.Fatalf("sync = %d, locked = %v, stderr:\n%s\nfile:\n%s", code, locked(), stderr, data)
			}

			*tc.seam = previous
			withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
			data, _ = os.ReadFile(path)
			if code != 0 || locked() || strings.Contains(string(data), "example.com/x") {
				t.Errorf("quiet sync = %d, locked = %v, file:\n%s", code, locked(), data)
			}
		})
	}
}

// A removal of an MCP entry refused as changed exits 3, though the writes that
// follow it go through, and the next sync removes the entry.
func TestCmdSync_ARefusedEntryRemovalExits3AndIsRetried(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"claude"}, KnownKBs: []string{"alpha", "beta"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"wiki-beta":{"type":"http","url":"https://example.com/beta"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The client saves on the first three reads: the absent "wiki" entry and
	// the two attempts to remove "wiki-beta".
	saves := 0
	restore := configurator.SetAfterMergeRead(func() {
		if saves++; saves > 3 {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), "{", `{"save`+strconv.Itoa(saves)+`":1,`, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(restore)
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	data, _ := os.ReadFile(path)
	if code != exitPartiallyConnected || !strings.Contains(stderr, "run the sync again") || !strings.Contains(string(data), "wiki-beta") {
		t.Fatalf("sync = %d, stderr:\n%s\nfile:\n%s", code, stderr, data)
	}

	restore()
	withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	data, _ = os.ReadFile(path)
	if code != 0 || strings.Contains(string(data), "wiki-beta") {
		t.Errorf("quiet sync = %d, file:\n%s", code, data)
	}
}

// The removal of an orphaned projection refused as changed exits 3, and the
// projection stays in the lock for the next sync.
func TestCmdSync_ARefusedProjectionPruneExits3AndIsRetried(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"codex"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	path := filepath.Join(ws, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# cartographer:mcp:extra:begin\n[mcp_servers.extra]\nurl = \"https://example.com/x\"\n# cartographer:mcp:extra:end\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projection := provisioning.Projection{Provider: "codex", Workspace: ws}
	var lockFile provisioning.LockFile
	lockFile.SetProjection(projection, provisioning.Lock{Provider: "codex", BaseDir: ws, Managed: []provisioning.ManagedFile{
		{Kind: "mcp", Name: "extra", Path: ".codex/config.toml", Source: "kb:alpha"},
	}})
	if err := provisioning.WriteLockFile(lockFilePath(dir), lockFile); err != nil {
		t.Fatal(err)
	}
	locked := func() bool {
		lf, err := provisioning.ReadLockFile(lockFilePath(dir))
		if err != nil {
			t.Fatal(err)
		}
		return len(lf.ForProjection(projection).Managed) > 0
	}

	previous, saves := blocktext.AfterRead, 0
	blocktext.AfterRead = func() {
		saves++
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(string(data)+"# save "+strconv.Itoa(saves)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { blocktext.AfterRead = previous })
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	data, _ := os.ReadFile(path)
	if code != exitPartiallyConnected || !strings.Contains(stderr, "run the sync again") || !locked() || !strings.Contains(string(data), "example.com/x") {
		t.Fatalf("sync = %d, locked = %v, stderr:\n%s\nfile:\n%s", code, locked(), stderr, data)
	}

	blocktext.AfterRead = previous
	withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	data, _ = os.ReadFile(path)
	if code != 0 || locked() || strings.Contains(string(data), "example.com/x") {
		t.Errorf("quiet sync = %d, locked = %v, file:\n%s", code, locked(), data)
	}
}

// A registration refused because the client kept saving its file is no symlink
// refusal: sync and connect say to run again.
func TestSyncRefusedExit_AChangedFileIsNotASymlink(t *testing.T) {
	a := contract.Artifact{Kind: "hook", Name: "extra", Source: "kb:alpha"}
	results := map[string]provisioning.AppliedResult{"claude": {
		Refused: []contract.Artifact{a}, RefusedChanged: []contract.Artifact{a}, ChangedFile: "settings.json",
	}}
	skipped := skippedParts(nil, nil, results)
	var out strings.Builder
	syncRefusedExit(&out, syncResult{Applied: results, Refused: skipped, UnusableConfig: map[string]string{"claude": "settings.json" + changedSuffix}})
	status, ok := providerStatusLine("claude", skipped["claude"], provisioning.AppliedResult{}, false, "")
	for _, got := range []string{out.String(), status} {
		if ok || !strings.Contains(got, "changed by another process") || strings.Contains(got, "symlink") {
			t.Errorf("line = %q, connected = %v", got, ok)
		}
	}
}

// The hooks connect ensures itself say the same when their file keeps changing.
func TestEnsureBootstrapRefusals_AChangedFileIsNotASymlink(t *testing.T) {
	dir := t.TempDir()
	setHome(t, dir)
	path := filepath.Join(dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	previous, saves := provisioning.AfterJSONRead, 0
	provisioning.AfterJSONRead = func() {
		saves++
		if err := os.WriteFile(path, []byte(`{"save":`+strconv.Itoa(saves)+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { provisioning.AfterJSONRead = previous })
	_, refused, err := ensureBootstrapRefusals([]string{"claude"}, dir, false)
	if err != nil || len(refused["claude"]) == 0 {
		t.Fatalf("refused = %v, err = %v", refused, err)
	}
	// Alone, and beside an MCP entry refused for a symlink.
	for _, skipped := range [][]string{refused["claude"], append([]string{partMCPEntry}, refused["claude"]...)} {
		line, ok := providerStatusLine("claude", skipped, provisioning.AppliedResult{}, false, "")
		if ok || strings.Contains(line, partChangedFile) || (len(skipped) == len(refused["claude"]) && (!strings.Contains(line, "changed by another process") || strings.Contains(line, "symlink"))) {
			t.Errorf("line = %q, connected = %v", line, ok)
		}
	}
}

// An MCP artifact refused for an invalid config.toml is a file to fix, not a link.
func TestSyncRefusedExit_AnInvalidConfigIsNotASymlink(t *testing.T) {
	a := contract.Artifact{Kind: "mcp", Name: "extra", Source: "kb:alpha"}
	results := map[string]provisioning.AppliedResult{"codex": {
		Refused: []contract.Artifact{a}, RefusedChanged: []contract.Artifact{a}, InvalidFile: "config.toml",
	}}
	skipped := skippedParts(nil, nil, results)
	var out strings.Builder
	syncRefusedExit(&out, syncResult{Applied: results, Refused: skipped, UnusableConfig: map[string]string{"codex": "config.toml"}})
	status, ok := providerStatusLine("codex", skipped["codex"], provisioning.AppliedResult{}, false, "")
	for _, got := range []string{out.String(), status} {
		if ok || !strings.Contains(got, "not valid JSON or TOML") || strings.Contains(got, "symlink") {
			t.Errorf("line = %q, connected = %v", got, ok)
		}
	}
}

// A hook sync ensures itself, refused as changed twice, exits 3.
func TestCmdSync_ABootstrapHookRefusedAsChangedExits3(t *testing.T) {
	srv := multiKBServer(t, `{"status":"ok","kbs":[{"name":"alpha"}]}`)
	defer srv.Close()
	dir := t.TempDir()
	setHome(t, dir)
	cfg := &clientconfig.Config{ServerURL: srv.URL + "/mcp", ServerName: "wiki", Token: "${TOKEN}", Agents: []string{"claude"}, KnownKBs: []string{"alpha"}}
	if err := clientconfig.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	previous, saves := provisioning.AfterJSONRead, 0
	provisioning.AfterJSONRead = func() {
		saves++
		if err := os.WriteFile(path, []byte(`{"save":`+strconv.Itoa(saves)+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { provisioning.AfterJSONRead = previous })
	var code int
	stderr := withStderr(t, func() { withStdout(t, func() { code = cmdSync(nil) }) })
	if code != exitPartiallyConnected || !strings.Contains(stderr, "settings.json was changed by another process") {
		t.Errorf("sync = %d, stderr:\n%s", code, stderr)
	}
}

func TestChangedPruneFile_NamesTheChangedFileNotAnInvalidOne(t *testing.T) {
	dir := t.TempDir()
	invalid, changed := filepath.Join(dir, "config.toml"), filepath.Join(dir, "hooks.json")
	err := &provisioning.PruneRefusedError{Refusals: []provisioning.PruneRefusal{
		{Err: &configurator.UnusableConfigError{Path: invalid}},
		{Err: configurator.ChangedRefusal(changed, safewrite.ErrChangedUnderneath)},
	}}
	if path, ok := changedPruneFile(err); !ok || path != changed {
		t.Errorf("changedPruneFile = %q, %v, want %q", path, ok, changed)
	}
}
