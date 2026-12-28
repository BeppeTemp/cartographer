package clientconfig

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"

	"github.com/BeppeTemp/cartographer/internal/settingschema"
	"gopkg.in/yaml.v3"
)

// droppedKeys are keys older versions wrote that Save removes: the server-owned
// caches now live in the state file (D747), the legacy `kbs` alias was replaced
// by them (D169), and doctor_timer_opt_out is gone (D704).
var droppedKeys = map[string]bool{
	"kbs": true, "known_kbs": true, "server_mount_mode": true, "server_routed_path": true,
	"doctor_timer_opt_out": true,
	// Removed by D906 (the realignment registry, Retired, names what replaced
	// each): they must not survive a save as unknown keys. agents and
	// sync_timer_opt_out are written to the state file by the same Save.
	"token_env": true, "trust": true, "write_findings_hook": true, "search_depth": true,
	"agents": true, "sync_timer_opt_out": true, "update": true,
	// Moved to the machine file (D1728) by the same Save.
	"mcp_approvals": true,
	// The flat layout (D1731): migrateLayout has moved them
	// by now; naming them keeps one that survives out of the extras.
	"server": true, "server_url": true, "server_name": true, "auth": true, "token": true, "allow_insecure_http": true,
	"search_roots": true, "paths": true, "ignored_paths": true,
	"clients": true, "scopes": true, "unbound_access": true, "kb_options": true, "workspaces": true,
	"signing_keys": true, "identities": true,
}

// ErrUnparsable is what Save returns for an existing file that is not YAML: it
// is never replaced (D1514).
var ErrUnparsable = errors.New("unparsable client config")

// yamlKeys lists the top-level YAML keys of yamlConfig, in field order.
func yamlKeys() []string {
	t := reflect.TypeOf(yamlConfig{})
	var keys []string
	for i := 0; i < t.NumField(); i++ {
		if tag := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]; tag != "" && tag != "-" {
			keys = append(keys, tag)
		}
	}
	return keys
}

// keepWhenDefault lists the keys Save writes only when they differ from the
// default. An explicit line of the default value that a person wrote is kept.
var keepWhenDefault = map[string]bool{"usage_scan": true}

// buildDocument returns the YAML document that Save writes: the existing file's
// document with the typed keys of y set in place, so every comment, every
// unknown key and the order of the file survive. This is a node round-trip, not
// a marshal of a map, because a map has no room for comments: marshalling one
// dropped every comment on every save (D747).
//
// keep names the dropped keys to leave in place this time (see Config.keptLegacyKeys).
func buildDocument(existing []byte, y *yamlConfig, extra map[string]interface{}, keep map[string]bool) (*yaml.Node, error) {
	var doc yaml.Node
	if len(existing) > 0 {
		if err := yaml.Unmarshal(existing, &doc); err != nil {
			// Never replaced: the file holds pins, identities and approvals no
			// default can rebuild (D1514). The operator fixes it or moves it aside.
			return nil, fmt.Errorf("%w: the file does not parse, not replacing it: %v", ErrUnparsable, err)
		}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]

	var typed yaml.Node
	if err := typed.Encode(y); err != nil {
		return nil, fmt.Errorf("clientconfig: encode fields: %w", err)
	}
	want := map[string]*yaml.Node{}
	for i := 0; i+1 < len(typed.Content); i += 2 {
		want[typed.Content[i].Value] = typed.Content[i+1]
	}

	for _, key := range yamlKeys() {
		nv, emit := want[key]
		idx := pairIndex(root, key)
		switch {
		case key == "servers" && emit: // merged entry by entry
			if idx < 0 {
				root.Content = append(root.Content, scalarKey(key), &yaml.Node{Kind: yaml.SequenceNode})
				idx = len(root.Content) - 2
			}
			if err := mergeServers(&doc, root.Content[idx+1], y.Servers); err != nil {
				return nil, err
			}
		case emit && idx >= 0:
			mergeNode(root.Content[idx+1], nv)
		case emit:
			root.Content = append(root.Content, scalarKey(key), nv)
		case idx >= 0:
			if keepWhenDefault[key] && root.Content[idx+1].Kind == yaml.ScalarNode && root.Content[idx+1].Value == "true" {
				continue
			}
			removePair(&doc, root, idx)
		}
	}
	for key := range droppedKeys {
		if keep[key] {
			continue
		}
		if idx := pairIndex(root, key); idx >= 0 {
			removePair(&doc, root, idx)
		}
	}
	for _, key := range sortedKeys(extra) {
		if pairIndex(root, key) >= 0 {
			continue
		}
		var v yaml.Node
		if err := v.Encode(extra[key]); err != nil {
			return nil, fmt.Errorf("clientconfig: encode %s: %w", key, err)
		}
		root.Content = append(root.Content, scalarKey(key), &v)
	}
	return &doc, nil
}

func scalarKey(k string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}
}

