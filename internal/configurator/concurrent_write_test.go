package configurator_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/configurator"
)

func concurrentFixture(t *testing.T) (*configurator.EmitResult, string, string) {
	t.Helper()
	baseDir := t.TempDir()
	path := filepath.Join(baseDir, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"foreign":{"serverUrl":"https://a.example/mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := configurator.Emit(&configurator.ServerConfig{Name: "cartographer", URL: "https://cartographer.example/mcp"}, configurator.ProviderAntigravity)
	if err != nil {
		t.Fatal(err)
	}
	return r, baseDir, path
}

// A client that saves its own state between our read and our rename keeps it
// (#2639): the merge is redone from the new bytes.
func TestApply_KeepsAClientWriteBetweenReadAndRename(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	fired := 0
	defer configurator.SetAfterMergeRead(func() {
		fired++
		if fired == 1 {
			if err := os.WriteFile(path, []byte(`{"clientState":"kept","mcpServers":{"foreign":{"serverUrl":"https://a.example/mcp"}}}`), 0o644); err != nil {
				t.Error(err)
			}
		}
	})()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), `"clientState"`) || !strings.Contains(string(got), `"foreign"`) || !strings.Contains(string(got), `"cartographer"`) {
		t.Fatalf("lost the client write or our entry: %s", got)
	}
	if !strings.Contains(string(got), "cartographer.example/mcp") {
		t.Fatalf("our entry is not the merged one: %s", got)
	}
}

// A file that keeps changing is refused, naming it, and left as the client wrote it.
func TestApply_RefusesAFileThatKeepsChanging(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	n := 0
	defer configurator.SetAfterMergeRead(func() {
		n++
		_ = os.WriteFile(path, []byte(`{"n":`+strings.Repeat("1", n)+`,"mcpServers":{}}`), 0o644)
	})()
	_, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false)
	if !errors.Is(err, configurator.ErrUnusableConfig) || !configurator.ConfigChanged(err) || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want a refusal naming %s", err, path)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), `"n":11`) || strings.Contains(string(got), "cartographer") {
		t.Fatalf("file must stay as the client wrote it: %s", got)
	}
}

// A file the client creates between our failed read and our write is kept.
func TestApply_KeepsAFileCreatedBetweenReadAndWrite(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fired := 0
	defer configurator.SetAfterMergeRead(func() {
		fired++
		if fired == 1 {
			_ = os.WriteFile(path, []byte(`{"clientState":"kept"}`), 0o644)
		}
	})()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), `"clientState"`) || !strings.Contains(string(got), "cartographer.example/mcp") {
		t.Fatalf("lost the client file or our entry: %s", got)
	}
}

// Remove keeps what the client saved between its read and its write, and
// refuses a file that keeps changing.
func TestRemove_KeepsAClientWriteBetweenReadAndRename(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	cfg := &configurator.ServerConfig{Name: "cartographer", URL: "https://cartographer.example/mcp"}
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(path)
	fired := 0
	hook := func() {
		fired++
		if fired == 1 {
			edited := strings.Replace(string(cur), "{", `{"clientState":"kept",`, 1)
			_ = os.WriteFile(path, []byte(edited), 0o644)
		}
	}
	defer configurator.SetAfterRemoveRead(hook)()
	if _, err := configurator.Remove(cfg, configurator.ProviderAntigravity, baseDir, false); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "clientState") || strings.Contains(string(got), "cartographer.example") || !strings.Contains(string(got), "foreign") {
		t.Fatalf("bad result: %s", got)
	}
}

// A client truncating its file in place leaves it empty for a moment: a valid
// file that reads as empty on the retry is "changed", never "not valid JSON".
func TestApply_ATornReadOnTheRetryIsAChange(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	fired := 0
	defer configurator.SetAfterMergeRead(func() {
		fired++
		if fired == 1 {
			_ = os.WriteFile(path, nil, 0o644)
		}
	})()
	_, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false)
	if !configurator.ConfigChanged(err) || strings.Contains(err.Error(), "valid JSON") {
		t.Fatalf("err = %v, want the changed refusal", err)
	}
	if got, _ := os.ReadFile(path); len(got) != 0 {
		t.Fatalf("file must stay as the client left it: %s", got)
	}
}

// An empty file at the first read that holds content a moment later is merged
// from the content.
func TestApply_ATornFirstReadIsReread(t *testing.T) {
	r, baseDir, path := concurrentFixture(t)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fired := 0
	defer configurator.SetAfterMergeRead(func() {
		fired++
		if fired == 1 {
			_ = os.WriteFile(path, []byte(`{"clientState":"kept"}`), 0o644)
		}
	})()
	if _, err := configurator.Apply([]*configurator.EmitResult{r}, baseDir, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), `"clientState"`) || !strings.Contains(string(got), "cartographer.example/mcp") {
		t.Fatalf("lost the client file or our entry: %s", got)
	}
}
