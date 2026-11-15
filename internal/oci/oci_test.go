package oci

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkar/zgap/internal/oci/ocitest"
)

func TestParseReference(t *testing.T) {
	d := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ in, want, repo, ref string }{
		{"nginx", "docker.io/library/nginx:latest", "library/nginx", "latest"},
		{"nginx:1.27", "docker.io/library/nginx:1.27", "library/nginx", "1.27"},
		{"grafana/grafana:11.0.0", "docker.io/grafana/grafana:11.0.0", "grafana/grafana", "11.0.0"},
		{"index.docker.io/library/redis", "docker.io/library/redis:latest", "library/redis", "latest"},
		{"ghcr.io/org/app:v1", "ghcr.io/org/app:v1", "org/app", "v1"},
		{"localhost:5000/app", "localhost:5000/app:latest", "app", "latest"},
		{"localhost/app:2", "localhost/app:2", "app", "2"},
		{"registry.k8s.io/pause@" + d, "registry.k8s.io/pause@" + d, "pause", d},
		{"quay.io/a/b/c:1@" + d, "quay.io/a/b/c:1@" + d, "a/b/c", d},
	} {
		r, err := ParseReference(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if r.String() != tc.want || r.Repository != tc.repo || r.Ref() != tc.ref {
			t.Errorf("%s: got %s repo %s ref %s, want %s repo %s ref %s", tc.in, r, r.Repository, r.Ref(), tc.want, tc.repo, tc.ref)
		}
	}
	for _, bad := range []string{"", "Nginx", "nginx:", "nginx@sha256:abc", "a//b", "nginx:bad tag", "-x"} {
		if _, err := ParseReference(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestParseChallenge(t *testing.T) {
	s, p := parseChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull,push"`)
	if s != "Bearer" || p["realm"] != "https://auth.docker.io/token" || p["service"] != "registry.docker.io" || p["scope"] != "repository:library/nginx:pull,push" {
		t.Fatalf("got %s %v", s, p)
	}
	s, p = parseChallenge(`Basic realm=registry`)
	if s != "Basic" || p["realm"] != "registry" {
		t.Fatalf("got %s %v", s, p)
	}
}

type fixture struct {
	reg      *ocitest.Registry
	amd, arm ocitest.Image
	client   *Client
	layout   *Layout
	tr       ocitest.Transport
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{reg: ocitest.NewRegistry()}
	f.reg.Token = "secret-token"
	f.amd = f.reg.AddImage("library/app", "linux", "amd64", map[string]string{"bin/app": "amd64"})
	f.arm = f.reg.AddImage("library/app", "linux", "arm64", map[string]string{"bin/app": "arm64"})
	f.reg.AddIndex("library/app", "1.0", []ocitest.Image{f.amd, f.arm}, []string{"linux/amd64", "linux/arm64"})
	f.tr = ocitest.Transport{"registry-1.docker.io": f.reg, "auth.test": f.reg.Auth()}
	f.client = &Client{HTTP: f.tr.Client()}
	f.layout = &Layout{Root: t.TempDir()}
	if err := f.layout.Init(); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPullPicksPlatformThroughBearerAuth(t *testing.T) {
	f := newFixture(t)
	ref, _ := ParseReference("app:1.0")
	d, err := f.client.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "arm64"}, f.layout)
	if err != nil {
		t.Fatal(err)
	}
	if d.Digest != f.arm.Digest || d.Platform == nil || d.Platform.Architecture != "arm64" {
		t.Fatalf("got %+v, want the arm64 manifest %s", d, f.arm.Digest)
	}
	for _, b := range []string{f.arm.Digest, f.arm.Config, f.arm.Layer} {
		if !f.layout.HasBlob(b) {
			t.Errorf("layout lacks %s", b)
		}
	}
	if f.layout.HasBlob(f.amd.Layer) {
		t.Error("pulled the amd64 layer too")
	}

	if _, err := f.client.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "riscv64"}, f.layout); err == nil || !strings.Contains(err.Error(), "linux/amd64, linux/arm64") {
		t.Fatalf("missing platform: %v", err)
	}
}

func TestPullByDigestChecksManifest(t *testing.T) {
	f := newFixture(t)
	ref, _ := ParseReference("app@" + f.amd.Digest)
	d, err := f.client.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, f.layout)
	if err != nil || d.Digest != f.amd.Digest {
		t.Fatalf("got %+v, %v", d, err)
	}
	ref, _ = ParseReference("app@sha256:" + strings.Repeat("0", 64))
	if _, err := f.client.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, f.layout); err == nil {
		t.Fatal("pulled a digest the registry doesn't have")
	}
}

