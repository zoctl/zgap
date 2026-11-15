// Package ocitest has an in-memory registry and an HTTP transport that
// routes requests to handlers by host, so tests never open a listener.
package ocitest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Transport sends each request to the handler for its host.
type Transport map[string]http.Handler

// RoundTrip implements http.RoundTripper.
func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	h, ok := t[req.URL.Host]
	if !ok {
		return nil, fmt.Errorf("ocitest: no handler for host %q", req.URL.Host)
	}
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// Client is an http.Client using the transport.
func (t Transport) Client() *http.Client { return &http.Client{Transport: t} }

// Registry is a writable in-memory registry. With Token set it demands a
// bearer token from realm https://auth.test/token, which Auth serves.
type Registry struct {
	Token string

	mu        sync.Mutex
	blobs     map[string][]byte
	manifests map[string]manifest // repo@digest and repo:tag
	uploads   int
	Requests  []string
}

type manifest struct {
	mediaType string
	body      []byte
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{blobs: map[string][]byte{}, manifests: map[string]manifest{}}
}

// Digest is the sha256 digest of b.
func Digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// AddBlob stores a blob and returns its digest.
func (r *Registry) AddBlob(b []byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := Digest(b)
	r.blobs[d] = b
	return d
}

// HasBlob reports whether the registry holds a blob.
func (r *Registry) HasBlob(d string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.blobs[d]
	return ok
}

// AddManifest stores a manifest under repo by digest and, if tag isn't
// empty, by tag.
func (r *Registry) AddManifest(repo, tag, mediaType string, body []byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := Digest(body)
	m := manifest{mediaType, body}
	r.manifests[repo+"@"+d] = m
	if tag != "" {
		r.manifests[repo+":"+tag] = m
	}
	return d
}

// Manifest returns what repo:tag or repo@digest points at.
func (r *Registry) Manifest(repo, ref string) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sep := ":"
	if strings.HasPrefix(ref, "sha256:") {
		sep = "@"
	}
	m, ok := r.manifests[repo+sep+ref]
	return m.body, ok
}

// Image is a single-layer image AddImage made.
type Image struct {
	Manifest []byte
	Digest   string
	Config   string
	Layer    string
	Files    map[string]string
}

// AddImage builds a one-layer image holding files for os/arch, stores it
// under repo by digest and returns it.
func (r *Registry) AddImage(repo, os, arch string, files map[string]string) Image {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	diffID := Digest(tb.Bytes())
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(tb.Bytes())
	zw.Close()
	layer := r.AddBlob(gz.Bytes())
	cfg, _ := json.Marshal(map[string]any{
		"os": os, "architecture": arch,
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{diffID}},
		"config": map[string]any{},
	})
	cfgDigest := r.AddBlob(cfg)
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cfgDigest, "size": len(cfg)},
		"layers":        []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": layer, "size": gz.Len()}},
	})
	d := r.AddManifest(repo, "", "application/vnd.oci.image.manifest.v1+json", m)
	return Image{Manifest: m, Digest: d, Config: cfgDigest, Layer: layer, Files: files}
}

// AddIndex stores an index of images under repo:tag, each entry labelled
// with the platform from platforms (os/arch[/variant]).
func (r *Registry) AddIndex(repo, tag string, imgs []Image, platforms []string) string {
	var ms []any
	for i, img := range imgs {
		parts := strings.SplitN(platforms[i], "/", 3)
		plat := map[string]string{"os": parts[0], "architecture": parts[1]}
		if len(parts) == 3 {
			plat["variant"] = parts[2]
		}
		ms = append(ms, map[string]any{
			"mediaType": "application/vnd.oci.image.manifest.v1+json",
			"digest":    img.Digest, "size": len(img.Manifest),
			"platform": plat,
		})
	}
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": ms})
	return r.AddManifest(repo, tag, "application/vnd.oci.image.index.v1+json", b)
}

// Auth serves bearer tokens for Token.
func (r *Registry) Auth() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("scope") == "" {
			http.Error(w, "no scope", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"token": r.Token})
	})
}

func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.Requests = append(r.Requests, req.Method+" "+req.URL.Path)
	r.mu.Unlock()
	if r.Token != "" && req.Header.Get("Authorization") != "Bearer "+r.Token {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.test/token",service="registry.test",scope="repository:x:pull"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	p := strings.TrimPrefix(req.URL.Path, "/v2/")
	switch {
	case req.URL.Path == "/v2/":
		w.WriteHeader(http.StatusOK)
	case strings.HasSuffix(p, "/blobs/uploads/") && req.Method == http.MethodPost:
		repo := strings.TrimSuffix(p, "/blobs/uploads/")
		r.mu.Lock()
		r.uploads++
		n := r.uploads
		r.mu.Unlock()
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/%d?state=x", repo, n))
		w.WriteHeader(http.StatusAccepted)
	case strings.Contains(p, "/blobs/uploads/") && req.Method == http.MethodPut:
		b, _ := io.ReadAll(req.Body)
		want := req.URL.Query().Get("digest")
		if Digest(b) != want || req.URL.Query().Get("state") != "x" {
			http.Error(w, "digest mismatch", http.StatusBadRequest)
			return
		}
		r.AddBlob(b)
		w.WriteHeader(http.StatusCreated)
	case strings.Contains(p, "/blobs/"):
		d := p[strings.LastIndex(p, "/blobs/")+len("/blobs/"):]
		r.mu.Lock()
		b, ok := r.blobs[d]
		r.mu.Unlock()
		if !ok {
			http.Error(w, "blob unknown", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		if req.Method == http.MethodGet {
			w.Write(b)
		}
	case strings.Contains(p, "/manifests/"):
		i := strings.LastIndex(p, "/manifests/")
		repo, ref := p[:i], p[i+len("/manifests/"):]
		if req.Method == http.MethodPut {
			b, _ := io.ReadAll(req.Body)
			tag := ref
			if strings.HasPrefix(ref, "sha256:") {
				tag = ""
			}
			r.AddManifest(repo, tag, req.Header.Get("Content-Type"), b)
			w.WriteHeader(http.StatusCreated)
			return
		}
		sep := ":"
		if strings.HasPrefix(ref, "sha256:") {
			sep = "@"
		}
		r.mu.Lock()
		m, ok := r.manifests[repo+sep+ref]
		r.mu.Unlock()
		if !ok {
			http.Error(w, "manifest unknown", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", m.mediaType)
		w.Write(m.body)
	default:
		http.NotFound(w, req)
	}
}
