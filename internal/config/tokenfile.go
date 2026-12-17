package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/hooks"
)

// TokenFileMaxBytes is the size cap of a token file (the content, before the
// surrounding whitespace is trimmed).
const TokenFileMaxBytes = 4096

// TokenFileSuffix ends the base name of a token file placed in the credentials
// directory: CredentialFile looks up "<kb>.<kind>" and "default.<kind>" there,
// and a token file named like one would be read as a git credential.
const TokenFileSuffix = ".auth-token"

// Classes of a token file that cannot be used, beside the hooks.File* ones
// (unreadable, not_regular, too_long).
const (
	TokenFileEmpty     = "empty"
	TokenFileBadFormat = "bad_format"
)

// TokenFileState holds the last good value of every token_file path, owned by
// the caller: the first resolution (strict, at start) seeds it, a keep-mode
// resolution reads and refreshes it. It is keyed by path, so a path that left
// the configuration drops its value at the next resolution.
type TokenFileState struct {
	last    map[string]string
	results []TokenFileResult
}

// NewTokenFileState is an empty state.
func NewTokenFileState() *TokenFileState { return &TokenFileState{last: map[string]string{}} }

// Results are the per-entry outcomes of the last successful resolution, for a
// reloader's log and health; Paths are the token_file paths it knew, sorted.
func (s *TokenFileState) Results() []TokenFileResult {
	return append([]TokenFileResult(nil), s.results...)
}

// Paths lists the paths with a recorded value, sorted: at start every
// token_file of the configuration, then those of the last resolved one.
func (s *TokenFileState) Paths() []string {
	out := make([]string, 0, len(s.last))
	for p := range s.last {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// TokenFileResult is what resolving one token_file entry came to.
type TokenFileResult struct {
	Index int
	ID    string
	// Kept is true when the file failed and the previous value stayed in force.
	Kept bool
	// Class names the failure of a kept entry; empty for a fresh one.
	Class string
}

// TokenFilePaths lists the token_file paths of the entries, in order, without
// repeats.
func TokenFilePaths(specs []TokenSpec) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range specs {
		if s.TokenFile != "" && !seen[s.TokenFile] {
			seen[s.TokenFile] = true
			out = append(out, s.TokenFile)
		}
	}
	return out
}

// ReadTokenFile reads one token file: bounded and regular (hooks.ReadBoundedFile),
// UTF-8, surrounding whitespace trimmed, then non-empty with no inner
// whitespace or control character. The error is a class (see TokenFileEmpty,
// TokenFileBadFormat and the hooks.File* ones), never the content: no value or
// file content may enter an error here, a log line or a health body.
func ReadTokenFile(path string) (string, string) {
	b, err := hooks.ReadBoundedFile(path, TokenFileMaxBytes)
	if err != nil {
		var fe *hooks.FileError
		if errors.As(err, &fe) {
			return "", fe.Class
		}
		return "", hooks.FileUnreadable
	}
	if !utf8.Valid(b) {
		return "", TokenFileBadFormat
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", TokenFileEmpty
	}
	for _, r := range v {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", TokenFileBadFormat
		}
	}
	return v, ""
}

// TokenFileRule says in one line what a token file class breaks: the rule, never
// the content. An unknown class comes back as is.
func TokenFileRule(class string) string {
	switch class {
	case hooks.FileUnreadable:
		return "the file cannot be opened or read"
	case hooks.FileNotRegular:
		return "the path must be a regular file (or a link to one)"
	case hooks.FileTooLong:
		return fmt.Sprintf("the file must be at most %d bytes", TokenFileMaxBytes)
	case TokenFileEmpty:
		return "the file must hold a token, not only whitespace"
	case TokenFileBadFormat:
		return "the content must be valid UTF-8 with no whitespace or control character inside the token"
	}
	return class
}

func tokenFileWhere(i int, id string) string {
	if id != "" {
		return fmt.Sprintf("auth.tokens[%d] (id %q)", i, id)
	}
	return fmt.Sprintf("auth.tokens[%d]", i)
}

