package provisioning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// An unchanged OpenCode plugin file is left untouched by a second sync (#2587),
// and a changed one is still written.
func TestRegisterOpenCodePlugin_UnchangedFileKeepsMtime(t *testing.T) {
	dest := t.TempDir()
	hookPath := filepath.Join(dest, "hook.json")
	if err := os.WriteFile(hookPath, []byte(`{"event":"PostToolUse","command":"./h.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()

	rel, _, ok, err := registerOpenCodePlugin(base, "probe-hook", dest, contract.ScopeGlobal)
	if err != nil || !ok {
		t.Fatalf("first register: ok=%v err=%v", ok, err)
	}
	full := filepath.Join(base, filepath.FromSlash(rel))
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(full, past, past); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := registerOpenCodePlugin(base, "probe-hook", dest, contract.ScopeGlobal); err != nil {
		t.Fatalf("second register: %v", err)
	}
	st, err := os.Stat(full)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(past) {
		t.Errorf("unchanged plugin rewritten: mtime moved from %v to %v", past, st.ModTime())
	}

	if err := os.WriteFile(hookPath, []byte(`{"event":"PostToolUse","command":"./other.sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := registerOpenCodePlugin(base, "probe-hook", dest, contract.ScopeGlobal); err != nil {
		t.Fatalf("third register: %v", err)
	}
	data, _ := os.ReadFile(full)
	if !strings.Contains(string(data), "other.sh") {
		t.Errorf("changed command not written to the plugin:\n%s", data)
	}
}
