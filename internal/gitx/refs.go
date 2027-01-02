package gitx

import (
	"fmt"
	"strconv"
	"strings"
)

// RefTips maps each ref "git for-each-ref patterns..." lists to its object.
func RefTips(dir string, patterns ...string) (map[string]string, error) {
	out, err := gitOutput(dir, nil, append([]string{"for-each-ref", "--format=%(objectname) %(refname)"}, patterns...)...)
	if err != nil {
		return nil, err
	}
	tips := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if sha, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.HasPrefix(name, "refs/") {
			tips[name] = sha
		}
	}
	return tips, nil
}

// UpdateRef is "git update-ref args...": a ref and a revision, or "-d" and a ref.
func UpdateRef(dir string, args ...string) error {
	_, err := gitOutput(dir, nil, append([]string{"update-ref"}, args...)...)
	return err
}

// CountCommits is "git rev-list --count revs...".
func CountCommits(dir string, revs ...string) (int, error) {
	out, err := gitOutput(dir, nil, append([]string{"rev-list", "--count"}, revs...)...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// ResetKeep is "git reset --keep rev": uncommitted edits stay, or git refuses.
func ResetKeep(dir, rev string, env ...string) error {
	_, err := gitOutput(dir, env, "reset", "--keep", rev, "--")
	return err
}

// gitOutput is runGitEnv with git's words in the error.
func gitOutput(dir string, env []string, args ...string) (string, error) {
	out, err := runGitEnv(dir, env, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(out))
	}
	return out, nil
}
