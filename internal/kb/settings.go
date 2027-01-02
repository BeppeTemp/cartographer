package kb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"gopkg.in/yaml.v3"
)

// SettingsFile is the KB's own policy file at its root (D746), next to
// paths.yaml: how this KB behaves, whoever serves it. It travels with the KB
// through git, so every mount of the same KB gets the same behaviour. No MCP
// tool writes it (artifact_write's whitelist does not name it): it changes
// every mount, so it goes through git review like a Map contract.
const SettingsFile = "settings.yaml"

// settingKind is how a settings.yaml value is checked. The keys themselves are
// the schema's kb scope (config.Schema); this package cannot import config
// (config -> lint -> kb), so TestKBSettingsKeysMatchSchema in config pins this
// table to the schema in both directions.
type settingKind int

const (
	kindStaleDays    settingKind = iota // integer >= 1; below MinUsageStaleDays it is raised at resolution
	kindBranch                          // a git branch name
	kindSlug                            // artifact_prefix: a lowercase slug, at most MaxArtifactPrefix characters
	kindRelations                       // depends_on, contains: a list of {name, remote}, checked item by item
	kindPathList                        // remote_path_prefixes: a list of absolute paths, checked item by item
	kindDescent                         // descent: full or projected
	kindPersonalData                    // personal_data: warn, block or off
	kindLanguage                        // language: en, it, es, fr, de or pt
)

// MaxArtifactPrefix is the longest artifact_prefix: a skill name is at most 64
// characters and carries the prefix, a hyphen and its own name.
const MaxArtifactPrefix = 32

var artifactPrefixRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidArtifactPrefix reports whether s can be an artifact_prefix.
func ValidArtifactPrefix(s string) bool {
	return len(s) <= MaxArtifactPrefix && artifactPrefixRe.MatchString(s)
}

type settingSpec struct {
	kind settingKind
}

// settingsKeys are the keys a KB carries.
var settingsKeys = map[string]settingSpec{
	"usage_stale_days": {kind: kindStaleDays},
	// branch is read from the remote's default branch only (D903): see
	// KB.branchSettingAt. The working copy's value is parsed and shown, and
	// changes nothing until it reaches the default branch.
	"branch": {kind: kindBranch},
	// artifact_prefix is a lint requirement (artifact_unprefixed); an absent or
	// malformed value means no prefix.
	"artifact_prefix": {kind: kindSlug},
	// depends_on lists the KBs this KB needs. Like branch it is read from the
	// remote's default branch only (KB.Relations); the working copy's value is
	// parsed and shown. Each item is checked on its own (parseRelations).
	relationsKey: {kind: kindRelations},
	// contains lists the KBs this KB groups: the item shape and the validation of
	// depends_on, and, like it, read from the remote's default branch only
	// (KB.Contains). A grouping only: nothing is fetched, bound or inherited.
	containsKey: {kind: kindRelations},
	// remote_path_prefixes are the path prefixes of the remote hosts the KB
	// documents: the machine_path lint check does not flag a path under one.
	RemotePathPrefixesKey: {kind: kindPathList},
	// descent is the KB's consent to project its rules and marked skills to the
	// readers of its descendants who cannot read it. Like depends_on it is read
	// from the remote's default branch only (KB.Descent); absent means full.
	descentKey: {kind: kindDescent},
	// personal_data is the KB's policy for personal data in a page (the
	// personal_data lint check): warn (default), block or off. Read from the
	// working copy by the lint, no tool writes settings.yaml (D746).
	PersonalDataKey: {kind: kindPersonalData},
	// language is the language the KB is written in, from a closed set; absent
	// means en. Read from the working copy.
	LanguageKey: {kind: kindLanguage},
}

// RemotePathPrefixesKey is the settings.yaml key listing the path prefixes of
// the remote hosts a KB documents (machine_path does not flag a path under
// one).
const RemotePathPrefixesKey = "remote_path_prefixes"

// settingsServerOnly are the kbs[] keys bound to one machine; a KB that names
// one gets a finding that says so rather than "unknown key".
var settingsServerOnly = map[string]bool{
	"remote": true, "name": true, "allow_foreign": true,
}

