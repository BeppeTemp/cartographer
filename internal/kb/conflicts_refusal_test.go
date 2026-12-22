package kb

import (
	"errors"
	"slices"
	"testing"
)

func TestEditsInTheWay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, out string
		want      []string
		refused   bool
	}{
		{"both forms", "exit status 2: error: Your local changes to the following files would be overwritten by merge:\n" +
			"\t lead é.md\n\ttrail \"q\".md \r\nPlease commit your changes or stash them before you merge.\n" +
			"error: The following untracked working tree files would be overwritten by merge:\n\tx\nAborting\n",
			[]string{" lead é.md", `trail "q".md `, "x"}, true},
		{"folder", "error: Updating the following directories would lose untracked files in them:\n\tx.md\n\nAborting\n",
			[]string{"x.md"}, true},
		{"no readable name", "error: Your local changes to the following files would be overwritten by merge:\n  a.md\n", nil, true},
		{"another failure", "fatal: Unable to create index.lock\n\ta.md\n", nil, false},
	} {
		files, refused := editsInTheWay(errors.New(tc.out))
		if refused != tc.refused || !slices.Equal(files, tc.want) {
			t.Errorf("%s: got %q, %v", tc.name, files, refused)
		}
	}
}
