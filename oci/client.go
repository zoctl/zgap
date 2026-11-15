package oci

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Credentials returns a username and password for a registry, or ok false
// for anonymous access.
type Credentials func(registry string) (user, pass string, ok bool)

// Client talks to registries over the OCI distribution API.
type Client struct {
	HTTP        *http.Client
	Credentials Credentials
	// PlainHTTP lists registries reached over http instead of https.
	PlainHTTP map[string]bool

	mu     sync.Mutex
	tokens map[string]string // registry|repository|actions -> Authorization
}

// maxManifest bounds a manifest or index read from a registry.
const maxManifest = 8 << 20

const manifestAccept = MediaTypeOCIIndex + ", " + MediaTypeOCIManifest + ", " + MediaTypeDockerList + ", " + MediaTypeDockerManifest

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) baseURL(registry string) string {
	scheme := "https"
	if c.PlainHTTP[registry] {
		scheme = "http"
	}
	return scheme + "://" + apiHost(registry)
}

// request is one registry API call. body may be called more than once:
// the call is retried after an auth challenge.
type request struct {
	method   string
	url      string
	header   http.Header
	body     func() (io.ReadCloser, error)
	size     int64
	registry string
	repo     string
	actions  string
}

func (c *Client) do(ctx context.Context, rq request) (*http.Response, error) {
	key := rq.registry + "|" + rq.repo + "|" + rq.actions
	send := func(auth string) (*http.Response, error) {
		var body io.ReadCloser
		if rq.body != nil {
			b, err := rq.body()
			if err != nil {
				return nil, err
			}
			body = b
		}
		req, err := http.NewRequestWithContext(ctx, rq.method, rq.url, body)
		if err != nil {
			if body != nil {
				body.Close()
			}
			return nil, err
		}
		for k, v := range rq.header {
			req.Header[k] = v
		}
		if rq.body != nil {
			req.ContentLength = rq.size
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		return c.httpClient().Do(req)
	}
	c.mu.Lock()
	auth := c.tokens[key]
	c.mu.Unlock()
	resp, err := send(auth)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	drain(resp)
	auth, err = c.authorize(ctx, rq, challenge)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = map[string]string{}
	}
	c.tokens[key] = auth
	c.mu.Unlock()
	return send(auth)
}

func (c *Client) creds(registry string) (string, string, bool) {
	if c.Credentials == nil {
		return "", "", false
	}
	return c.Credentials(registry)
}

