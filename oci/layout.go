package oci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Descriptor points at a blob.
type Descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Platform    *Platform         `json:"platform,omitempty"`
}

// Index is an OCI image index or a Docker manifest list.
type Index struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Manifests     []Descriptor `json:"manifests"`
}

// Manifest is an OCI image manifest or a Docker v2 schema 2 manifest.
type Manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Config        Descriptor   `json:"config"`
	Layers        []Descriptor `json:"layers"`
}

// Find returns the manifest descriptor whose ref.name annotation is ref.
func (idx Index) Find(ref string) (Descriptor, bool) {
	for _, d := range idx.Manifests {
		if d.Annotations[AnnotationRefName] == ref {
			return d, true
		}
	}
	return Descriptor{}, false
}

// Layout is an OCI image layout directory: oci-layout, index.json and
// blobs/sha256/.
type Layout struct {
	Root string
}

// Init creates the layout directory with an empty index if there is none.
func (l *Layout) Init() error {
	if err := os.MkdirAll(filepath.Join(l.Root, "blobs", "sha256"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(l.Root, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(l.Root, "index.json")); errors.Is(err, os.ErrNotExist) {
		return l.WriteIndex(Index{SchemaVersion: 2, MediaType: MediaTypeOCIIndex, Manifests: []Descriptor{}})
	}
	return nil
}

// ReadIndex reads index.json.
func (l *Layout) ReadIndex() (Index, error) {
	var idx Index
	b, err := os.ReadFile(filepath.Join(l.Root, "index.json"))
	if err != nil {
		return idx, err
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return idx, fmt.Errorf("index.json: %w", err)
	}
	return idx, nil
}

// WriteIndex replaces index.json.
func (l *Layout) WriteIndex(idx Index) error {
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(l.Root, "index.json"), b)
}

// BlobPath is where a blob lives. The digest must be valid: it comes from
// the network and from package files.
func (l *Layout) BlobPath(digest string) (string, error) {
	if !ValidDigest(digest) {
		return "", fmt.Errorf("unsupported digest %q", digest)
	}
	return filepath.Join(l.Root, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")), nil
}

// HasBlob reports whether the blob is in the layout.
func (l *Layout) HasBlob(digest string) bool {
	p, err := l.BlobPath(digest)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// OpenBlob opens a blob.
func (l *Layout) OpenBlob(digest string) (*os.File, error) {
	p, err := l.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// ReadBlob reads a whole blob; use it for manifests and configs.
func (l *Layout) ReadBlob(digest string) ([]byte, error) {
	p, err := l.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// WriteBlob stores r as the blob digest, failing if the content doesn't
// hash to it or isn't size bytes long (size < 0 skips the length check).
func (l *Layout) WriteBlob(digest string, size int64, r io.Reader) error {
	p, err := l.BlobPath(digest)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if size >= 0 && n != size {
		return fmt.Errorf("blob %s: got %d bytes, want %d", digest, n, size)
	}
	if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != digest {
		return fmt.Errorf("blob %s: content hashes to %s", digest, got)
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// WriteBlobBytes stores b and returns its digest.
func (l *Layout) WriteBlobBytes(b []byte) (string, error) {
	d := Digest(b)
	if l.HasBlob(d) {
		return d, nil
	}
	return d, l.WriteBlob(d, int64(len(b)), strings.NewReader(string(b)))
}

// Digest is the sha256 digest of b.
func Digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// ReadManifest reads and decodes the manifest a descriptor points at.
func (l *Layout) ReadManifest(d Descriptor) (Manifest, []byte, error) {
	b, err := l.ReadBlob(d.Digest)
	if err != nil {
		return Manifest{}, nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, nil, fmt.Errorf("manifest %s: %w", d.Digest, err)
	}
	return m, b, nil
}

func writeFileAtomic(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
