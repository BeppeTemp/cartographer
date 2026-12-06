package contract

import (
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/okf"
)

// InheritKey is the top-level frontmatter key of a SKILL.md that marks the skill
// as inheritable (kb-inheritance): a projection of its KB to the readers of a
// descendant carries the marked skills only. A KB that is read whole gives every
// skill, marked or not.
const InheritKey = "inherit"

// InheritFromFrontmatter reads `inherit`: true only for the boolean true. An
// absent key, another value, or a nested one is not marked: an unreadable KB
// discloses what it marks, so the mark is never guessed.
func InheritFromFrontmatter(fm *okf.Frontmatter) bool {
	v, ok := fm.Get(InheritKey)
	if !ok {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true")
	}
	return false
}

// InheritOf reads the mark of an artifact from its source files, as RequiresOf
// reads `requires`: nothing travels on the wire. Only a skill can be marked.
func InheritOf(a Artifact, bundleFS fs.FS, kbRoots map[string]string) (bool, error) {
	if a.Kind != "skill" {
		return false, nil
	}
	files := a.Files
	if len(files) == 0 {
		var err error
		files, err = ReadArtifactFiles(a, bundleFS, kbRoots)
		if err != nil {
			return false, err
		}
	}
	for _, f := range files {
		if path.Clean(filepath.ToSlash(f.Path)) != "SKILL.md" {
			continue
		}
		return skillContentMarkedInherit(f.Content), nil
	}
	return false, nil
}

func skillContentMarkedInherit(content []byte) bool {
	fmRaw, _, hasFM := okf.SplitFrontmatter(string(content))
	if !hasFM {
		return false
	}
	fm, err := okf.ParseFrontmatter(fmRaw)
	if err != nil {
		return false
	}
	return InheritFromFrontmatter(fm)
}

// skillMarkedInherit reads the mark of the SKILL.md at file (a capped read).
func skillMarkedInherit(file string) bool {
	data, size, err := ReadFileCapped(file)
	if err != nil || size != 0 {
		return false
	}
	return skillContentMarkedInherit(data)
}

// RevisionWith is the revision of a manifest together with the artifacts of the
// projections its KB receives: the manifest's own when there are none, so a KB
// without a projected ancestor keeps its revision. sync_pull and sync_check
// both call it, so a change of a projected skill moves both alike.
func RevisionWith(m Manifest, projected []Artifact) string {
	if len(projected) == 0 {
		return m.Revision
	}
	all := append(append([]Artifact(nil), m.Artifacts...), projected...)
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Name < b.Name
	})
	return ComputeRevision(all)
}

// DirectiveDrop is one directive line removed from a KB's instructions because
// a KB that depends on it declares the same key with another value: Source is
// the KB that yields ("kb:<name>"), By the one that wins.
type DirectiveDrop struct {
	Key, Source, By string
}
