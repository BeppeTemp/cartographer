package kb

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Names answers whether a page or folder path is written as the directories
// list it. It compares listed names byte by byte and never opens the path, so
// the answer does not depend on a file system that ignores case or Unicode
// normalization (#2936). It reads each directory once.
type Names struct {
	kb   *KB
	dirs map[string][]os.DirEntry
}

// Names returns a lookup for one request.
func (kb *KB) Names() *Names { return &Names{kb: kb, dirs: map[string][]os.DirEntry{}} }

// Listed reports whether rel, a slash path without or with its ".md", is
// written as listed. When it is not, variant is the listed path that differs
// from it only in case, or "".
func (n *Names) Listed(rel string) (exact bool, variant string) {
	segs := strings.Split(path.Clean(rel), "/")
	// services/ lives at the KB root; any other spelling is a folder of the
	// data root first.
	if segs[0] == ServicesNamespace {
		return n.under(n.kb.Root, segs)
	}
	exact, variant = n.under(n.kb.DataRoot(), segs)
	if !exact && variant == "" && strings.EqualFold(segs[0], ServicesNamespace) {
		return n.under(n.kb.Root, segs)
	}
	return exact, variant
}

func (n *Names) under(dir string, segs []string) (bool, string) {
	found := make([]string, len(segs))
	for i, seg := range segs {
		entries, ok := n.dirs[dir]
		if !ok {
			var err error
			entries, err = os.ReadDir(dir)
			// A directory that can be entered but not listed says nothing
			// about the name: it is taken as written.
			if err != nil && errors.Is(err, fs.ErrPermission) {
				return true, ""
			}
			n.dirs[dir] = entries
		}
		last := i == len(segs)-1
		match, onDisk := "", ""
		for _, e := range entries {
			name, spelled := e.Name(), e.Name()
			if page, isPage := strings.CutSuffix(name, ".md"); last && isPage && !e.IsDir() && name != seg {
				// "agents" is a legal id beside AGENTS.md (okf.ReservedIDFile).
				if seg == "agents" && name == "AGENTS.md" {
					continue
				}
				spelled = page
			}
			if spelled == seg {
				match, onDisk = spelled, name
				break
			}
			if match == "" && strings.EqualFold(spelled, seg) {
				match, onDisk = spelled, name
			}
		}
		if match == "" {
			return false, ""
		}
		found[i] = match
		dir = filepath.Join(dir, onDisk)
	}
	if got := strings.Join(found, "/"); got != strings.Join(segs, "/") {
		return false, got
	}
	return true, ""
}