// SettingsRetired is the registry of the keys a settings.yaml used to carry and
// no longer does: the server git profile and its forge, whose pull-request
// boundary is gone, and git_branch, which became branch (D903); the author and
// committer keys, which were server-only and are gone everywhere (D904);
// the machine secrets a KB's file should never have carried, which are files of
// the server's credentials directory now (D905); and allow_artifact_write and
// allow_template_write, because artifact writes are always allowed, mcp_allowlist,
// because a KB's MCP descriptors are always distributable, and secrets, which
// is derived from the sops files under secrets/ (D906); and write_gate, auto_repair,
// repair_on_write and the doctor_* keys, because the gate and the safe repairs
// are fixed behaviour (D907).
// Parsing a file that still has one leaves it out with a finding that names what
// to use; realigning the file drops it.
var SettingsRetired = settingschema.Registry{Removed: []settingschema.Removed{
	{Path: "git_profile", Plan: 903, Refuse: "server", Note: ServerProfileRemoved},
	{Path: "git_base_branch", Plan: 903, Note: ServerProfileRemoved},
	{Path: "git_working_branch", Plan: 903, Note: ServerProfileRemoved},
	{Path: "git_forge", Plan: 903, Note: ServerProfileRemoved},
	{Path: "github_owner", Plan: 903, Note: ServerProfileRemoved},
	{Path: "github_repository", Plan: 903, Note: ServerProfileRemoved},
	{Path: "github_api_url", Plan: 903, Note: ServerProfileRemoved},
	{Path: "github_token_env", Plan: 903, Note: ServerProfileRemoved},
	{Path: "git_branch", Plan: 903, Replacement: "branch", Note: "committed on the remote's default branch"},
	{Path: "author_name", Plan: 904, Note: AuthorSettingRemoved},
	{Path: "author_email", Plan: 904, Note: AuthorSettingRemoved},
	{Path: "committer_name", Plan: 904, Note: AuthorSettingRemoved},
	{Path: "committer_email", Plan: 904, Note: AuthorSettingRemoved},
	{Path: "ssh_key", Plan: 905, Replacement: "<kb>.ssh in the server's credentials_dir", Note: "a secret never belongs in the KB"},
	{Path: "known_hosts", Plan: 905, Replacement: "known_hosts in the server's credentials_dir"},
	{Path: "sops_age_key_file", Plan: 905, Replacement: "<kb>.age in the server's credentials_dir"},
	{Path: "artifact_signing_seed", Plan: 905, Replacement: "<kb>.signing in the server's credentials_dir", Note: "a secret never belongs in the KB"},
	{Path: "allow_artifact_write", Plan: 906, Note: ArtifactWriteAlwaysOn},
	{Path: "allow_template_write", Plan: 906, Note: ArtifactWriteAlwaysOn},
	{Path: "mcp_allowlist", Plan: 906, Note: MCPAllowlistRemoved},
	{Path: "secrets", Plan: 906, Note: SecretsDerived},
	{Path: "write_gate", Plan: 907, Note: WriteGateRemoved},
	{Path: "auto_repair", Plan: 907, Note: DoctorKeysRemoved},
	{Path: "repair_on_write", Plan: 907, Note: DoctorKeysRemoved},
	{Path: "doctor_auto_interval", Plan: 907, Note: DoctorKeysRemoved},
	{Path: "doctor_interval", Plan: 907, Note: DoctorKeysRemoved},
	{Path: "doctor_mode", Plan: 907, Note: DoctorKeysRemoved},
	{Path: "doctor_budget", Plan: 907, Note: DoctorKeysRemoved},
}, Off: []settingschema.Off{
	// usage_stale_days: 0 switched the stale-artifact signal off (D906).
	{Path: "usage_stale_days", Value: "0", Plan: 906},
}}

// ServerProfileRemoved is the reason given wherever the server git profile
// (D117, removed by D903) is met again, and what to do instead.
const ServerProfileRemoved = "the server git profile (a pull request per write) was removed: unprotect the branch Cartographer writes to, or set `branch` in settings.yaml on the default branch to write to another one"

// ArtifactWriteAlwaysOn is the reason given wherever allow_artifact_write or
// allow_template_write (removed by D906) is met again.
const ArtifactWriteAlwaysOn = "artifact writes are always allowed (D906): a token with rw scope on the KB may write its skills, agents, hooks, MCP descriptors, instructions and templates"

