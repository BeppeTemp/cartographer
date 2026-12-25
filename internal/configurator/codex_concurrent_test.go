package configurator

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

const (
	concurrentBlockBody = "[mcp_servers.cartographer]\nurl = \"https://example.com/mcp\""
	concurrentOrphan    = "[mcp_servers.cartographer]\nurl = \"https://example.com/old\"\n"
)

// codexShapes is one config.toml per step of the update that rewrites something.
func codexShapes() map[string]string {
	block := codexMCPBlockBegin + "\n" + concurrentBlockBody + "\n" + codexMCPBlockEnd + "\n"
	return map[string]string{
		"block write":        "model = \"m\"\n",
		"lone marker repair": concurrentOrphan + "\n" + codexMCPBlockEnd + "\n",
		"eviction":           codexMCPBlockBegin + "\n" + concurrentBlockBody + "\n\n[notice]\nseen = true\n" + codexMCPBlockEnd + "\n",
		"orphan adoption":    concurrentOrphan + "\n" + block,
	}
}

func codexFile(t *testing.T, content string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

// codexSaves makes the next n reads of config.toml be followed by Codex saving
// it, without comments, with a key of its own on top and a table at the end.
func codexSaves(t *testing.T, path string, n int) *string {
	t.Helper()
	last := new(string)
	saved := 0
	previous := afterCodexRead
	afterCodexRead = func() {
		if saved >= n {
			return
		}
		saved++
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "approval_policy") {
				kept = append(kept, line)
			}
		}
		*last = "approval_policy = \"on-request\"\n" + strings.Join(kept, "\n") + "\n[profiles.x" + strconv.Itoa(saved) + "]\nmodel = \"m\"\n"
		if err := os.WriteFile(path, []byte(*last), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterCodexRead = previous })
	return last
}

func applyConcurrentCodex(t *testing.T, dir string) error {
	t.Helper()
	r, err := Emit(&ServerConfig{Name: "cartographer", URL: "https://example.com/mcp"}, ProviderCodex)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Apply([]*EmitResult{r}, dir, false)
	return err
}

// AC-client-respects-project-1
func TestApplyCodex_KeepsClientSaveBetweenReadAndWrite(t *testing.T) {
	for name, content := range codexShapes() {
		t.Run(name, func(t *testing.T) {
			dir, path := codexFile(t, content)
			codexSaves(t, path, 1)
			if err := applyConcurrentCodex(t, dir); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			got := string(data)
			for _, want := range []string{"approval_policy = \"on-request\"", "[profiles.x1]"} {
				if !strings.Contains(got, want) {
					t.Errorf("lost %s:\n%s", want, got)
				}
			}
			if strings.Count(got, codexMCPBlockBegin) != 1 || strings.Count(got, "[mcp_servers.cartographer]") != 1 {
				t.Errorf("block not present exactly once:\n%s", got)
			}
		})
	}
}

// The standalone steps, which the hook migration and the prune call on their own.
// AC-client-respects-project-1
func TestCodexSteps_KeepClientSave(t *testing.T) {
	cartographer := func(key []string, _ string) bool { return len(key) == 2 && key[1] == "cartographer" }
	steps := map[string]func(dir, path string) error{
		"lone marker repair": func(dir, path string) error {
			_, err := RepairCodexLoneMarker(dir, path, codexMCPBlockBegin, codexMCPBlockEnd)
			return err
		},
		"eviction": func(dir, path string) error {
			_, err := EvictTablesFromBlockUnder(dir, path, codexMCPBlockBegin, codexMCPBlockEnd,
				func(key []string) bool { return key[0] == "mcp_servers" })
			return err
		},
		"orphan adoption": func(dir, path string) error {
			_, err := AdoptCodexOrphanTablesUnder(dir, path, cartographer)
			return err
		},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			// Codex keeps the comments of this save out of the way of the
			// markers: only the key it added has to survive.
			dir, path := codexFile(t, codexShapes()[name])
			saved := false
			previous := afterCodexRead
			afterCodexRead = func() {
				if saved {
					return
				}
				saved = true
				data, _ := os.ReadFile(path)
				if err := os.WriteFile(path, append([]byte("approval_policy = \"on-request\"\n"), data...), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { afterCodexRead = previous })
			if err := step(dir, path); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			if !strings.HasPrefix(string(data), "approval_policy = \"on-request\"\n") || string(data) == "approval_policy = \"on-request\"\n"+codexShapes()[name] {
				t.Errorf("save lost or step not redone:\n%s", data)
			}
		})
	}
}

