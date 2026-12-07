package kb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RealignContract rewrites required_fields; a commented list keeps every item.
func TestRealignContractKeepsACommentedRequiredFields(t *testing.T) {
	t.Parallel()
	k := newTestKB(t)
	if err := k.CreateMap("m", "M", "map", nil); err != nil {
		t.Fatal(err)
	}
	desc := filepath.Join(k.DataRoot(), "m", "_map.md")
	raw, err := os.ReadFile(desc)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), "---\n", "---\nrequired_fields:\n  - owner\n  # why\n  - status\n", 1)
	if err := os.WriteFile(desc, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := k.RealignContract("m")
	if err != nil || !changed {
		t.Fatalf("RealignContract = %v, %v", changed, err)
	}
	out, _ := os.ReadFile(desc)
	if !strings.Contains(string(out), "required_fields.*: [owner, status]") {
		t.Fatalf("items lost:\n%s", out)
	}
}
