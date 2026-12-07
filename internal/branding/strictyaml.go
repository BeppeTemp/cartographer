// This file reads the YAML of a plugin's declaration files strictly: one
// document, no alias, no unknown key. It lives in branding because branding is
// the lowest package that atlasext, pluginserver and the plugin core all
// already import: a helper placed in any of them would create an import cycle
// or a new dependency edge.
package branding

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// YAMLShape says what a YAML file is made of, before any type is decoded.
type YAMLShape struct {
	Empty bool // no document at all
	Alias bool // an alias node anywhere in the first document
	Multi bool // a second document follows the first
}

// ScanYAML reads data as a stream of documents. The error is the parse error of
// the first document; an empty stream is a shape, not an error. Callers pick
// their own wording and the order in which they report Alias and Multi.
func ScanYAML(data []byte) (YAMLShape, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return YAMLShape{Empty: true}, nil
		}
		return YAMLShape{}, err
	}
	s := YAMLShape{Alias: hasAlias(&root)}
	if err := dec.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		s.Multi = true
	}
	return s, nil
}

func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}

// DecodeStrictYAML decodes one document into into: an unknown key, an alias or
// a second document is an error; an empty file decodes to nothing.
func DecodeStrictYAML(data []byte, into any) error {
	s, err := ScanYAML(data)
	if err != nil {
		return err
	}
	if s.Multi {
		return fmt.Errorf("a second YAML document is not allowed")
	}
	if s.Alias {
		return fmt.Errorf("YAML aliases are not allowed")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
