package kb

// Which entries of the conflict registry are used: an entry names files the
// server reads and writes, so only one that names a file of the KB is.

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// shortStateName matches the 8.3 names NTFS gives .git and .cartographer.
var shortStateName = regexp.MustCompile(`^(git|cartog)~[0-9]+$`)

// foldedSegment is a path segment as the most lenient filesystem compares it:
// no case, no invisible format runes (HFS+), no trailing dots, spaces or
// stream suffix (NTFS).
func foldedSegment(seg string) string {
	seg = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, seg)
	seg, _, _ = strings.Cut(seg, ":")
	return strings.TrimRight(seg, ". ")
}

// isKBFilePath reports whether p is the clean, slash-separated path of a file of
// the KB on this platform: relative, and not one of git's own. A `\` is part of
// a name, except where it separates paths.
func isKBFilePath(p string) bool {
	if p == "." || p != path.Clean(p) || strings.ContainsRune(p, 0) ||
		(filepath.Separator == '\\' && strings.ContainsRune(p, '\\')) || !filepath.IsLocal(filepath.FromSlash(p)) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		s := foldedSegment(seg)
		if s == ".git" || (shortStateName.MatchString(s) && strings.HasPrefix(s, "git")) {
			return false
		}
	}
	return true
}

// namesKBFile reports whether the entry is one RegisterConflict writes for a
// file of the KB: a path outside git's and the server's directories, the
// concept id and kind that path has, and commit ids that are hashes.
func (c Conflict) namesKBFile() bool {
	if !isKBFilePath(c.Path) || !isHexOrEmpty(c.LocalSHA) || !isHexOrEmpty(c.RemoteSHA) {
		return false
	}
	for _, seg := range strings.Split(c.Path, "/") {
		if s := foldedSegment(seg); s == cartographerSubdir || shortStateName.MatchString(s) {
			return false
		}
	}
	id, concept := GitPathToConceptID(c.Path)
	if !concept {
		id, concept = GitPathToExpandedConceptID(c.Path)
	}
	switch c.Kind {
	case "":
		return concept && c.ConceptID == id
	case ConflictKindReserved:
		return !concept && IsReservedPath(c.Path) && c.ConceptID == c.Path
	case ConflictKindArtifact:
		return !concept && !IsReservedPath(c.Path) && c.ConceptID == c.Path
	}
	return false
}

func isHexOrEmpty(s string) bool {
	return strings.Trim(s, "0123456789abcdef") == ""
}
