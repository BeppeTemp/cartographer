// Package sops decrypts the sops-encrypted KB secrets a skill runs with: it
// resolves the references a concept declares and turns them into the skill's
// environment. It
// shells out to the sops binary: no key material is ever handled in process.
//
// Every sops invocation runs in a hermetic environment (D260): the child gets
// only a short allowlist of the server's variables, a fresh empty HOME and
// XDG_CONFIG_HOME, and the per-KB SOPS_AGE_KEY_FILE the caller passes. sops
// tries every identity it can find, so an ambient SOPS_AGE_KEY, a default
// keys.txt, an SSH key under ~/.ssh or cloud KMS credentials would otherwise
// decrypt any KB whatever its configured key file says.
package sops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/BeppeTemp/cartographer/internal/gitx"
	"github.com/BeppeTemp/cartographer/internal/procattr"
)

// SecretFile represents a decrypted SOPS file. Values are keyed by RFC 6901
// JSON Pointers (flat mappings retain their legacy top-level keys).
type SecretFile struct {
	Path   string
	Values map[string]string
}

// ErrDecrypt marks a failed decryption: the key is missing, invalid, or not a
// recipient of the file. A caller maps it to its own words (which KB).
var ErrDecrypt = errors.New("sops decrypt failed")

// MinVersion is the oldest sops whose command line this package drives: `sops
// decrypt` and `sops encrypt` read stdin from 3.10.0 and `sops set
// --value-stdin` exists from 3.11.0 (their release notes), so the newest of the
// two is the floor. An older sops answers with its usage text, which is no key
// problem.
const MinVersion = "3.11.0"

// ErrUsage marks a sops that rejected the command line Cartographer gave it
// (typically `Error: no file specified` from a sops older than MinVersion): the
// binary is at fault, not the age key.
var ErrUsage = errors.New("sops rejected its arguments")

// usageMarkers are what a sops that does not know a flag or the stdin form
// prints on stderr.
var usageMarkers = []string{"no file specified", "Incorrect Usage", "flag provided but not defined", "unknown flag"}

func isUsageError(stderr string) bool {
	for _, m := range usageMarkers {
		if strings.Contains(stderr, m) {
			return true
		}
	}
	return false
}

// newUsageError is the answer when sops rejects the arguments Cartographer
// passes: the cause and the floor, never sops's own text (kept in the detail).
//
// stderr is the detail kept for the log: Decrypt passes its stderr, Set passes
// "" because the combined output of `sops set` may hold decrypted material.
func newUsageError(err error, stderr, relativePath string) *Error {
	detail := err
	if stderr != "" {
		detail = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr))
	}
	return newError(ErrUsage, detail, "the sops binary failed on %s: it does not accept the arguments Cartographer passes (sops %s or later is required)", relativePath, MinVersion)
}

// ErrUnknownName marks a name asked of ResolveNamed that no reference
// declares. It carries no text of the call: the tool words the answer from the
// names the concept declares (a secret error never repeats what the caller typed).
var ErrUnknownName = errors.New("unknown name")

// Error is an error whose text is safe to hand to a remote caller: it names the
// step and the KB-relative path, never a server path nor sops diagnostics. The
// detail (the wrapped error, sops stderr) is for the server log; read it with
// Detail.
type Error struct {
	msg    string
	kind   error
	detail error
}

func (e *Error) Error() string   { return e.msg }
func (e *Error) Unwrap() error   { return e.detail }
func (e *Error) Is(t error) bool { return e.kind != nil && t == e.kind }

func newError(kind error, detail error, format string, a ...any) *Error {
	return &Error{msg: fmt.Sprintf(format, a...), kind: kind, detail: detail}
}

// Detail returns the full text of err for the server log: for an *Error the
// public text followed by the private detail.
func Detail(err error) string {
	var e *Error
	if errors.As(err, &e) && e.detail != nil {
		return e.msg + ": " + e.detail.Error()
	}
	return err.Error()
}

func Available() bool { _, err := exec.LookPath("sops"); return err == nil }