// ValidateTokenFileNames refuses a token_file inside credDir whose base name
// does not end in TokenFileSuffix (see there). A file outside the directory has
// no naming rule; credDir "" has no directory to be inside of.
func ValidateTokenFileNames(specs []TokenSpec, credDir string) error {
	if credDir == "" {
		return nil
	}
	dir := realOrClean(credDir)
	for i, s := range specs {
		if s.TokenFile == "" {
			continue
		}
		rel, err := filepath.Rel(dir, realOrClean(s.TokenFile))
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if !strings.HasSuffix(filepath.Base(s.TokenFile), TokenFileSuffix) {
			return fmt.Errorf("%s: token_file inside the credentials directory must have a base name ending %q (a file named like a git credential would be read as one)", tokenFileWhere(i, s.ID), TokenFileSuffix)
		}
	}
	return nil
}

// realOrClean resolves the symlinks of the directory part of a path when it
// exists (the file itself may be missing or a link the rotation swaps), else
// cleans it.
func realOrClean(p string) string {
	p = filepath.Clean(p)
	dir, base := filepath.Split(p)
	if real, err := filepath.EvalSymlinks(filepath.Clean(dir)); err == nil {
		return filepath.Join(real, base)
	}
	return p
}

// ResolveTokenFiles returns specs with Token filled from each entry's
// token_file; the input is not modified.
//
// strict (start): the first file that cannot be used is an error naming the
// entry and the class, and every value read is recorded in state.
//
// keep (a reload): a file that cannot be used keeps the value last recorded
// for its path, the entry reported Kept with the class; one with no previous
// value (a path new in this configuration) is an error, which refuses the
// reload like any invalid new entry. A fresh value refreshes state, and a path
// no longer in specs leaves it. Authentication is never relaxed by a bad file:
// the entry keeps its token.
//
// No value or content ever enters an error: only the entry (index or id), the
// configured path, the class and the rule it breaks.
func ResolveTokenFiles(specs []TokenSpec, state *TokenFileState, strict bool) ([]TokenSpec, []TokenFileResult, error) {
	out, results, commit, err := ResolveTokenFilesCandidate(specs, state, strict)
	if err != nil {
		return nil, nil, err
	}
	commit()
	return out, results, nil
}

// ResolveTokenFilesCandidate is ResolveTokenFiles that leaves state untouched:
// the returned commit records the values read, the paths and the results. The
// caller calls it only once the resolved set has passed every other check (a
// refused reload must leave the state as it was).
func ResolveTokenFilesCandidate(specs []TokenSpec, state *TokenFileState, strict bool) ([]TokenSpec, []TokenFileResult, func(), error) {
	if state == nil {
		state = NewTokenFileState()
	}
	out := make([]TokenSpec, len(specs))
	copy(out, specs)
	var results []TokenFileResult
	live := map[string]bool{}
	fresh := map[string]string{}
	for i, s := range out {
		if s.TokenFile == "" {
			continue
		}
		live[s.TokenFile] = true
		v, class := ReadTokenFile(s.TokenFile)
		if class == "" {
			out[i].Token = v
			fresh[s.TokenFile] = v
			results = append(results, TokenFileResult{Index: i, ID: s.ID})
			continue
		}
		prev, ok := state.last[s.TokenFile]
		if strict || !ok {
			return nil, nil, nil, fmt.Errorf("%s: token_file %s: %s (%s)", tokenFileWhere(i, s.ID), s.TokenFile, class, TokenFileRule(class))
		}
		out[i].Token = prev
		results = append(results, TokenFileResult{Index: i, ID: s.ID, Kept: true, Class: class})
	}
	commit := func() {
		for p, v := range fresh {
			state.last[p] = v
		}
		for p := range state.last {
			if !live[p] {
				delete(state.last, p)
			}
		}
		state.results = results
	}
	return out, results, commit, nil
}
