// Package yamlstrict decodes YAML that slopack does not trust to be well formed.
package yamlstrict

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v4"
)

// Decode decodes exactly one YAML document into v. It rejects input larger
// than limit, empty input, several documents, anchors and aliases, unknown
// fields, and duplicate keys.
func Decode(data []byte, limit int, v any) error {
	if len(data) > limit {
		return fmt.Errorf("file is larger than %d bytes", limit)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("file is empty")
		}
		return err
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return errors.New("file must contain exactly one YAML document")
	}
	if hasAlias(&doc) {
		return errors.New("YAML anchors and aliases are not allowed")
	}
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	return strict.Decode(v)
}

func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}