func TestWriteBlobChecksContent(t *testing.T) {
	l := &Layout{Root: t.TempDir()}
	l.Init()
	if err := l.WriteBlob(Digest([]byte("a")), 1, strings.NewReader("b")); err == nil {
		t.Fatal("stored content under the wrong digest")
	}
	if err := l.WriteBlob("sha256:../../etc/passwd", -1, strings.NewReader("x")); err == nil {
		t.Fatal("accepted a path as a digest")
	}
	if err := l.WriteBlob(Digest([]byte("a")), 1, strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
}

// pulled returns a layout holding app:1.0 for amd64 with its index entry.
func pulled(t *testing.T) (*fixture, Descriptor) {
	f := newFixture(t)
	ref, _ := ParseReference("app:1.0")
	d, err := f.client.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, f.layout)
	if err != nil {
		t.Fatal(err)
	}
	d.Annotations = map[string]string{AnnotationRefName: ref.String()}
	if err := f.layout.WriteIndex(Index{SchemaVersion: 2, MediaType: MediaTypeOCIIndex, Manifests: []Descriptor{d}}); err != nil {
		t.Fatal(err)
	}
	return f, d
}

func TestPushSkipsBlobsTheRegistryHas(t *testing.T) {
	f, d := pulled(t)
	dst := ocitest.NewRegistry()
	dst.Token = "push-token"
	tr := ocitest.Transport{"mirror.test:5000": dst, "auth.test": dst.Auth()}
	c := &Client{HTTP: tr.Client()}
	to := Reference{Registry: "mirror.test:5000", Repository: "edge/library/app", Tag: "1.0"}
	if err := c.Push(context.Background(), f.layout, d, to); err != nil {
		t.Fatal(err)
	}
	if b, ok := dst.Manifest("edge/library/app", "1.0"); !ok || Digest(b) != f.amd.Digest {
		t.Fatal("manifest not pushed by tag")
	}
	if !dst.HasBlob(f.amd.Layer) || !dst.HasBlob(f.amd.Config) {
		t.Fatal("blobs not pushed")
	}
	dst.Requests = nil
	if err := c.Push(context.Background(), f.layout, d, to); err != nil {
		t.Fatal(err)
	}
	for _, r := range dst.Requests {
		if strings.HasPrefix(r, "POST") {
			t.Fatalf("second push uploaded again: %v", dst.Requests)
		}
	}
}

func TestServerServesWhatClientPulls(t *testing.T) {
	f, d := pulled(t)
	s, err := NewServer(f.layout)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Images(); len(got) != 1 || got[0] != "library/app:1.0" {
		t.Fatalf("Images() = %v", got)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	if rec := get("GET", "/v2/"); rec.Code != 200 || rec.Header().Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("/v2/: %d %v", rec.Code, rec.Header())
	}
	for _, p := range []string{"/v2/library/app/manifests/1.0", "/v2/docker.io/library/app/manifests/1.0", "/v2/library/app/manifests/" + d.Digest} {
		rec := get("GET", p)
		if rec.Code != 200 || Digest(rec.Body.Bytes()) != d.Digest || rec.Header().Get("Content-Type") != MediaTypeOCIManifest {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	if rec := get("HEAD", "/v2/library/app/manifests/1.0"); rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Docker-Content-Digest") != d.Digest {
		t.Fatalf("HEAD manifest: %d %d", rec.Code, rec.Body.Len())
	}
	if rec := get("GET", "/v2/library/app/blobs/"+f.amd.Layer); rec.Code != 200 || Digest(rec.Body.Bytes()) != f.amd.Layer {
		t.Fatalf("blob: %d", rec.Code)
	}
	for p, code := range map[string]int{
		"/v2/library/other/manifests/1.0":      404,
		"/v2/library/app/manifests/2.0":        404,
		"/v2/library/app/blobs/sha256:../../x": 400,
		"/v2/library/app/blobs/" + f.arm.Layer: 404,
	} {
		if rec := get("GET", p); rec.Code != code {
			t.Errorf("%s: %d, want %d", p, rec.Code, code)
		}
	}
	if rec := get("PUT", "/v2/library/app/manifests/1.0"); rec.Code != 405 {
		t.Errorf("PUT: %d", rec.Code)
	}
	var tags struct{ Tags []string }
	json.Unmarshal(get("GET", "/v2/library/app/tags/list").Body.Bytes(), &tags)
	if len(tags.Tags) != 1 || tags.Tags[0] != "1.0" {
		t.Errorf("tags: %v", tags)
	}

	// The client pulls from the server like from any registry.
	c := &Client{HTTP: ocitest.Transport{"package.test": s}.Client(), PlainHTTP: map[string]bool{"package.test": true}}
	ref, _ := ParseReference("package.test/library/app:1.0")
	l := &Layout{Root: t.TempDir()}
	l.Init()
	got, err := c.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, l)
	if err != nil || got.Digest != d.Digest {
		t.Fatalf("pull from server: %+v %v", got, err)
	}
}

