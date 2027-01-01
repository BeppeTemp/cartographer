package skillbundle

import (
	"os"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

// TestMain: see gitxtest.QuietGit. The package's tests do not run git; the
// repo guard (internal/repodocs TestGitTestPackagesQuietGit) reads the test
// file's import of internal/kb as touching it, and names this fix.
func TestMain(m *testing.M) {
	gitxtest.QuietGit()
	os.Exit(m.Run())
}