// MinUsageStaleDays is the least a KB's usage_stale_days may be (D906): a
// shorter window reports a skill nobody had time to use. A smaller positive
// value is raised to it with a warning.
const MinUsageStaleDays = 7

// DefaultUsageStaleDays is the usage_stale_days of a KB that does not set one.
const DefaultUsageStaleDays = 42

// MCPAllowlistRemoved is the reason given wherever mcp_allowlist (removed by
// D906) is met again.
const MCPAllowlistRemoved = "a KB's MCP descriptors (mcp/<name>.json) are always distributed to its clients (D906); each client still approves a descriptor before installing it"

// WriteGateRemoved is the reason given wherever write_gate (removed by D907) is
// met again.
const WriteGateRemoved = "the write gate is always on (D907): a write that introduces a finding it could have avoided is refused and rolled back, whatever the KB sets"

// DoctorKeysRemoved is the reason given wherever auto_repair, repair_on_write or
// a doctor_* key (removed by D907) is met again.
const DoctorKeysRemoved = "every safe fix is always applied (D907): in the write's own commit, by the server's background repair every day, and by kb_repair; a maintenance session (the cartographer-kb-doctor skill, where the client has it) is proposed 14 days after the last one, and its budget is a parameter of the session (default 10)"

// AutoRepairIntervalDays is how often the server runs the safe repairs by
// itself (D907): the default the removed doctor_auto_interval had.
const AutoRepairIntervalDays = 1

// DoctorSuggestionDays is how long after the last cartographer-kb-doctor session kb_status
// and the nudge propose the next one (D907): the default the removed
// doctor_interval had. A session never starts by itself.
const DoctorSuggestionDays = 14

// SecretsDerived is the reason given wherever the secrets key (removed by D906)
// is met again.
const SecretsDerived = "a KB declares secrets by holding a sops-encrypted file under secrets/ (D906); the age key stays per machine in credentials_dir"

