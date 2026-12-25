package blocktext

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/safewrite"
)

// AC-client-respects-project-1, AC-client-respects-project-2
func TestBlockWrite_KeepsConcurrentSave(t *testing.T) {
	for _, saves := range []int{1, 2} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte("a = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		n := 0
		previous := AfterRead
		AfterRead = func() {
			if n < saves {
				n++
				if err := os.WriteFile(path, []byte("saved = "+strings.Repeat("1", n)+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Cleanup(func() { AfterRead = previous })

		err := Write(dir, path, "# b:begin", "# b:end", "x = 1")
		data, _ := os.ReadFile(path)
		if saves == 1 {
			if err != nil || !strings.Contains(string(data), "saved = 1") || strings.Count(string(data), "# b:begin") != 1 {
				t.Errorf("one save: err = %v, file = %q", err, data)
			}
		} else if !errors.Is(err, safewrite.ErrChangedUnderneath) || string(data) != "saved = 11\n" {
			t.Errorf("two saves: err = %v, file = %q", err, data)
		}
		AfterRead = previous
	}
}
