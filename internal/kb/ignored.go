package kb

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/gitx"
)

// ErrIgnoredPath reports a write to a path git leaves out of every commit.
var ErrIgnoredPath = errors.New("ignored_path")

// CheckCommittable refuses, with ErrIgnoredPath, a write to any of the files
// (paths under Root) that no commit would hold. Call it before the first file
// or directory is created: the restore of a failed write keeps ignored files
// (D1549). The global ignore file (core.excludesFile) stays in force on
// purpose: without it "git add -A" would commit, and push, a .env or a key.
// A git that cannot answer refuses the write; no git at all does not, because
// the commit that follows already says so.
func (kb *KB) CheckCommittable(abs ...string) error {
	rels := make([]string, 0, len(abs))
	for _, a := range abs {
		rel, err := filepath.Rel(kb.Root, a)
		if err != nil {
			return errors.New("cannot place a file in the KB to check it against the ignore rules; nothing was written")
		}
		rels = append(rels, filepath.ToSlash(rel))
	}
	ignored, err := gitx.Uncommittable(kb.Root, rels)
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		// git's output can carry server paths: it stays in the log.
		fmt.Fprintf(os.Stderr, "cartographer: cannot check the ignore rules of the KB: %v\n", err)
		return errors.New("cannot check the git ignore rules (details in the server log); nothing was written")
	}
	if len(ignored) == 0 {
		return nil
	}
	first := ignored[0]
	more := ""
	if n := len(ignored) - 1; n > 0 {
		more = fmt.Sprintf(" (and %d more)", n)
	}
	return fmt.Errorf("%w: %s%s would not be saved, because the rule %q in %s leaves it out of every commit: use another name, or have the rule changed; nothing was written",
		ErrIgnoredPath, first.Path, more, first.Pattern, ignoreRuleSource(first))
}

// ignoreRuleSource names the file of a rule without a path of the server: git
// names a file of the repository relative to it, any other one absolutely.
func ignoreRuleSource(p gitx.IgnoredPath) string {
	source := filepath.ToSlash(p.Source)
	switch {
	case !filepath.IsAbs(p.Source) && path.Base(source) == ".gitignore":
		return fmt.Sprintf("%s, line %s", source, p.Line)
	case strings.HasSuffix(source, "info/exclude"):
		return fmt.Sprintf("the repository's info/exclude, line %s", p.Line)
	}
	fmt.Fprintf(os.Stderr, "cartographer: ignore rule %q is in %s, line %s\n", p.Pattern, p.Source, p.Line)
	return "the git ignore file of the server's user (core.excludesFile)"
}