// SettingsKeyNames returns the keys the KB file accepts, sorted.
func SettingsKeyNames() []string {
	out := make([]string, 0, len(settingsKeys))
	for k := range settingsKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SettingsServerOnlyNames returns the server-only keys the KB file refuses, sorted.
func SettingsServerOnlyNames() []string {
	out := make([]string, 0, len(settingsServerOnly))
	for k := range settingsServerOnly {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SettingsMalformed is one entry of settings.yaml that was left out.
type SettingsMalformed struct {
	Key    string
	Reason string
	// Refuse is set for a retired setting whose value cannot be honoured at
	// all (git_profile: server): the KB does not mount until it is dealt with.
	Refuse bool
}

func (m SettingsMalformed) String() string {
	if m.Key == "" {
		return m.Reason
	}
	return fmt.Sprintf("%s: %s", m.Key, m.Reason)
}

// Settings is the accepted part of settings.yaml: only well-formed entries of
// known kb-scope keys.
type Settings struct {
	keys      []string
	mapping   *yaml.Node
	relations []Relation // the well-formed items of depends_on
	contained []Relation // the well-formed items of contains
	// containedAt is the remote of each item of contained as written.
	containedAt []string
	prefixes    []string         // the well-formed items of remote_path_prefixes
	descent     Descent          // the descent, "" when absent or left out
	personal    PersonalDataMode // the personal_data mode, "" when absent or left out
	language    string           // the language, "" when absent or left out
}

// RemotePathPrefixes returns the well-formed items of remote_path_prefixes,
// trailing separators removed.
func (s Settings) RemotePathPrefixes() []string { return append([]string(nil), s.prefixes...) }

// Has reports whether the KB file sets key.
func (s Settings) Has(key string) bool {
	for _, k := range s.keys {
		if k == key {
			return true
		}
	}
	return false
}

// String returns the value of a scalar key the file sets, and whether it does.
func (s Settings) String(key string) (string, bool) {
	if s.mapping == nil {
		return "", false
	}
	for i := 0; i+1 < len(s.mapping.Content); i += 2 {
		if s.mapping.Content[i].Value == key && s.mapping.Content[i+1].Kind == yaml.ScalarNode {
			return s.mapping.Content[i+1].Value, true
		}
	}
	return "", false
}

// Keys lists the accepted keys in file order.
func (s Settings) Keys() []string { return append([]string(nil), s.keys...) }

// Decode decodes the accepted entries into v (a *config.KBSpec): only those
// keys are touched, every other field of v keeps its value.
func (s Settings) Decode(v any) error {
	if s.mapping == nil {
		return nil
	}
	return s.mapping.Decode(v)
}

// ParseSettings parses settings.yaml tolerantly, as ParsePathRegistry does:
// every well-formed entry is kept, every other one is left out and listed.
// err is non-nil only when the file is not a YAML mapping at all, in which
// case the whole file is ignored.
func ParseSettings(data []byte) (Settings, []SettingsMalformed, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return Settings{}, nil, fmt.Errorf("%s: not valid YAML: %v", SettingsFile, err)
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return Settings{}, nil, nil
	}
	doc := root.Content[0]
	if doc.Kind == yaml.ScalarNode && doc.Tag == "!!null" {
		return Settings{}, nil, nil
	}
	if doc.Kind != yaml.MappingNode {
		return Settings{}, nil, fmt.Errorf("%s: top level must be a mapping of setting names to values", SettingsFile)
	}
	var bad []SettingsMalformed
	out := Settings{mapping: &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}}
	seen := map[string]bool{}
	retired := map[string]settingschema.Hit{}
	for _, h := range SettingsRetired.Find(&root) {
		retired[h.Path] = h
	}
	for i := 0; i+1 < len(doc.Content); i += 2 {
		k, v := doc.Content[i], doc.Content[i+1]
		key := k.Value
		spec, known := settingsKeys[key]
		switch {
		case retired[key].Removed != nil:
			h := retired[key]
			_, refuse := h.Refused()
			bad = append(bad, SettingsMalformed{Key: key, Reason: h.Removed.Advice(), Refuse: refuse})
			continue
		case settingsServerOnly[key]:
			bad = append(bad, SettingsMalformed{Key: key, Reason: "server-only setting: it is bound to one machine and belongs in the server's kbs[] entry, not in the KB"})
			continue
		case !known:
			bad = append(bad, SettingsMalformed{Key: key, Reason: "unknown setting"})
			continue
		case seen[key]:
			bad = append(bad, SettingsMalformed{Key: key, Reason: "declared twice"})
			continue
		}
		seen[key] = true
		if spec.kind == kindRelations {
			rels, itemBad, ok := parseRelations(key, v)
			bad = append(bad, itemBad...)
			if !ok {
				continue
			}
			if key == containsKey {
				out.contained = rels
				out.containedAt = writtenRemotes(v, rels)
			} else {
				out.relations = rels
			}
			out.keys = append(out.keys, key)
			out.mapping.Content = append(out.mapping.Content, k, v)
			continue
		}
		if spec.kind == kindDescent {
			d, reason := parseDescent(v)
			if reason != "" {
				bad = append(bad, SettingsMalformed{Key: key, Reason: reason})
				continue
			}
			out.descent = d
			out.keys = append(out.keys, key)
			out.mapping.Content = append(out.mapping.Content, k, v)
			continue
		}
		if spec.kind == kindPersonalData {
			m, reason := parsePersonalData(v)
			if reason != "" {
				bad = append(bad, SettingsMalformed{Key: key, Reason: reason})
				continue
			}
			out.personal = m
			out.keys = append(out.keys, key)
			out.mapping.Content = append(out.mapping.Content, k, v)
			continue
		}
		if spec.kind == kindLanguage {
			l, reason := parseLanguage(v)
			if reason != "" {
				bad = append(bad, SettingsMalformed{Key: key, Reason: reason})
				continue
			}
			out.language = l
			out.keys = append(out.keys, key)
			out.mapping.Content = append(out.mapping.Content, k, v)
			continue
		}
		if spec.kind == kindPathList {
			prefixes, itemBad, ok := parsePathList(key, v)
			bad = append(bad, itemBad...)
			if !ok {
				continue
			}
			out.prefixes = prefixes
			out.keys = append(out.keys, key)
			out.mapping.Content = append(out.mapping.Content, k, v)
			continue
		}
		if reason := checkSetting(spec, v); reason != "" {
			bad = append(bad, SettingsMalformed{Key: key, Reason: reason})
			continue
		}
		out.keys = append(out.keys, key)
		out.mapping.Content = append(out.mapping.Content, k, v)
	}
	return out, bad, nil
}

// parsePathList checks a list of absolute paths item by item: a POSIX path
// ("/home/user/services") or a Windows drive path, never the bare root, which
// would cover every path. A malformed item is left out and reported; the rest
// stay. A trailing separator is dropped, so the prefix matches by path segment.
func parsePathList(key string, v *yaml.Node) (paths []string, bad []SettingsMalformed, ok bool) {
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		return nil, nil, true // `key:` with no value declares none
	}
	if v.Kind != yaml.SequenceNode {
		return nil, []SettingsMalformed{{Key: key, Reason: "must be a list of absolute paths"}}, false
	}
	seen := map[string]bool{}
	for i, item := range v.Content {
		reason := ""
		p := strings.TrimSpace(item.Value)
		switch {
		case item.Kind != yaml.ScalarNode || item.Tag != "!!str":
			reason = "must be a string"
		case !absolutePathRe.MatchString(p):
			reason = fmt.Sprintf("%q is not an absolute path (/srv/app or C:\\app)", p)
		case hasDotSegment(p):
			reason = "a . or .. segment is not a path prefix"
		default:
			p = strings.TrimRight(p, `/\`)
			if p == "" || strings.HasSuffix(p, ":") {
				reason = "a filesystem root would cover every path"
			} else if isHomeRootOrAbove(p) {
				reason = "a home directory or above would turn machine_path off for client-local paths: list the remote host's own directory"
			}
		}
		if reason == "" && seen[p] {
			reason = fmt.Sprintf("%q declared twice", p)
		}
		if reason != "" {
			bad = append(bad, SettingsMalformed{Key: fmt.Sprintf("%s[%d]", key, i), Reason: reason + "; the item is ignored"})
			continue
		}
		seen[p] = true
		paths = append(paths, p)
	}
	return paths, bad, true
}

// hasDotSegment reports whether p has a "." or ".." segment, which would let a
// prefix point above where it reads (/srv/../home/user).
func hasDotSegment(p string) bool {
	for _, s := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if s == "." || s == ".." {
			return true
		}
	}
	return false
}

// isHomeRootOrAbove reports whether p is /home, /Users, /root, C:\Users, or one
// user's home directly under them: a prefix there would cover the client-local
// paths machine_path exists to flag. Case-insensitive, either separator.
func isHomeRootOrAbove(p string) bool {
	segs := strings.FieldsFunc(strings.ToLower(p), func(r rune) bool { return r == '/' || r == '\\' })
	if len(segs) == 0 {
		return false
	}
	if len(segs[0]) == 2 && segs[0][1] == ':' { // a drive: C:\Users[\<user>]
		return len(segs) >= 2 && segs[1] == "users" && len(segs) <= 3 || len(segs) == 1
	}
	switch segs[0] {
	case "home", "users":
		return len(segs) <= 2
	case "root":
		return len(segs) == 1
	}
	return false
}

var absolutePathRe = regexp.MustCompile(`^(?:/|[A-Za-z]:[\\/])`)

func checkSetting(spec settingSpec, v *yaml.Node) string {
	scalar := v.Kind == yaml.ScalarNode && v.Tag != "!!null"
	switch spec.kind {
	case kindStaleDays:
		n, err := strconv.Atoi(v.Value)
		if !scalar || err != nil || n < 1 {
			return fmt.Sprintf("must be an integer, %d or more (0 no longer turns the finding off); the default %d is used", MinUsageStaleDays, DefaultUsageStaleDays)
		}
	case kindBranch:
		if !scalar {
			return "must be a branch name"
		}
		if err := ValidateBranchName(v.Value); err != nil {
			return err.Error()
		}
	case kindSlug:
		if !scalar || !ValidArtifactPrefix(v.Value) {
			return fmt.Sprintf("must be a slug of lowercase letters, digits and single hyphens, at most %d characters, without the trailing hyphen (acme requires acme-review-mr); the key is ignored and no prefix is required", MaxArtifactPrefix)
		}
	}
	return ""
}

// SettingsState is what ReadSettings found at the KB root.
type SettingsState struct {
	// Present is false when the KB has no settings.yaml: it behaves as it did
	// before the file existed, on every server.
	Present bool
	// Unparseable is set when the file exists but is not a YAML mapping (its
	// reason is Malformed[0]): the whole file is ignored.
	Unparseable bool
	Settings    Settings
	Malformed   []SettingsMalformed
}

// ReadSettings reads the KB's settings.yaml tolerantly. A symlinked file is an
// error, as every KB-root artifact is (D148).
func (k *KB) ReadSettings() (SettingsState, error) {
	path := filepath.Join(k.Root, SettingsFile)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return SettingsState{}, nil
	}
	if err != nil {
		return SettingsState{}, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return SettingsState{}, fmt.Errorf("%s: symlink not allowed", SettingsFile)
	}
	if !fi.Mode().IsRegular() {
		return SettingsState{}, fmt.Errorf("%s: not a regular file", SettingsFile)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return SettingsState{}, err
	}
	s, bad, perr := ParseSettings(data)
	if perr != nil {
		return SettingsState{Present: true, Unparseable: true, Malformed: []SettingsMalformed{{Reason: perr.Error()}}}, nil
	}
	return SettingsState{Present: true, Settings: s, Malformed: bad}, nil
}

// SettingsInfo is what the last resolution of a KB's settings found, for
// kb_status and the startup log. The zero value is a KB with no settings.yaml.
type SettingsInfo struct {
	Present bool
	// FromKB are the keys whose effective value comes from settings.yaml.
	FromKB []string
	// Findings are the entries of the file that were left out, and why.
	Findings []string
}

// FromKBHas reports whether key's effective value comes from settings.yaml.
func (i SettingsInfo) FromKBHas(key string) bool {
	for _, k := range i.FromKB {
		if k == key {
			return true
		}
	}
	return false
}

// SettingsInfo returns the last resolution's result.
func (k *KB) SettingsInfo() SettingsInfo {
	k.settingsMu.RLock()
	defer k.settingsMu.RUnlock()
	return k.settingsInfo
}

// SetSettingsInfo records a resolution's result.
func (k *KB) SetSettingsInfo(i SettingsInfo) {
	k.settingsMu.Lock()
	k.settingsInfo = i
	k.settingsMu.Unlock()
}

// RefreshSettings re-resolves the KB's effective settings when settings.yaml
// changed on disk since the last call (a pull, an edit committed as external
// changes): it costs one Lstat otherwise. It runs inside the git lock, after a
// pull, and does not take any lock of its own beyond the settings one, so a
// handler that holds the KB lock may call it. A no-op until the server sets
// SettingsReload.
func (k *KB) RefreshSettings() {
	if k.SettingsReload == nil {
		return
	}
	stamp := "absent"
	if fi, err := os.Lstat(filepath.Join(k.Root, SettingsFile)); err == nil {
		stamp = fmt.Sprintf("%d-%d-%v", fi.Size(), fi.ModTime().UnixNano(), fi.Mode())
	}
	k.settingsMu.Lock()
	same := k.settingsStamp == stamp
	k.settingsStamp = stamp
	k.settingsMu.Unlock()
	if !same {
		k.SettingsReload(k)
	}
}

// MarkSettingsSeen records the file as it is now without reloading: the first
// resolution at mount time calls it so that RefreshSettings does not redo it.
func (k *KB) MarkSettingsSeen() {
	stamp := "absent"
	if fi, err := os.Lstat(filepath.Join(k.Root, SettingsFile)); err == nil {
		stamp = fmt.Sprintf("%d-%d-%v", fi.Size(), fi.ModTime().UnixNano(), fi.Mode())
	}
	k.settingsMu.Lock()
	k.settingsStamp = stamp
	k.settingsMu.Unlock()
}

// ValidateBranchName rejects a branch name that git would not accept (the rules
// of `git check-ref-format --branch`), so a typo in settings.yaml is a finding
// at load and not a failure at the first push. Empty is valid: the key is unset.
func ValidateBranchName(name string) error {
	if name == "" {
		return nil
	}
	bad := func(why string) error { return fmt.Errorf("%q is not a valid branch name: %s", name, why) }
	switch {
	case name == "HEAD" || name == "@":
		return bad("reserved name")
	case strings.HasPrefix(name, "-"):
		return bad("starts with '-'")
	case strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//"):
		return bad("empty path component")
	case strings.HasSuffix(name, "."):
		return bad("ends with '.'")
	case strings.Contains(name, "..") || strings.Contains(name, "@{"):
		return bad("contains '..' or '@{'")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return bad(fmt.Sprintf("contains %q", r))
		}
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return bad("a component starts with '.' or ends with '.lock'")
		}
	}
	return nil
}