// AC-client-respects-project-2
func TestApplyCodex_SecondChangeIsARefusal(t *testing.T) {
	dir, path := codexFile(t, "model = \"m\"\n")
	last := codexSaves(t, path, 2)
	err := applyConcurrentCodex(t, dir)
	if !errors.Is(err, ErrConfigChanged) || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want the changed-file refusal naming %s", err, path)
	}
	if data, _ := os.ReadFile(path); string(data) != *last {
		t.Errorf("file = %q, want Codex's bytes %q", data, *last)
	}
}

// A write through a temp file and a rename leaves a new file at the path, so it
// is never observed empty; an in-place truncating write keeps the old one.
// AC-client-respects-project-3
func TestAdoptAndEvict_DoNotTruncate(t *testing.T) {
	for name, content := range codexShapes() {
		t.Run(name, func(t *testing.T) {
			dir, path := codexFile(t, content)
			// A second name for the original file sees an in-place write.
			link := filepath.Join(dir, "original")
			if err := os.Link(path, link); err != nil {
				t.Skipf("no hard links: %v", err)
			}
			if err := applyConcurrentCodex(t, dir); err != nil {
				t.Fatal(err)
			}
			if data, _ := os.ReadFile(link); string(data) != content {
				t.Errorf("the original file was written in place:\n%s", data)
			}

			old := time.Now().Add(-time.Hour).Truncate(time.Second)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if err := applyConcurrentCodex(t, dir); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
				t.Errorf("an unchanged file was rewritten (%v)", err)
			}
		})
	}
}

func TestWriteCodexBlock_RefusesSymlinkWhenCurrent(t *testing.T) {
	block := codexMCPBlockBegin + "\n" + concurrentBlockBody + "\n" + codexMCPBlockEnd + "\n"
	dir, path := codexFile(t, block)
	target := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	_, err := WriteCodexBlock(dir, path, CodexBlockWrite{Begin: codexMCPBlockBegin, End: codexMCPBlockEnd, Body: concurrentBlockBody})
	if !errors.Is(err, safewrite.ErrSymlinkDestination) {
		t.Fatalf("err = %v, want the symlink refusal", err)
	}
}

// Removing the last entry deletes the file, but not over a save made meanwhile.
func TestRemove_KeepsClientSaveBeforeDelete(t *testing.T) {
	dir := t.TempDir()
	cfg := &ServerConfig{Name: "cartographer", URL: "https://example.com/mcp"}
	r, err := Emit(cfg, ProviderKiro)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply([]*EmitResult{r}, dir, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, r.FilePath)
	saved := false
	t.Cleanup(SetAfterRemoveRead(func() {
		if saved {
			return
		}
		saved = true
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = []byte(strings.Replace(string(data), "{", "{\n  \"mine\": true,", 1))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}))
	if _, err := Remove(cfg, ProviderKiro, dir, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "\"mine\"") || strings.Contains(string(data), "cartographer") {
		t.Errorf("save lost or entry kept (%v):\n%s", err, data)
	}
}

// A removal on a lone marker is one write: refused, the marker and the table
// both stay, and the next quiet run takes both.
func TestDropCodexLoneMarkerAndTables_OneGuardedWrite(t *testing.T) {
	owned := func(key []string, _ string) bool { return len(key) == 2 && key[1] == "cartographer" }
	// skip 1: the client starts saving after the first read, which a second
	// write of the same removal would run into.
	for _, c := range []struct{ skip, saves int }{{0, 1}, {0, 2}, {1, 2}} {
		saves := c.saves
		dir, path := codexFile(t, concurrentOrphan+"\n"+codexMCPBlockEnd+"\n")
		previous := afterCodexRead
		n, reads := 0, 0
		afterCodexRead = func() {
			if reads++; reads <= c.skip || n >= saves {
				return
			}
			n++
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append([]byte("k"+strconv.Itoa(n)+" = 1\n"), data...), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { afterCodexRead = previous })
		drop := func() (bool, error) {
			return DropCodexLoneMarkerAndTables(dir, path, codexMCPBlockBegin, codexMCPBlockEnd, owned)
		}

		_, err := drop()
		data, _ := os.ReadFile(path)
		got := string(data)
		if c.skip == 0 && saves == 2 {
			if !errors.Is(err, ErrConfigChanged) || !strings.Contains(got, codexMCPBlockEnd) || !strings.Contains(got, "[mcp_servers.cartographer]") {
				t.Fatalf("two saves: err = %v, file:\n%s", err, got)
			}
			if _, err = drop(); err != nil {
				t.Fatal(err)
			}
			data, _ = os.ReadFile(path)
			got = string(data)
		}
		if err != nil || strings.Contains(got, codexMCPBlockEnd) || strings.Contains(got, "[mcp_servers.cartographer]") || (c.skip == 0 && !strings.Contains(got, "k1 = 1")) {
			t.Errorf("%+v: err = %v, file:\n%s", c, err, got)
		}
		afterCodexRead = previous
	}
}
