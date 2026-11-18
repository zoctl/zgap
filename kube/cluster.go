package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Cluster applies manifests to one Kubernetes cluster with server-side
// apply, as kubectl apply --server-side does. It connects on the first
// Apply, so a deploy that applies nothing never reads a kubeconfig. It is
// not safe for concurrent use.
type Cluster struct {
	// Kubeconfig lists the kubeconfig files, as $KUBECONFIG does.
	// Default KubeconfigFiles.
	Kubeconfig []string
	// Context is the kubeconfig context. Default its current-context.
	Context string
	// Config is used instead of a kubeconfig when it's set.
	Config *Config
	// FieldManager owns the fields zgap applies. Default "zgap".
	FieldManager string
	// Force takes over fields another manager owns, as kubectl's
	// --force-conflicts does, instead of failing.
	Force bool
	// Wait is how long to keep looking for a kind the cluster doesn't
	// serve yet, such as one a CustomResourceDefinition just applied
	// defines. Default 30 seconds; negative looks once.
	Wait time.Duration
	// Transport sends every request, in place of one built from the
	// config's TLS settings. Tests use it.
	Transport http.RoundTripper
	// Log gets a line per object applied.
	Log io.Writer

	cfg       *Config
	client    *http.Client
	auth      func(*http.Request)
	resources map[string][]resource // by group/version
}

type resource struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Namespaced bool   `json:"namespaced"`
}

// RewriteImages is the package's RewriteImages, so a Cluster is a
// bundle.Kube.
func (c *Cluster) RewriteImages(name string, b []byte, images map[string]string) ([]byte, []string, error) {
	return RewriteImages(name, b, images)
}

// Apply applies every object in a manifest, in order: JSON if name ends in
// .json, else YAML. Namespaced objects that name no namespace go in
// namespace, else the context's, else default.
func (c *Cluster) Apply(ctx context.Context, name string, b []byte, namespace string) error {
	objs, err := Objects(name, b)
	if err != nil {
		return err
	}
	if len(objs) == 0 {
		return nil
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	for _, o := range objs {
		if err := c.apply(ctx, o, namespace); err != nil {
			return fmt.Errorf("%s %s: %w", o.Kind(), o.Name(), err)
		}
	}
	return nil
}

func (c *Cluster) connect(ctx context.Context) error {
	if c.client != nil {
		return nil
	}
	cfg := c.Config
	if cfg == nil {
		files := c.Kubeconfig
		if len(files) == 0 {
			files = KubeconfigFiles()
		}
		var err error
		if cfg, err = LoadConfig(files, c.Context); err != nil {
			return err
		}
	}
	if _, err := url.Parse(cfg.Server); err != nil || !strings.HasPrefix(cfg.Server, "http") {
		return fmt.Errorf("cluster server %q: want an https:// URL", cfg.Server)
	}
	token, cert, key := cfg.Token, cfg.CertPEM, cfg.KeyPEM
	if cfg.Exec != nil {
		cred, err := runExec(ctx, cfg.Exec)
		if err != nil {
			return err
		}
		if cred.Token != "" {
			token = cred.Token
		}
		if cred.ClientCertificateData != "" {
			cert, key = []byte(cred.ClientCertificateData), []byte(cred.ClientKeyData)
		}
	}
	rt := c.Transport
	if rt == nil {
		tc := &tls.Config{ServerName: cfg.ServerName, InsecureSkipVerify: cfg.Insecure}
		if len(cfg.CA) > 0 {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(cfg.CA) {
				return fmt.Errorf("the cluster's certificate-authority has no PEM certificate")
			}
			tc.RootCAs = pool
		}
		if len(cert) > 0 {
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				return fmt.Errorf("client certificate: %w", err)
			}
			tc.Certificates = []tls.Certificate{pair}
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = tc
		rt = tr
	}
	switch {
	case token != "":
		c.auth = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	case cfg.Username != "":
		c.auth = func(r *http.Request) { r.SetBasicAuth(cfg.Username, cfg.Password) }
	default:
		c.auth = func(*http.Request) {}
	}
	c.cfg = cfg
	c.client = &http.Client{Transport: rt, Timeout: 2 * time.Minute}
	c.resources = map[string][]resource{}
	return nil
}

type credential struct {
	Token                 string `json:"token"`
	ClientCertificateData string `json:"clientCertificateData"`
	ClientKeyData         string `json:"clientKeyData"`
}

// runExec runs a credential plugin for a token or client certificate.
func runExec(ctx context.Context, e *Exec) (*credential, error) {
	api := e.APIVersion
	if api == "" {
		api = "client.authentication.k8s.io/v1"
	}
	info, _ := json.Marshal(map[string]any{"apiVersion": api, "kind": "ExecCredential", "spec": map[string]any{"interactive": false}})
	cmd := exec.CommandContext(ctx, e.Command, e.Args...)
	cmd.Env = append(append(os.Environ(), e.Env...), "KUBERNETES_EXEC_INFO="+string(info))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if e.InstallHint != "" && strings.Contains(err.Error(), "executable file not found") {
			msg = e.InstallHint
		}
		return nil, fmt.Errorf("credential plugin %s: %v %s", e.Command, err, msg)
	}
	var cred struct {
		Status credential `json:"status"`
	}
	if err := json.Unmarshal(out, &cred); err != nil {
		return nil, fmt.Errorf("credential plugin %s: %w", e.Command, err)
	}
	if cred.Status.Token == "" && cred.Status.ClientCertificateData == "" {
		return nil, fmt.Errorf("credential plugin %s gave no token or certificate", e.Command)
	}
	return &cred.Status, nil
}