// authorize answers a WWW-Authenticate challenge with a bearer token or
// basic credentials.
func (c *Client) authorize(ctx context.Context, rq request, challenge string) (string, error) {
	scheme, params := parseChallenge(challenge)
	user, pass, haveCreds := c.creds(rq.registry)
	switch strings.ToLower(scheme) {
	case "basic":
		if !haveCreds {
			return "", fmt.Errorf("%s needs a login: no credentials for %s", rq.url, rq.registry)
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)), nil
	case "bearer":
		realm := params["realm"]
		if realm == "" {
			return "", fmt.Errorf("%s: bearer challenge without realm", rq.registry)
		}
		u, err := url.Parse(realm)
		if err != nil {
			return "", fmt.Errorf("%s: bad realm %q", rq.registry, realm)
		}
		q := u.Query()
		if s := params["service"]; s != "" {
			q.Set("service", s)
		}
		if rq.repo != "" {
			q.Set("scope", "repository:"+rq.repo+":"+rq.actions)
		} else if s := params["scope"]; s != "" {
			q.Set("scope", s)
		}
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", err
		}
		if haveCreds {
			req.SetBasicAuth(user, pass)
		}
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return "", err
		}
		defer drain(resp)
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s token: %s", rq.registry, resp.Status)
		}
		var tok struct {
			Token       string `json:"token"`
			AccessToken string `json:"access_token"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
			return "", fmt.Errorf("%s token: %w", rq.registry, err)
		}
		t := tok.Token
		if t == "" {
			t = tok.AccessToken
		}
		if t == "" {
			return "", fmt.Errorf("%s token: empty", rq.registry)
		}
		return "Bearer " + t, nil
	}
	return "", fmt.Errorf("%s: unsupported auth challenge %q", rq.registry, challenge)
}

// parseChallenge splits `Bearer realm="x",service="y"` into the scheme and
// its parameters. Quoted values may hold commas.
func parseChallenge(h string) (string, map[string]string) {
	h = strings.TrimSpace(h)
	scheme, rest, _ := strings.Cut(h, " ")
	params := map[string]string{}
	for rest != "" {
		rest = strings.TrimLeft(rest, " ,")
		k, v, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimLeft(v, " ")
		if strings.HasPrefix(v, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(v); i++ {
				if v[i] == '\\' && i+1 < len(v) {
					i++
					b.WriteByte(v[i])
					continue
				}
				if v[i] == '"' {
					break
				}
				b.WriteByte(v[i])
			}
			params[k] = b.String()
			if i < len(v) {
				i++
			}
			rest = v[i:]
		} else {
			val, after, _ := strings.Cut(v, ",")
			params[k] = strings.TrimSpace(val)
			rest = after
		}
	}
	return scheme, params
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

func statusError(what string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	msg := strings.TrimSpace(string(b))
	if msg != "" {
		return fmt.Errorf("%s: %s: %s", what, resp.Status, msg)
	}
	return fmt.Errorf("%s: %s", what, resp.Status)
}

// fetchManifest gets a manifest or index by tag or digest and checks its
// digest when asked by digest.
func (c *Client) fetchManifest(ctx context.Context, ref Reference, tagOrDigest string) ([]byte, string, error) {
	resp, err := c.do(ctx, request{
		method:   http.MethodGet,
		url:      c.baseURL(ref.Registry) + "/v2/" + ref.Repository + "/manifests/" + tagOrDigest,
		header:   http.Header{"Accept": {manifestAccept}},
		registry: ref.Registry, repo: ref.Repository, actions: "pull",
	})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", statusError(ref.Name()+":"+tagOrDigest, resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > maxManifest {
		return nil, "", fmt.Errorf("%s:%s: manifest is over %d MiB", ref.Name(), tagOrDigest, maxManifest>>20)
	}
	if strings.HasPrefix(tagOrDigest, "sha256:") && Digest(b) != tagOrDigest {
		return nil, "", fmt.Errorf("%s@%s: manifest hashes to %s", ref.Name(), tagOrDigest, Digest(b))
	}
	mt := mediaType(b)
	if mt == "" {
		mt, _, _ = strings.Cut(resp.Header.Get("Content-Type"), ";")
	}
	return b, mt, nil
}

// mediaType reads the mediaType field of a manifest, guessing for OCI
// documents that leave it out.
func mediaType(b []byte) string {
	var v struct {
		MediaType string            `json:"mediaType"`
		Manifests []json.RawMessage `json:"manifests"`
		Config    json.RawMessage   `json:"config"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	switch {
	case v.MediaType != "":
		return v.MediaType
	case v.Manifests != nil:
		return MediaTypeOCIIndex
	case v.Config != nil:
		return MediaTypeOCIManifest
	}
	return ""
}

// Pull copies an image for one platform into the layout and returns the
// descriptor of its manifest, platform set. It doesn't touch index.json.
func (c *Client) Pull(ctx context.Context, ref Reference, platform Platform, l *Layout) (Descriptor, error) {
	b, mt, err := c.fetchManifest(ctx, ref, ref.Ref())
	if err != nil {
		return Descriptor{}, err
	}
	if mt == MediaTypeOCIIndex || mt == MediaTypeDockerList {
		var idx Index
		if err := json.Unmarshal(b, &idx); err != nil {
			return Descriptor{}, fmt.Errorf("%s: index: %w", ref, err)
		}
		var pick *Descriptor
		var have []string
		best := 0
		for i, d := range idx.Manifests {
			if d.Platform == nil {
				continue
			}
			have = append(have, d.Platform.String())
			if r := platform.rank(*d.Platform); r > best {
				pick, best = &idx.Manifests[i], r
			}
		}
		if pick == nil {
			return Descriptor{}, fmt.Errorf("%s has no %s image (has %s)", ref, platform, strings.Join(have, ", "))
		}
		b, mt, err = c.fetchManifest(ctx, ref, pick.Digest)
		if err != nil {
			return Descriptor{}, err
		}
	}
	switch mt {
	case MediaTypeOCIManifest, MediaTypeDockerManifest:
	case MediaTypeDockerSchema1:
		return Descriptor{}, fmt.Errorf("%s: docker schema 1 manifests are not supported", ref)
	default:
		return Descriptor{}, fmt.Errorf("%s: unsupported manifest type %q", ref, mt)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Descriptor{}, fmt.Errorf("%s: manifest: %w", ref, err)
	}
	for _, d := range append([]Descriptor{m.Config}, m.Layers...) {
		if err := c.pullBlob(ctx, ref, d, l); err != nil {
			return Descriptor{}, err
		}
	}
	digest, err := l.WriteBlobBytes(b)
	if err != nil {
		return Descriptor{}, err
	}
	desc := Descriptor{MediaType: mt, Digest: digest, Size: int64(len(b))}
	cfg, err := l.ReadBlob(m.Config.Digest)
	if err != nil {
		return Descriptor{}, err
	}
	var p Platform
	if json.Unmarshal(cfg, &p) == nil && p.OS != "" && p.Architecture != "" {
		// A tag on a single manifest, not an index, can be any platform.
		if platform.rank(p) == 0 {
			return Descriptor{}, fmt.Errorf("%s is a %s image, not %s", ref, p, platform)
		}
		desc.Platform = &p
	} else {
		desc.Platform = &platform
	}
	return desc, nil
}

