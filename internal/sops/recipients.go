package sops

import (
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// FileRecipients returns the age recipients recorded in the clear sops block of
// relativePath, for secret_list to say whether the server's key can open the
// file. It never decrypts and never runs sops. A path that is not a plain file
// inside the KB (a symlink among its components, a file over the read cap,
// unreadable metadata, not a sops document) answers nil: the caller reads "not
// decryptable" and no text of the cause, so a path is not probed through it.
func FileRecipients(kbRoot, relativePath string) []string {
	if validatePath(kbRoot, relativePath, false) != nil {
		return nil
	}
	raw, err := readCapped(filepath.Join(kbRoot, relativePath), relativePath)
	if err != nil {
		return nil
	}
	root, err := yamlDocument(raw)
	if err != nil {
		return nil
	}
	block, ok := mappingValue(root, "sops")
	if !ok || block.Kind != yaml.MappingNode {
		return nil
	}
	return collectAgeRecipients(block, 0)
}

// collectAgeRecipients walks a sops block or a key group: its `age` list, then
// each group of `key_groups` and `merge`. depth bounds a hostile nesting.
func collectAgeRecipients(n *yaml.Node, depth int) []string {
	var out []string
	if depth > 8 || n.Kind != yaml.MappingNode {
		return nil
	}
	if age, ok := mappingValue(n, "age"); ok && age.Kind == yaml.SequenceNode {
		for _, st := range age.Content {
			if st.Kind != yaml.MappingNode {
				continue
			}
			if r, ok := mappingValue(st, "recipient"); ok && r.Kind == yaml.ScalarNode && r.Value != "" {
				out = append(out, r.Value)
			}
		}
	}
	for _, key := range []string{"key_groups", "merge"} {
		if groups, ok := mappingValue(n, key); ok && groups.Kind == yaml.SequenceNode {
			for _, g := range groups.Content {
				out = append(out, collectAgeRecipients(g, depth+1)...)
			}
		}
	}
	return out
}