func (c *Cluster) do(ctx context.Context, method, p string, q url.Values, ctype string, body []byte) (int, []byte, error) {
	u := c.cfg.Server + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	c.auth(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	return resp.StatusCode, b, err
}

// apiError is the message of a Kubernetes Status, else the HTTP status.
func apiError(code int, b []byte) error {
	var st struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &st) == nil && st.Message != "" {
		return fmt.Errorf("%s (%d)", st.Message, code)
	}
	return fmt.Errorf("%d %s", code, http.StatusText(code))
}

func apiPath(apiVersion string) string {
	if strings.Contains(apiVersion, "/") {
		return "/apis/" + apiVersion
	}
	return "/api/" + apiVersion
}

// discover lists what a group/version serves, or nothing if the cluster
// doesn't serve it.
func (c *Cluster) discover(ctx context.Context, apiVersion string) ([]resource, error) {
	code, b, err := c.do(ctx, http.MethodGet, apiPath(apiVersion), nil, "", nil)
	if err != nil {
		return nil, err
	}
	switch code {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("discovery of %s: %w", apiVersion, apiError(code, b))
	}
	var list struct {
		Resources []resource `json:"resources"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("discovery of %s: %w", apiVersion, err)
	}
	var out []resource
	for _, r := range list.Resources {
		if !strings.Contains(r.Name, "/") {
			out = append(out, r)
		}
	}
	return out, nil
}

// find maps a kind to its resource, looking again until Wait runs out
// when the cluster doesn't serve it yet.
func (c *Cluster) find(ctx context.Context, apiVersion, kind string) (resource, error) {
	wait := c.Wait
	if wait == 0 {
		wait = 30 * time.Second
	}
	deadline := time.Now().Add(wait)
	for first := true; ; first = false {
		list, cached := c.resources[apiVersion]
		if !cached || !first {
			var err error
			if list, err = c.discover(ctx, apiVersion); err != nil {
				return resource{}, err
			}
			c.resources[apiVersion] = list
		}
		for _, r := range list {
			if r.Kind == kind {
				return r, nil
			}
		}
		if cached && first {
			continue // stale: look again at once
		}
		if wait < 0 || time.Now().After(deadline) {
			return resource{}, fmt.Errorf("the cluster serves no %s in %s", kind, apiVersion)
		}
		select {
		case <-ctx.Done():
			return resource{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (c *Cluster) apply(ctx context.Context, o Object, namespace string) error {
	r, err := c.find(ctx, o.APIVersion(), o.Kind())
	if err != nil {
		return err
	}
	p := apiPath(o.APIVersion())
	where := ""
	if r.Namespaced {
		ns := o.Namespace()
		for _, n := range []string{namespace, c.cfg.Namespace, "default"} {
			if ns == "" {
				ns = n
			}
		}
		p += "/namespaces/" + url.PathEscape(ns)
		where = " in " + ns
	}
	p += "/" + r.Name + "/" + url.PathEscape(o.Name())
	body, err := json.Marshal(map[string]any(o))
	if err != nil {
		return err
	}
	manager := c.FieldManager
	if manager == "" {
		manager = "zgap"
	}
	q := url.Values{"fieldManager": {manager}}
	if c.Force {
		q.Set("force", "true")
	}
	code, b, err := c.do(ctx, http.MethodPatch, p, q, "application/apply-patch+yaml", body)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		if code == http.StatusConflict && !c.Force {
			return fmt.Errorf("%w; --force-conflicts takes the fields over", apiError(code, b))
		}
		return apiError(code, b)
	}
	if c.Log != nil {
		verb := "configured"
		if code == http.StatusCreated {
			verb = "created"
		}
		fmt.Fprintf(c.Log, "    %s/%s%s %s\n", strings.ToLower(o.Kind()), o.Name(), where, verb)
	}
	return nil
}