// inputTypeFor returns the sops store used for relativePath, "yaml" or "json",
// and refuses every other extension. sops chooses its store from the extension
// (exact, case-sensitive: .env and .ini are dotenv and ini, anything else is
// binary) and this package checks the sops block as YAML, so a file read by
// another store could carry master keys the check never saw (a dotenv polyglot
// that is also valid YAML).
func inputTypeFor(relativePath string) (string, error) {
	switch filepath.Ext(relativePath) {
	case ".yaml", ".yml":
		return "yaml", nil
	case ".json":
		return "json", nil
	}
	return "", newError(nil, nil, "%s: only .yaml, .yml and .json secret files are supported", relativePath)
}

// readCapped reads a secret file, refusing one larger than
// maxDeclaredFileSize.
func readCapped(path, relativePath string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, newError(nil, err, "cannot read %s", relativePath)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDeclaredFileSize+1))
	if err != nil {
		return nil, newError(nil, err, "cannot read %s", relativePath)
	}
	if len(raw) > maxDeclaredFileSize {
		return nil, newError(nil, nil, "%s is too large to be a secret file", relativePath)
	}
	return raw, nil
}

// readAgeOnly reads relativePath once and refuses a file that names a master key
// other than age. It returns the bytes it checked and the sops input type: sops
// must be given those bytes, not the path, or a concurrent change of the file
// would be decrypted unchecked.
func readAgeOnly(kbRoot, relativePath string) (raw []byte, inputType string, err error) {
	if inputType, err = inputTypeFor(relativePath); err != nil {
		return nil, "", err
	}
	if raw, err = readCapped(filepath.Join(kbRoot, relativePath), relativePath); err != nil {
		return nil, "", err
	}
	root, err := yamlDocument(raw)
	if err != nil {
		return nil, "", newError(nil, err, "%s is not a SOPS file Cartographer can check", relativePath)
	}
	if err := requireAgeOnlyFile(root, relativePath); err != nil {
		return nil, "", err
	}
	return raw, inputType, nil
}

// isDecryptFailure reports whether sops output says the key does not open the
// file. The output is only classified, never surfaced.
func isDecryptFailure(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "data key") || strings.Contains(low, "no identity matched")
}

// Decrypt decrypts relativePath from kbRoot. SOPS always runs from kbRoot so
// repository-relative creation rules have deterministic semantics. The bytes
// that were checked for age-only master keys are the ones sops decrypts: they
// travel on stdin, the path only names the file to sops.
func Decrypt(kbRoot, relativePath string, env ...string) (*SecretFile, error) {
	if !Available() {
		return nil, fmt.Errorf("sops binary not found in PATH")
	}
	if err := validatePath(kbRoot, relativePath, false); err != nil {
		return nil, err
	}
	raw, inputType, err := readAgeOnly(kbRoot, relativePath)
	if err != nil {
		return nil, err
	}
	childEnv, cleanup, err := hermeticEnv(env)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	cmd := procattr.Hide(exec.Command("sops", "decrypt", "--input-type", inputType, "--output-type", "yaml", "--filename-override", filepath.ToSlash(relativePath)))
	cmd.Dir = kbRoot
	cmd.Env = childEnv
	cmd.Stdin = bytes.NewReader(raw)
	// Only stdout is the document: a warning sops prints on stderr during a
	// successful decrypt must never enter the YAML parse.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if isUsageError(stderr.String()) {
			return nil, newUsageError(err, stderr.String(), relativePath)
		}
		return nil, newError(ErrDecrypt, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String())), "could not decrypt %s", relativePath)
	}
	values, err := parseYAMLFlat(stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("parse decrypted %s: %w", relativePath, err)
	}
	return &SecretFile{Path: relativePath, Values: values}, nil
}

// hermeticEnvAllowlist names the only server variables a sops child inherits,
// and only when they are set: what a process needs to find binaries, write
// temporary files and pick a locale — nothing that can carry an identity.
// Allowlist, not denylist: a denylist would miss the next identity source
// sops learns to read.
var hermeticEnvAllowlist = []string{"PATH", "TMPDIR", "TMP", "TEMP", "SYSTEMROOT", "LANG", "LC_ALL"}