func (c *Client) pullBlob(ctx context.Context, ref Reference, d Descriptor, l *Layout) error {
	if !ValidDigest(d.Digest) {
		return fmt.Errorf("%s: unsupported blob digest %q", ref, d.Digest)
	}
	if l.HasBlob(d.Digest) {
		return nil
	}
	resp, err := c.do(ctx, request{
		method:   http.MethodGet,
		url:      c.baseURL(ref.Registry) + "/v2/" + ref.Repository + "/blobs/" + d.Digest,
		registry: ref.Registry, repo: ref.Repository, actions: "pull",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusError(ref.Name()+" blob "+d.Digest, resp)
	}
	return l.WriteBlob(d.Digest, d.Size, resp.Body)
}

// Push copies the image desc points at from the layout to dst, blobs the
// registry already has skipped.
func (c *Client) Push(ctx context.Context, l *Layout, desc Descriptor, dst Reference) error {
	m, raw, err := l.ReadManifest(desc)
	if err != nil {
		return err
	}
	for _, d := range append([]Descriptor{m.Config}, m.Layers...) {
		if err := c.pushBlob(ctx, l, d, dst); err != nil {
			return err
		}
	}
	mt := desc.MediaType
	if mt == "" {
		mt = mediaType(raw)
	}
	resp, err := c.do(ctx, request{
		method:   http.MethodPut,
		url:      c.baseURL(dst.Registry) + "/v2/" + dst.Repository + "/manifests/" + dst.Ref(),
		header:   http.Header{"Content-Type": {mt}},
		body:     func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil },
		size:     int64(len(raw)),
		registry: dst.Registry, repo: dst.Repository, actions: "pull,push",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return statusError("push "+dst.String(), resp)
	}
	return nil
}

func (c *Client) pushBlob(ctx context.Context, l *Layout, d Descriptor, dst Reference) error {
	base := c.baseURL(dst.Registry) + "/v2/" + dst.Repository
	rq := request{registry: dst.Registry, repo: dst.Repository, actions: "pull,push"}
	head := rq
	head.method, head.url = http.MethodHead, base+"/blobs/"+d.Digest
	resp, err := c.do(ctx, head)
	if err != nil {
		return err
	}
	drain(resp)
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	start := rq
	start.method, start.url = http.MethodPost, base+"/blobs/uploads/"
	resp, err = c.do(ctx, start)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusAccepted {
		defer resp.Body.Close()
		return statusError("start upload to "+dst.Name(), resp)
	}
	loc, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
	drain(resp)
	if err != nil || resp.Header.Get("Location") == "" {
		return fmt.Errorf("start upload to %s: bad Location %q", dst.Name(), resp.Header.Get("Location"))
	}
	q := loc.Query()
	q.Set("digest", d.Digest)
	loc.RawQuery = q.Encode()
	put := rq
	put.method, put.url = http.MethodPut, loc.String()
	put.header = http.Header{"Content-Type": {"application/octet-stream"}}
	put.size = d.Size
	put.body = func() (io.ReadCloser, error) { return l.OpenBlob(d.Digest) }
	resp, err = c.do(ctx, put)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return statusError("upload "+d.Digest+" to "+dst.Name(), resp)
	}
	return nil
}
