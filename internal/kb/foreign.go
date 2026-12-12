package kb

import (
	"os"
	"path"
	"strings"
)

// codeManifests are the exact file names that make a root a code repository.
// A table, extended by a one-line change; a Makefile, Dockerfile or CI config
// is not here on purpose: a KB repository legitimately has them.
var codeManifests = []string{
	"go.mod", "package.json", "Cargo.toml", "pyproject.toml", "setup.py",
	"pom.xml", "build.gradle", "build.gradle.kts", "composer.json", "Gemfile",
	"mix.exs", "Package.swift", "CMakeLists.txt", "deno.json",
}

// ForeignVerdict is the judgement of CheckForeignTree.
type ForeignVerdict struct {
	// Foreign: the root holds a code manifest and neither instructions.md nor
	// settings.yaml (the two files only a KB owns; kb.Init writes them).
	Foreign bool
	// ScaffoldOnly: data/ holds no concept page. Computed only when Foreign.
	ScaffoldOnly bool
	// Manifests are the manifest file names found (names only, never a path).
	Manifests []string
}

// CheckForeignTree judges whether root is a code repository that happens to
// carry a KB-shaped data/ folder. It is read-only: os.Lstat and os.ReadDir
// only, no git, no write, no symlink followed. It is an accident guard, not a
// security boundary: any root settings.yaml or instructions.md, even empty,
// makes a tree non-foreign. The caller must run it BEFORE Open, which writes
// into .git/info/exclude of whatever it opens.
func CheckForeignTree(root string) ForeignVerdict {
	var v ForeignVerdict
	for _, own := range []string{"instructions.md", "settings.yaml"} {
		if _, err := os.Lstat(root + string(os.PathSeparator) + own); err == nil {
			return v
		}
	}
	for _, m := range codeManifests {
		if _, err := os.Lstat(root + string(os.PathSeparator) + m); err == nil {
			v.Manifests = append(v.Manifests, m)
		}
	}
	if len(v.Manifests) == 0 {
		return v
	}
	v.Foreign = true
	v.ScaffoldOnly = !hasPage(root+string(os.PathSeparator)+"data", "")
	return v
}

// hasPage walks dir (rel is its path under data/, slash-separated) and reports
// whether a concept page lies there. A read error other than a missing folder counts as "has pages": a KB
// is never skipped on an error.
func hasPage(dir, rel string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return !os.IsNotExist(err) // no data/ at all is a skeleton; any other error is not
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		child := path.Join(rel, name)
		if e.IsDir() { // DirEntry.IsDir is false for a symlink: not followed
			if hasPage(dir+string(os.PathSeparator)+name, child) {
				return true
			}
			continue
		}
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		if !IsReservedFile(name) {
			return true
		}
		if name == "index.md" {
			if _, ok := GitPathToExpandedConceptID("data/" + child); ok {
				return true
			}
		}
	}
	return false
}

// ForeignMount is what a server keeps on a mounted KB that CheckForeignTree
// judged foreign (a code repository with real pages, or one the operator
// allowed): kb_status reports it. Manifest names only, never a path.
type ForeignMount struct {
	Manifests    []string
	ScaffoldOnly bool
	Allowed      bool // kbs[].allow_foreign is set for this KB
}

// SetForeignTree records the verdict of a foreign mount; the server calls it
// once, when it mounts the KB.
func (k *KB) SetForeignTree(v ForeignVerdict, allowed bool) {
	if !v.Foreign {
		k.foreignTree.Store(nil)
		return
	}
	k.foreignTree.Store(&ForeignMount{Manifests: append([]string(nil), v.Manifests...), ScaffoldOnly: v.ScaffoldOnly, Allowed: allowed})
}

// ForeignTree returns the recorded verdict; ok is false for an ordinary KB.
func (k *KB) ForeignTree() (ForeignMount, bool) {
	m := k.foreignTree.Load()
	if m == nil {
		return ForeignMount{}, false
	}
	return *m, true
}