// hermeticEnv builds the environment of a sops child from scratch (D260): the
// allowlisted variables present in the parent, HOME and XDG_CONFIG_HOME (and on
// Windows USERPROFILE and APPDATA) pointing at a fresh empty directory so no
// default keys.txt or SSH key is found, then the caller's entries, which win.
// cleanup removes the directory; it must run after the child has exited.
func hermeticEnv(extra []string) (env []string, cleanup func(), err error) {
	home, err := os.MkdirTemp("", "cartographer-sops-home-")
	if err != nil {
		// No fallback to the real home: that would reopen every ambient key.
		if problem := gitx.TempDirProblem(); problem != nil {
			// The caller is told what to fix, never where (D1278): the
			// folder and the OS error go to the log only.
			return nil, nil, newError(nil, err, "sops: cannot create an isolated home: %s", problem)
		}
		return nil, nil, newError(nil, err, "sops: cannot create an isolated home")
	}
	for _, name := range hermeticEnvAllowlist {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+home)
	// Defence in depth: no cloud instance-metadata endpoint is reachable, so a
	// node identity cannot stand in for the age key (the sops block is checked
	// first, requireAgeOnlyFile).
	env = append(env, "AWS_EC2_METADATA_DISABLED=true", "GCE_METADATA_HOST=invalid.invalid", "AZURE_POD_IDENTITY_AUTHORITY_HOST=http://invalid.invalid")
	if runtime.GOOS == "windows" {
		env = append(env, "USERPROFILE="+home, "APPDATA="+home)
	}
	// os/exec keeps the last value of a duplicated key, so the caller's
	// entries (SOPS_AGE_KEY_FILE) override the allowlist.
	env = append(env, extra...)
	return env, func() { os.RemoveAll(home) }, nil
}

func AgeKeyEnv(path string) []string {
	if path == "" {
		return nil
	}
	return []string{"SOPS_AGE_KEY_FILE=" + path}
}

type SecretRef struct {
	Name     string
	SOPSFile string
	SOPSKey  string
}

func ResolveRefs(kbRoot string, refs []SecretRef, env ...string) (map[string]string, error) {
	return ResolveNamed(kbRoot, refs, nil, env...)
}

