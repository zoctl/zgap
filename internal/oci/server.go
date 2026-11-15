package oci

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Server serves a layout as a read-only registry. An image pulled as
// docker.io/library/nginx:1.27 is at library/nginx:1.27 and at
// docker.io/library/nginx:1.27, so a node can use it as a mirror or by
// rewritten name.
type Server struct {
	layout    *Layout
	tags      map[string]Descriptor // repo:tag
	manifests map[string]Descriptor // digest
	repos     map[string][]string   // repo -> tags
}

// NewServer indexes the layout's index.json.
func NewServer(l *Layout) (*Server, error) {
	idx, err := l.ReadIndex()
	if err != nil {
		return nil, err
	}
	s := &Server{layout: l, tags: map[string]Descriptor{}, manifests: map[string]Descriptor{}, repos: map[string][]string{}}
	for _, d := range idx.Manifests {
		s.manifests[d.Digest] = d
		ref, err := ParseReference(d.Annotations[AnnotationRefName])
		if err != nil {
			continue
		}
		for _, repo := range []string{ref.Repository, ref.Name()} {
			if _, ok := s.repos[repo]; !ok {
				s.repos[repo] = nil
			}
			if ref.Tag == "" {
				continue
			}
			if _, dup := s.tags[repo+":"+ref.Tag]; !dup {
				s.tags[repo+":"+ref.Tag] = d
				s.repos[repo] = append(s.repos[repo], ref.Tag)
			}
		}
	}
	return s, nil
}

// Images lists repository:tag pairs the server answers for, short names
// only.
func (s *Server) Images() []string {
	var out []string
	for k := range s.tags {
		repo, _, _ := strings.Cut(k, ":")
		if !strings.Contains(strings.SplitN(repo, "/", 2)[0], ".") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		regError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "read-only registry")
		return
	}
	p := r.URL.Path
	if p == "/v2/" || p == "/v2" {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
		return
	}
	if !strings.HasPrefix(p, "/v2/") {
		http.NotFound(w, r)
		return
	}
	p = strings.TrimPrefix(p, "/v2/")
	if repo, ok := strings.CutSuffix(p, "/tags/list"); ok {
		tags, found := s.repos[repo]
		if !found {
			regError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository not in package")
			return
		}
		sorted := append([]string{}, tags...)
		sort.Strings(sorted)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": sorted})
		return
	}
	if i := strings.LastIndex(p, "/manifests/"); i > 0 {
		s.manifest(w, r, p[:i], p[i+len("/manifests/"):])
		return
	}
	if i := strings.LastIndex(p, "/blobs/"); i > 0 {
		s.blob(w, r, p[:i], p[i+len("/blobs/"):])
		return
	}
	http.NotFound(w, r)
}

func (s *Server) manifest(w http.ResponseWriter, r *http.Request, repo, ref string) {
	if _, ok := s.repos[repo]; !ok {
		regError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository not in package")
		return
	}
	var d Descriptor
	var ok bool
	if strings.HasPrefix(ref, "sha256:") {
		d, ok = s.manifests[ref]
	} else {
		d, ok = s.tags[repo+":"+ref]
	}
	if !ok {
		regError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest not in package")
		return
	}
	b, err := s.layout.ReadBlob(d.Digest)
	if err != nil {
		regError(w, http.StatusInternalServerError, "UNKNOWN", err.Error())
		return
	}
	w.Header().Set("Content-Type", d.MediaType)
	w.Header().Set("Docker-Content-Digest", d.Digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method == http.MethodGet {
		w.Write(b)
	}
}

func (s *Server) blob(w http.ResponseWriter, r *http.Request, repo, digest string) {
	if _, ok := s.repos[repo]; !ok {
		regError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository not in package")
		return
	}
	if !ValidDigest(digest) {
		regError(w, http.StatusBadRequest, "DIGEST_INVALID", "unsupported digest")
		return
	}
	f, err := s.layout.OpenBlob(digest)
	if err != nil {
		regError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob not in package")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	http.ServeContent(w, r, "", time.Time{}, f)
}

func regError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`+"\n", code, msg)
}