func pairIndex(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// removePair deletes the key at idx. A comment a person wrote above it is not
// lost with it: it moves to the next key, or to the end of the file. The
// comments the schema generated are dropped with their key.
func removePair(doc, m *yaml.Node, idx int) {
	k := m.Content[idx]
	carry := k.HeadComment
	// Recognised as the realignment does (settingschema.IsGenerated): a file written
	// by an earlier version carries the comments in the wording of its day, and
	// those are the schema's too. A key that is gone from the table (droppedKeys,
	// Retired) is recognised by the text it was retired with (DropFossils).
	if sk, ok := Schema.Lookup(k.Value); ok && settingschema.IsGenerated(carry, sk) {
		carry = ""
	} else if !ok {
		carry = Schema.DropFossils(carry, Retired)
	}
	m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
	if carry == "" {
		return
	}
	if idx < len(m.Content) {
		next := m.Content[idx]
		next.HeadComment = strings.TrimRight(carry+"\n"+next.HeadComment, "\n")
		return
	}
	doc.FootComment = strings.TrimRight(doc.FootComment+"\n"+carry, "\n")
}

// mergeNode makes old hold the value of nv. Mappings merge key by key so the
// comments inside them survive; anything else is replaced only when the value
// really differs, so a value keeps the style it was written in.
func mergeNode(old, nv *yaml.Node) {
	if old.Kind == yaml.MappingNode && nv.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(nv.Content); i += 2 {
			if j := pairIndex(old, nv.Content[i].Value); j >= 0 {
				mergeNode(old.Content[j+1], nv.Content[i+1])
			} else {
				old.Content = append(old.Content, nv.Content[i], nv.Content[i+1])
			}
		}
		for i := 0; i+1 < len(old.Content); {
			if pairIndex(nv, old.Content[i].Value) < 0 {
				old.Content = append(old.Content[:i], old.Content[i+2:]...)
				continue
			}
			i += 2
		}
		return
	}
	var a, b interface{}
	if old.Decode(&a) == nil && nv.Decode(&b) == nil && reflect.DeepEqual(a, b) {
		return
	}
	head, line, foot := old.HeadComment, old.LineComment, old.FootComment
	*old = *nv
	old.HeadComment, old.LineComment, old.FootComment = head, line, foot
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Small and rare: insertion order would be random, so sort for stable files.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// writeYAML renders the document with the schema comments and writes it, unless
// the file already holds exactly those bytes: a save that changes no setting
// leaves .cartographer.yaml untouched, mtime included.
//
// private is set when the file holds a literal token: it is then written with
// mode 0600, and kept so on a rewrite (D906).
func writeYAML(dir string, doc *yaml.Node, private bool) error {
	Schema.Render(doc)
	data, err := settingschema.Encode(doc)
	if err != nil {
		return fmt.Errorf("clientconfig: marshal: %w", err)
	}
	if old, err := os.ReadFile(Path(dir)); err == nil && string(old) == string(data) {
		// Nothing to rewrite, but a file with a literal token must be private
		// whatever mode it was created with.
		if private {
			return tightenFile(Path(dir))
		}
		return nil
	}
	newMode := os.FileMode(0o644)
	if private {
		newMode = 0o600
	}
	err = writeAtomicMode(dir, FileName, data, newMode, private)
	if err == nil {
		return nil
	}
	old, rerr := os.ReadFile(Path(dir))
	if rerr != nil {
		return err // no file to go on with
	}
	// A literal token in an open file is refused, not warned about.
	if private {
		if terr := tightenFile(Path(dir)); terr != nil {
			return terr
		}
		// tightenFile leaves a symlink alone: the token is still readable.
		if !fileIsPrivate(Path(dir)) {
			return err
		}
	}
	return &UnwritableError{Path: Path(dir), Err: err, FormOnly: sameSettings(dir, data) && !stillReadFromYAML(dir, old)}
}

// UnwritableError is a Save that could not replace an existing client file.
type UnwritableError struct {
	Path string
	Err  error
	// FormOnly: the file that was not written holds the same settings as the one
	// on disk, in another layout.
	FormOnly bool
}

func (e *UnwritableError) Error() string {
	return fmt.Sprintf("clientconfig: %s cannot be written: %v", e.Path, e.Err)
}

func (e *UnwritableError) Unwrap() error { return e.Err }

// sameSettings reports whether next says what a save of the unchanged file in
// dir would say, comments, order and form aside. Comparing with what Load reads,
// not with the file's own text, leaves every value Load or Save normalises (a
// moved key, a default, the old default URL) out of the difference.
func sameSettings(dir string, next []byte) bool {
	cfg, err := Load(dir)
	if err != nil {
		return false
	}
	doc, err := yamlDocument(dir, cfg)
	if err != nil {
		return false
	}
	old, err := settingschema.Encode(doc)
	if err != nil {
		return false
	}
	var a, b map[string]interface{}
	if yaml.Unmarshal(old, &a) != nil || yaml.Unmarshal(next, &b) != nil {
		return false
	}
	// A marker for older clients: the machine file holds the value.
	delete(a, "approvals_migrated")
	delete(b, "approvals_migrated")
	return reflect.DeepEqual(a, b)
}

// stillReadFromYAML reports whether the next load would still take a value from
// old, the client file that stays on disk, that the save meant to take away: the
// file that replaces it was not written (no machine file, no agents in state).
func stillReadFromYAML(dir string, old []byte) bool {
	var y legacyCaches
	if yaml.Unmarshal(old, &y) != nil {
		return true
	}
	if _, err := os.Stat(MachinePath(dir)); err != nil && (len(y.MCPApprovals) > 0 || y.SyncTimerOptOut) {
		return true
	}
	state, _ := loadState(dir)
	return state.Agents == nil && y.Agents != nil && len(*y.Agents) > 0
}

// fileIsPrivate reports whether path is closed to group and others. Always true
// on Windows, where the mode bits mean nothing, and for a missing file.
func fileIsPrivate(path string) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	fi, err := os.Stat(path)
	return err != nil || fi.Mode().Perm()&0o077 == 0
}

// tightenFile takes group and other access off a regular file (a symlink is
// left alone: chmod would follow it to somewhere that is not ours).
func tightenFile(path string) error {
	if fileIsPrivate(path) {
		return nil
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("clientconfig: chmod %s: %w", path, err)
	}
	return nil
}
