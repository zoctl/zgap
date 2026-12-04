// Package yamlspec reads and writes zgap.yaml. It is the one package that
// needs a YAML parser: spec and bundle take a spec.Package however it was
// made.
package yamlspec

import (
	"bytes"
	"fmt"
	"os"

	"github.com/zoctl/zgap/spec"
	"go.yaml.in/yaml/v3"
)

// Load reads and validates a zgap.yaml.
func Load(file string) (*spec.Package, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	p, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// Parse decodes and validates a zgap.yaml. Unknown fields are errors.
func Parse(b []byte) (*spec.Package, error) {
	var p spec.Package
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Marshal encodes the package as YAML.
func Marshal(p *spec.Package) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
