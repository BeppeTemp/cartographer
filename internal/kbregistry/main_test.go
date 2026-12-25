package kbregistry

import (
	"os"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/gitx/gitxtest"
)

func TestMain(m *testing.M) {
	gitxtest.QuietGit()
	os.Exit(m.Run())
}