// ResolveNamed resolves refs; a non-empty only restricts resolution to the refs
// of those names, so a broken reference nobody asked for is never touched. A
// name that is not declared is an error.
func ResolveNamed(kbRoot string, refs []SecretRef, only []string, env ...string) (map[string]string, error) {
	cache := map[string]*SecretFile{}
	result := make(map[string]string)
	names := map[string]bool{}
	if len(only) > 0 {
		declared := map[string]SecretRef{}
		for _, ref := range refs {
			declared[ref.Name] = ref
		}
		picked := make([]SecretRef, 0, len(only))
		asked := map[string]bool{}
		for _, n := range only {
			ref, ok := declared[n]
			if !ok {
				return nil, ErrUnknownName
			}
			if asked[n] { // a name asked twice is resolved once
				continue
			}
			asked[n] = true
			picked = append(picked, ref)
		}
		refs = picked
	}
	for _, ref := range refs {
		if ref.Name == "" || names[ref.Name] {
			return nil, fmt.Errorf("duplicate or empty secret ref name %q", ref.Name)
		}
		names[ref.Name] = true
		if err := validatePath(kbRoot, ref.SOPSFile, false); err != nil {
			return nil, fmt.Errorf("reference %s: %w", ref.Name, err)
		}
		sf := cache[ref.SOPSFile]
		if sf == nil {
			var err error
			sf, err = Decrypt(kbRoot, ref.SOPSFile, env...)
			if err != nil {
				return nil, fmt.Errorf("reference %s: %w", ref.Name, err)
			}
			cache[ref.SOPSFile] = sf
		}
		val, ok := sf.Values[ref.SOPSKey]
		// Flat legacy YAML keeps top-level keys unprefixed for compatibility,
		// while secret_refs always use JSON Pointer syntax.
		if !ok && strings.HasPrefix(ref.SOPSKey, "/") && !strings.Contains(strings.TrimPrefix(ref.SOPSKey, "/"), "/") {
			val, ok = sf.Values[strings.TrimPrefix(ref.SOPSKey, "/")]
		}
		if !ok {
			keys := make([]string, 0, len(sf.Values))
			for k := range sf.Values {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if len(keys) > 10 {
				keys = keys[:10]
			}
			return nil, fmt.Errorf("key %q not found in %s (available: %s)", ref.SOPSKey, ref.SOPSFile, strings.Join(keys, ", "))
		}
		result[ref.Name] = val
	}
	return result, nil
}

// Set changes one pointer on a pre-existing encrypted file without ever
// exposing value in argv or the result. It returns only the selected path/key.
func Set(kbRoot, relativePath, pointer, value string, env ...string) error {
	if !Available() {
		return fmt.Errorf("sops binary not found in PATH")
	}
	if err := validatePath(kbRoot, relativePath, false); err != nil {
		return err
	}
	if !strings.HasPrefix(pointer, "/") {
		return fmt.Errorf("key must be a JSON Pointer starting with /")
	}
	if _, err := inputTypeFor(relativePath); err != nil {
		return err
	}
	original := filepath.Join(kbRoot, relativePath)
	raw, err := readCapped(original, relativePath)
	if err != nil {
		return err
	}
	originalNode, err := yamlDocument(raw)
	if err != nil {
		return fmt.Errorf("parse encrypted %s: %w", relativePath, err)
	}
	if !hasSOPSMetadata(originalNode) {
		return fmt.Errorf("%s is not SOPS-encrypted (missing sops metadata)", relativePath)
	}
	if err := requireAgeOnlyFile(originalNode, relativePath); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(original); err == nil {
		mode = info.Mode()
	}
	dir := filepath.Dir(original)
	// The copy keeps the target's extension: sops picks its store (YAML, JSON)
	// from it, and a copy without one is read as JSON (#1274).
	tmp, err := os.CreateTemp(dir, ".sops-set-*"+filepath.Ext(relativePath))
	if err != nil {
		return newError(nil, err, "cannot write a temporary copy of %s", relativePath)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err = tmp.Write(raw); err != nil {
		tmp.Close()
		return newError(nil, err, "cannot write a temporary copy of %s", relativePath)
	}
	if err = tmp.Close(); err != nil {
		return newError(nil, err, "cannot write a temporary copy of %s", relativePath)
	}
	if err = os.Chmod(tmpName, mode); err != nil {
		return newError(nil, err, "cannot write a temporary copy of %s", relativePath)
	}
	selector, err := selectorForPointer(originalNode, pointer)
	if err != nil {
		return err
	}
	encoded, _ := json.Marshal(value)
	tmpRel, err := filepath.Rel(kbRoot, tmpName)
	if err != nil || !filepath.IsLocal(tmpRel) {
		return fmt.Errorf("temporary secret path must stay inside the KB")
	}
	// SOPS 3.13 expects file before the selector. Keep the root cwd so its
	// repository-relative creation_rules/path_regex matching is unchanged.
	childEnv, cleanup, err := hermeticEnv(env)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd := procattr.Hide(exec.Command("sops", "set", "--value-stdin", tmpRel, selector))
	cmd.Dir = kbRoot
	cmd.Stdin = bytes.NewReader(encoded)
	cmd.Env = childEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		// SOPS may include decrypted material in diagnostics. Never surface it:
		// the output only classifies the failure, as in Decrypt.
		if isUsageError(string(out)) {
			return newUsageError(err, "", relativePath)
		}
		var kind error
		if isDecryptFailure(string(out)) {
			kind = ErrDecrypt
		}
		return newError(kind, err, "sops set failed on %s", relativePath)
	}
	updated, err := os.ReadFile(tmpName)
	if err != nil {
		return newError(nil, err, "cannot read the result of sops set on %s", relativePath)
	}
	if err := verifyEncryptedPointer(updated, pointer); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return newError(nil, err, "cannot replace %s", relativePath)
	}
	if err := os.Rename(tmpName, original); err != nil {
		return newError(nil, err, "cannot replace %s", relativePath)
	}
	return nil
}

