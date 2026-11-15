// Package oci pulls and pushes container images with the OCI distribution
// API, keeps them in an OCI image layout, serves that layout as a read-only
// registry and writes archives that docker, podman and ctr can load.
package oci

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Media types zgap understands.
const (
	MediaTypeOCIIndex        = "application/vnd.oci.image.index.v1+json"
	MediaTypeOCIManifest     = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeDockerList      = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaTypeDockerManifest  = "application/vnd.docker.distribution.manifest.v2+json"
	MediaTypeDockerSchema1   = "application/vnd.docker.distribution.manifest.v1+prettyjws"
	AnnotationRefName        = "org.opencontainers.image.ref.name"
	AnnotationContainerdName = "io.containerd.image.name"
)

// DockerHub is the registry used for names without a registry host.
const DockerHub = "docker.io"

var (
	repoRE   = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// Reference is a parsed image name such as docker.io/library/nginx:1.27.
type Reference struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
}

// ParseReference parses an image reference the way docker does: a first
// component with a dot, a colon or "localhost" is a registry, anything else
// is on Docker Hub, and single names there live under library/. Without a
// tag or digest the tag is latest.
func ParseReference(s string) (Reference, error) {
	var r Reference
	rest := s
	if i := strings.Index(rest, "@"); i >= 0 {
		r.Digest = rest[i+1:]
		rest = rest[:i]
		if !digestRE.MatchString(r.Digest) {
			return Reference{}, fmt.Errorf("image %q: digest must be sha256:<64 hex>", s)
		}
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 && !strings.Contains(rest[i:], "/") {
		r.Tag = rest[i+1:]
		rest = rest[:i]
		if !tagRE.MatchString(r.Tag) {
			return Reference{}, fmt.Errorf("image %q: bad tag %q", s, r.Tag)
		}
	}
	if i := strings.Index(rest, "/"); i >= 0 {
		first := rest[:i]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			r.Registry = first
			rest = rest[i+1:]
		}
	}
	if r.Registry == "" || r.Registry == "index.docker.io" || r.Registry == "registry-1.docker.io" {
		r.Registry = DockerHub
	}
	if r.Registry == DockerHub && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	if !repoRE.MatchString(rest) {
		return Reference{}, fmt.Errorf("image %q: bad repository %q", s, rest)
	}
	r.Repository = rest
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	return r, nil
}

// Name is registry/repository.
func (r Reference) Name() string { return r.Registry + "/" + r.Repository }

// String is the full reference, registry included.
func (r Reference) String() string {
	s := r.Name()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Ref is what goes after /manifests/: the digest when there is one.
func (r Reference) Ref() string {
	if r.Digest != "" {
		return r.Digest
	}
	return r.Tag
}

// apiHost is the host serving the registry API for a registry name.
func apiHost(registry string) string {
	if registry == DockerHub {
		return "registry-1.docker.io"
	}
	return registry
}

// ValidDigest reports whether d is a sha256 digest zgap can store.
func ValidDigest(d string) bool { return digestRE.MatchString(d) }

// Platform is an image platform such as linux/arm64.
type Platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}

// ParsePlatform parses os/arch[/variant].
func ParsePlatform(s string) (Platform, error) {
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
		return Platform{}, fmt.Errorf("platform %q: want os/arch[/variant]", s)
	}
	p := Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) == 3 {
		p.Variant = parts[2]
	}
	return p, nil
}

func (p Platform) String() string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// normalize fills in the variant the way containerd does: arm without one
// is arm/v7, arm64 is arm64/v8.
func (p Platform) normalize() Platform {
	switch {
	case p.Architecture == "arm" && p.Variant == "":
		p.Variant = "v7"
	case p.Architecture == "arm64" && p.Variant == "":
		p.Variant = "v8"
	}
	return p
}

// rank is how well an image built for have suits a machine that is p: 0
// if it doesn't run there, higher is better. An exact match beats an
// older arm variant, which an arm machine still runs (v7 takes v6, then
// v5), as containerd picks them.
func (p Platform) rank(have Platform) int {
	p, have = p.normalize(), have.normalize()
	if p.OS != have.OS || p.Architecture != have.Architecture {
		return 0
	}
	if p.Variant == have.Variant {
		return 100
	}
	if p.Architecture == "arm" {
		want, err1 := strconv.Atoi(strings.TrimPrefix(p.Variant, "v"))
		got, err2 := strconv.Atoi(strings.TrimPrefix(have.Variant, "v"))
		if err1 == nil && err2 == nil && got > 0 && got < want {
			return got
		}
	}
	return 0
}