func TestWriteArchiveIsOCIAndDocker(t *testing.T) {
	f, d := pulled(t)
	var buf bytes.Buffer
	if err := WriteArchive(&buf, f.layout, []string{"docker.io/library/app:1.0"}); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = b
	}
	for _, n := range []string{"oci-layout", "index.json", "manifest.json", blobName(d.Digest), blobName(f.amd.Config), blobName(f.amd.Layer)} {
		if _, ok := files[n]; !ok {
			t.Errorf("archive lacks %s", n)
		}
	}
	var docker []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	if err := json.Unmarshal(files["manifest.json"], &docker); err != nil {
		t.Fatal(err)
	}
	if len(docker) != 1 || docker[0].RepoTags[0] != "docker.io/library/app:1.0" || docker[0].Config != blobName(f.amd.Config) || docker[0].Layers[0] != blobName(f.amd.Layer) {
		t.Fatalf("manifest.json: %s", files["manifest.json"])
	}
	var idx Index
	json.Unmarshal(files["index.json"], &idx)
	if len(idx.Manifests) != 1 || idx.Manifests[0].Annotations[AnnotationContainerdName] != "docker.io/library/app:1.0" || idx.Manifests[0].Platform == nil {
		t.Fatalf("index.json: %s", files["index.json"])
	}
	if err := WriteArchive(io.Discard, f.layout, []string{"docker.io/library/missing:1"}); err == nil {
		t.Fatal("archived an image the layout lacks")
	}
}

func TestDockerConfigFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	auth := base64.StdEncoding.EncodeToString([]byte("me:pa:ss"))
	os.WriteFile(file, []byte(`{"auths":{"https://index.docker.io/v1/":{"auth":"`+auth+`"},"ghcr.io":{"username":"u","password":"p"}}}`), 0o600)
	creds := DockerConfigFile(file)
	if u, p, ok := creds(DockerHub); !ok || u != "me" || p != "pa:ss" {
		t.Errorf("docker hub: %q %q %v", u, p, ok)
	}
	if u, p, ok := creds("ghcr.io"); !ok || u != "u" || p != "p" {
		t.Errorf("ghcr: %q %q %v", u, p, ok)
	}
	if _, _, ok := creds("quay.io"); ok {
		t.Error("quay.io has no entry")
	}
	t.Setenv("ZGAP_REGISTRY_USERNAME", "env")
	t.Setenv("ZGAP_REGISTRY_PASSWORD", "envpass")
	env := Env("mirror:5000", creds)
	if u, _, _ := env("mirror:5000"); u != "env" {
		t.Errorf("env creds not used for the destination: %q", u)
	}
	if u, _, _ := env("ghcr.io"); u != "u" {
		t.Errorf("env creds leaked to another registry: %q", u)
	}
}

func TestBasicAuth(t *testing.T) {
	reg := ocitest.NewRegistry()
	img := reg.AddImage("app", "linux", "amd64", map[string]string{"a": "b"})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "p" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reg.ServeHTTP(w, r)
	})
	c := &Client{HTTP: ocitest.Transport{"basic.test": h}.Client(), Credentials: func(string) (string, string, bool) { return "u", "p", true }}
	l := &Layout{Root: t.TempDir()}
	l.Init()
	ref, _ := ParseReference("basic.test/app@" + img.Digest)
	if _, err := c.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, l); err != nil {
		t.Fatal(err)
	}
	c.Credentials = nil
	c.tokens = nil
	if _, err := c.Pull(context.Background(), ref, Platform{OS: "linux", Architecture: "amd64"}, &Layout{Root: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "needs a login") {
		t.Fatalf("anonymous pull from a basic-auth registry: %v", err)
	}
}