// RefProblem says, without decrypting anything, why a secret_refs entry cannot
// resolve: its file is missing, or (sops keeps key names in clear) the pointer
// names no key of it. It returns "" when the reference looks fine or when the
// file cannot be judged (not YAML, no sops block). The text names only the
// KB-relative file and the pointer: it is shown to callers and lint output.
func RefProblem(kbRoot, file, pointer string) string {
	if err := validatePath(kbRoot, file, false); err != nil {
		return err.Error()
	}
	if _, err := inputTypeFor(file); err != nil {
		return "" // another store: not judged here, and never decrypted
	}
	f, err := os.Open(filepath.Join(kbRoot, file))
	if err != nil {
		return file + " is not readable"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDeclaredFileSize+1))
	if err != nil || len(data) > maxDeclaredFileSize {
		return ""
	}
	root, err := yamlDocument(data)
	if err != nil || !hasSOPSMetadata(root) {
		return ""
	}
	// Key names stay in clear in a sops file, so the pointer is walked as
	// written (a top-level key needs no legacy unprefixed form here).
	n, err := nodeAtPointer(root, pointer)
	if err != nil {
		return fmt.Sprintf("key %s not found in %s", pointer, file)
	}
	if n.Kind != yaml.ScalarNode {
		// ResolveNamed only knows scalar leaves: a mapping or a list is not a value.
		return fmt.Sprintf("key %s in %s is not a single value", pointer, file)
	}
	return ""
}

// validatePath refuses a path that is not relative and inside root, and any
// component of it that is not a plain regular file or a plain directory.
//
// The refusal is deliberately wider than "symlink", in line with
// internal/provisioning's isUnsafeDestination (D148 and D216): this function has
// exactly the same shape and exactly the same exposure — a component swapped for
// a link or, on Windows, for a reparse point Go may only describe as
// os.ModeIrregular, and a secret is read from or written to somewhere else. There
// is no reason for the two guards to disagree, and a divergence would be found
// the hard way.
//
// The check runs before sops opens the path, so a writer on the KB filesystem
// could swap a component between the two (a time-of-check/time-of-use window).
// Accepted (D261): that writer can already rewrite the KB, secrets/ included,
// so the window grants nothing it does not already have.
func validatePath(root, rel string, allowMissing bool) error {
	if !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("the path must be relative and inside the KB")
	}
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	current := root
	for i, p := range parts {
		current = filepath.Join(current, p)
		info, err := os.Lstat(current)
		if err != nil {
			if allowMissing && os.IsNotExist(err) && i == len(parts)-1 {
				return nil
			}
			if os.IsNotExist(err) {
				return newError(nil, err, "%s not found", rel)
			}
			return newError(nil, err, "%s is not readable", rel)
		}
		if mode := info.Mode(); !mode.IsRegular() && !mode.IsDir() {
			return fmt.Errorf("the path must not contain symlinks or other non-plain files")
		}
	}
	return nil
}

