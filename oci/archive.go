package oci

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// WriteArchive writes the images as one tar that is both an OCI image
// layout (index.json, for ctr and podman) and a docker save archive
// (manifest.json, for docker load), the same shape docker save writes
// since Docker 25. refs are ref.name annotations in the layout's index.
func WriteArchive(w io.Writer, l *Layout, refs []string) error {
	idx, err := l.ReadIndex()
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	written := map[string]bool{}
	out := Index{SchemaVersion: 2, MediaType: MediaTypeOCIIndex}
	type dockerEntry struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	var docker []dockerEntry
	for _, ref := range refs {
		d, ok := idx.Find(ref)
		if !ok {
			return fmt.Errorf("image %s is not in the package", ref)
		}
		m, _, err := l.ReadManifest(d)
		if err != nil {
			return err
		}
		entry := dockerEntry{Config: blobName(m.Config.Digest)}
		if r, err := ParseReference(ref); err == nil && r.Tag != "" {
			entry.RepoTags = []string{r.Name() + ":" + r.Tag}
		}
		for _, b := range append([]Descriptor{d, m.Config}, m.Layers...) {
			if written[b.Digest] {
				continue
			}
			if err := writeBlobEntry(tw, l, b.Digest); err != nil {
				return err
			}
			written[b.Digest] = true
		}
		for _, layer := range m.Layers {
			entry.Layers = append(entry.Layers, blobName(layer.Digest))
		}
		docker = append(docker, entry)
		ann := map[string]string{AnnotationRefName: ref, AnnotationContainerdName: ref}
		out.Manifests = append(out.Manifests, Descriptor{MediaType: d.MediaType, Digest: d.Digest, Size: d.Size, Annotations: ann, Platform: d.Platform})
	}
	idxJSON, err := json.Marshal(out)
	if err != nil {
		return err
	}
	dockerJSON, err := json.Marshal(docker)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{
		{"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)},
		{"index.json", idxJSON},
		{"manifest.json", dockerJSON},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.b)), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write(f.b); err != nil {
			return err
		}
	}
	return tw.Close()
}

func blobName(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
}

func writeBlobEntry(tw *tar.Writer, l *Layout, digest string) error {
	f, err := l.OpenBlob(digest)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: blobName(digest), Mode: 0o644, Size: st.Size(), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}
