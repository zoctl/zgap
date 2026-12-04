// Package kube does the Kubernetes side of a zgap deploy: it points the
// images in manifests at where the deploy put them, and applies manifests
// to a cluster with server-side apply, reading the cluster from a
// kubeconfig. It needs no kubectl and uses only the standard library and
// the YAML module.
package kube

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zoctl/zgap/oci"
	"go.yaml.in/yaml/v3"
)

// RewriteImages points every image in a manifest at where it went:
// any string value whose image reference is a key of images becomes that
// key's value. Keys are full references, such as
// docker.io/library/nginx:1.27, and values match whichever way the
// manifest spells the image (nginx:1.27 too). A value already naming the
// same image is left as it is. It returns the values under an image key
// that aren't in images, which the cluster has to pull itself.
//
// The manifest is JSON if name ends in .json, else YAML with any number
// of documents. YAML keeps its comments and order but not always its
// spacing; JSON comes back indented with sorted keys. A manifest with
// nothing to change comes back unchanged.
func RewriteImages(name string, b []byte, images map[string]string) ([]byte, []string, error) {
	r := rewriter{images: images}
	if isJSON(name) {
		var v any
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		v = r.json(v, "")
		if !r.changed {
			return b, r.missing, nil
		}
		out, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		return append(out, '\n'), r.missing, nil
	}
	docs, err := decodeYAML(b)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range docs {
		r.yaml(d, "")
	}
	if !r.changed {
		return b, r.missing, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	for _, d := range docs {
		if err := enc.Encode(d); err != nil {
			return nil, nil, err
		}
	}
	if err := enc.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), r.missing, nil
}

func isJSON(name string) bool { return strings.HasSuffix(strings.ToLower(name), ".json") }

func decodeYAML(b []byte) ([]*yaml.Node, error) {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		if n.Kind != 0 {
			docs = append(docs, &n)
		}
	}
}

type rewriter struct {
	images  map[string]string
	changed bool
	missing []string
}

// image is what s becomes, and whether it changed. A value under an image
// key that names no packaged image is reported; other strings only
// change if they name one with its tag or digest written out, so a word
// such as "web" is never taken for web:latest.
func (r *rewriter) image(key, s string) (string, bool) {
	isKey := key == "image"
	if !isKey && !strings.ContainsAny(s, ":@") {
		return s, false
	}
	ref, err := oci.ParseReference(s)
	if err != nil {
		return s, false
	}
	to, ok := r.images[ref.String()]
	if !ok {
		if isKey && !contains(r.missing, s) {
			r.missing = append(r.missing, s)
		}
		return s, false
	}
	if t, err := oci.ParseReference(to); err == nil && t.String() == ref.String() {
		return s, false
	}
	r.changed = true
	return to, true
}

func (r *rewriter) yaml(n *yaml.Node, key string) {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			r.yaml(c, key)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			r.yaml(n.Content[i+1], n.Content[i].Value)
		}
	case yaml.ScalarNode:
		if n.ShortTag() == "!!str" {
			if s, ok := r.image(key, n.Value); ok {
				n.Value = s
			}
		}
	}
}

func (r *rewriter) json(v any, key string) any {
	switch v := v.(type) {
	case map[string]any:
		for k, c := range v {
			v[k] = r.json(c, k)
		}
	case []any:
		for i, c := range v {
			v[i] = r.json(c, key)
		}
	case string:
		s, _ := r.image(key, v)
		return s
	}
	return v
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Object is one Kubernetes object from a manifest.
type Object map[string]any

func (o Object) str(keys ...string) string {
	var v any = map[string]any(o)
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	s, _ := v.(string)
	return s
}

// APIVersion, Kind, Name and Namespace read the object's fields.
func (o Object) APIVersion() string { return o.str("apiVersion") }
func (o Object) Kind() string       { return o.str("kind") }
func (o Object) Name() string       { return o.str("metadata", "name") }
func (o Object) Namespace() string  { return o.str("metadata", "namespace") }

// Objects reads every object in a manifest, JSON if name ends in .json,
// else YAML, in order. Empty documents are skipped and a List gives its
// items.
func Objects(name string, b []byte) ([]Object, error) {
	var raw []any
	if isJSON(name) {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		for {
			var v any
			err := dec.Decode(&v)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			raw = append(raw, v)
		}
	} else {
		docs, err := decodeYAML(b)
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			var v any
			if err := d.Decode(&v); err != nil {
				return nil, err
			}
			raw = append(raw, v)
		}
	}
	var out []Object
	var add func(v any, where string) error
	add = func(v any, where string) error {
		if v == nil {
			return nil
		}
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s is not an object", where)
		}
		o := Object(m)
		if items, ok := m["items"].([]any); ok && strings.HasSuffix(o.Kind(), "List") {
			for i, it := range items {
				if err := add(it, fmt.Sprintf("%s item %d", where, i+1)); err != nil {
					return err
				}
			}
			return nil
		}
		switch {
		case o.APIVersion() == "" || o.Kind() == "":
			return fmt.Errorf("%s has no apiVersion or kind", where)
		case o.Name() == "":
			return fmt.Errorf("%s: %s has no metadata.name (apply can't use generateName)", where, o.Kind())
		}
		out = append(out, o)
		return nil
	}
	for i, v := range raw {
		if err := add(v, fmt.Sprintf("document %d", i+1)); err != nil {
			return nil, err
		}
	}
	return out, nil
}