func parseYAMLFlat(data []byte) (map[string]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("root must be a mapping")
	}
	result := map[string]string{}
	if err := flatten(doc.Content[0], "", result); err != nil {
		return nil, err
	}
	return result, nil
}
func flatten(n *yaml.Node, ptr string, out map[string]string) error {
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("aliases are not supported")
	}
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return fmt.Errorf("map keys must be strings")
			}
			if seen[k.Value] {
				return fmt.Errorf("duplicate key %q", k.Value)
			}
			seen[k.Value] = true
			if err := flatten(v, ptr+"/"+escape(k.Value), out); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, v := range n.Content {
			if err := flatten(v, ptr+"/"+strconv.Itoa(i), out); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		key := ptr
		if strings.Count(ptr, "/") == 1 {
			key = strings.TrimPrefix(ptr, "/")
		}
		if n.Tag == "!!null" {
			out[key] = ""
		} else {
			out[key] = n.Value
		}
	default:
		return fmt.Errorf("unsupported YAML node")
	}
	return nil
}
func escape(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1") }
func unescape(s string) (string, error) {
	for i := 0; i < len(s); i++ {
		if s[i] == '~' {
			if i+1 >= len(s) || (s[i+1] != '0' && s[i+1] != '1') {
				return "", fmt.Errorf("invalid JSON Pointer escape")
			}
			i++
		}
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~"), nil
}
func selectorForPointer(root *yaml.Node, pointer string) (string, error) {
	if !strings.HasPrefix(pointer, "/") {
		return "", fmt.Errorf("key must be a JSON Pointer starting with /")
	}
	parts := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	n := root
	var b strings.Builder
	for i, raw := range parts {
		part, err := unescape(raw)
		if err != nil {
			return "", err
		}
		switch n.Kind {
		case yaml.MappingNode:
			q, _ := json.Marshal(part)
			b.WriteByte('[')
			b.Write(q)
			b.WriteByte(']')
			child, ok := mappingValue(n, part)
			if !ok {
				if i == len(parts)-1 {
					return b.String(), nil
				}
				return "", fmt.Errorf("the key names a mapping key the file does not have")
			}
			n = child
		case yaml.SequenceNode:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(n.Content) {
				return "", fmt.Errorf("the key names an invalid sequence index")
			}
			b.WriteString("[")
			b.WriteString(strconv.Itoa(idx))
			b.WriteByte(']')
			n = n.Content[idx]
		default:
			return "", fmt.Errorf("the key descends through a scalar")
		}
	}
	return b.String(), nil
}
func verifyEncryptedPointer(data []byte, pointer string) error {
	n, err := yamlDocument(data)
	if err != nil {
		return fmt.Errorf("parse encrypted result: %w", err)
	}
	target, err := nodeAtPointer(n, pointer)
	if err != nil {
		return err
	}
	if target.Kind != yaml.ScalarNode {
		return fmt.Errorf("sops result target is not a scalar")
	}
	if !strings.HasPrefix(target.Value, "ENC[") {
		return fmt.Errorf("sops result left the target cleartext")
	}
	return nil
}

func yamlDocument(data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("root must be a mapping")
	}
	return doc.Content[0], nil
}
func mappingValue(n *yaml.Node, key string) (*yaml.Node, bool) {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Kind == yaml.ScalarNode && n.Content[i].Value == key {
			return n.Content[i+1], true
		}
	}
	return nil, false
}
func hasSOPSMetadata(root *yaml.Node) bool {
	n, ok := mappingValue(root, "sops")
	return ok && n.Kind == yaml.MappingNode
}
func nodeAtPointer(root *yaml.Node, pointer string) (*yaml.Node, error) {
	if !strings.HasPrefix(pointer, "/") {
		return nil, fmt.Errorf("key must be a JSON Pointer starting with /")
	}
	n := root
	for _, raw := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		part, err := unescape(raw)
		if err != nil {
			return nil, err
		}
		switch n.Kind {
		case yaml.MappingNode:
			var ok bool
			n, ok = mappingValue(n, part)
			if !ok {
				return nil, fmt.Errorf("sops result target is missing")
			}
		case yaml.SequenceNode:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(n.Content) {
				return nil, fmt.Errorf("sops result target has an invalid index")
			}
			n = n.Content[idx]
		default:
			return nil, fmt.Errorf("sops result target cannot descend through a scalar")
		}
	}
	return n, nil
}

// maxDeclaredFileSize bounds what Declared reads of one file: a sops file of a
// KB is a few kilobytes.
const maxDeclaredFileSize = 1 << 20

// Declared reports whether the KB at kbRoot declares secrets (D906): at least
// one plain YAML file directly under secrets/ carries sops metadata. Nothing is
// decrypted, so it needs neither the sops binary nor a key. A secrets/ that is
// a link, a link or directory inside it, and a file that is not YAML or has no
// sops block all count for nothing.
func Declared(kbRoot string) bool {
	dir := filepath.Join(kbRoot, "secrets")
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, it := range items {
		name := it.Name()
		if !it.Type().IsRegular() || !(strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")) {
			continue
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Lstat(p); err != nil || fi.Size() > maxDeclaredFileSize {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if root, err := yamlDocument(data); err == nil && hasSOPSMetadata(root) {
			return true
		}
	}
	return false
}

// InSecretsDir reports whether p is a KB-relative path spelled in canonical
// form (no "." or ".." segment, no doubled slash) under secrets/. The prefix is
// tested on the string the file is opened with, so "secrets/../x" cannot pass
// the test and name a file elsewhere.
func InSecretsDir(p string) bool {
	return filepath.IsLocal(p) && p == path.Clean(p) && strings.HasPrefix(p, "secrets/")
}
