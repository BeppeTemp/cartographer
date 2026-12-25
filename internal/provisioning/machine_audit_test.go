package provisioning_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// projectOptionsLiteral matches a ProjectOptions composite literal and its
// fields (one nesting level of braces, as the callers write them).
var projectOptionsLiteral = regexp.MustCompile(`ProjectOptions\{((?:[^{}]|\{[^{}]*\})*)\}`)

// A ProjectOptions literal without Machine means "this side does not know the
// machine" (AC-secrets-run-21) and leaves every `env:`, `os:` and `bin:` requirement unmet. Client code must say what
// the machine is (provisioning.LocalMachine); only the server's view
// (internal/mcpserver) leaves it empty on purpose (AC-secrets-run-21).
func TestClientNeverBuildsProjectOptionsWithoutMachine(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/mcpserver/") {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range projectOptionsLiteral.FindAllSubmatch(data, -1) {
				if !strings.Contains(string(m[1]), "Machine:") {
					t.Errorf("%s builds a ProjectOptions literal without Machine: pass Machine: provisioning.LocalMachine()", rel)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
