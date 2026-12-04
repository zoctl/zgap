package kube

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zoctl/zgap/oci/ocitest"
)

var images = map[string]string{
	"docker.io/traefik/whoami:v1.10":   "registry.internal:5000/airgap/traefik/whoami:v1.10",
	"docker.io/library/redis:7":        "registry.internal:5000/airgap/library/redis:7",
	"quay.io/team/same:1":              "quay.io/team/same:1",
	"docker.io/library/nginx:1.27":     "registry.internal:5000/airgap/library/nginx:1.27",
	"ghcr.io/team/operator:2.0.0":      "registry.internal:5000/airgap/team/operator:2.0.0",
	"docker.io/library/unused:latest":  "registry.internal:5000/airgap/library/unused:latest",
	"docker.io/library/busybox:1.36.1": "registry.internal:5000/airgap/library/busybox:1.36.1",
}

const deployment = `# the app
apiVersion: apps/v1
kind: Deployment
metadata:
  name: whoami
spec:
  template:
    spec:
      initContainers:
        - name: wait
          image: "busybox:1.36.1" # pinned
      containers:
        - name: whoami
          image: traefik/whoami:v1.10
          args: ["--name", "web"]
        - name: cache
          image: redis:7
        - name: same
          image: quay.io/team/same:1
        - name: outside
          image: example.com/elsewhere:3
---
---
apiVersion: example.com/v1
kind: Operator
metadata:
  name: op
spec:
  operatorImage: ghcr.io/team/operator:2.0.0
  label: web
`

func TestRewriteYAML(t *testing.T) {
	out, missing, err := RewriteImages("app.yaml", []byte(deployment), images)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		`image: "registry.internal:5000/airgap/library/busybox:1.36.1" # pinned`,
		"image: registry.internal:5000/airgap/traefik/whoami:v1.10",
		"image: registry.internal:5000/airgap/library/redis:7",
		"image: quay.io/team/same:1",
		"image: example.com/elsewhere:3",
		"operatorImage: registry.internal:5000/airgap/team/operator:2.0.0",
		"label: web",
		"# the app",
		"\n---\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rewritten YAML lacks %q:\n%s", want, s)
		}
	}
	if len(missing) != 1 || missing[0] != "example.com/elsewhere:3" {
		t.Errorf("missing %v", missing)
	}
	objs, err := Objects("app.yaml", out)
	if err != nil || len(objs) != 2 || objs[1].Kind() != "Operator" {
		t.Fatalf("rewritten YAML: %v %v", objs, err)
	}

	same := "apiVersion: v1\nkind: Pod\nmetadata: {name: p}\nspec:\n    containers: [{image: 'docker.io/traefik/whoami:v1.10'}]\n"
	out, _, err = RewriteImages("p.yaml", []byte(same), map[string]string{"docker.io/traefik/whoami:v1.10": "docker.io/traefik/whoami:v1.10"})
	if err != nil || string(out) != same {
		t.Errorf("unchanged manifest was rewritten: %q %v", out, err)
	}
	if _, _, err := RewriteImages("bad.yaml", []byte("a: [b"), images); err == nil {
		t.Error("bad YAML accepted")
	}
}

func TestRewriteJSON(t *testing.T) {
	in := `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p"},"spec":{"replicas":3,"containers":[{"name":"n","image":"nginx:1.27"}]}}`
	out, missing, err := RewriteImages("pod.JSON", []byte(in), images)
	if err != nil || len(missing) != 0 {
		t.Fatal(err, missing)
	}
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"image": "registry.internal:5000/airgap/library/nginx:1.27"`) || !strings.Contains(string(out), `"replicas": 3`) {
		t.Errorf("JSON: %s", out)
	}
}

func TestObjects(t *testing.T) {
	list := `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}},{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b","namespace":"x"}}]}`
	objs, err := Objects("list.json", []byte(list))
	if err != nil || len(objs) != 2 || objs[1].Namespace() != "x" {
		t.Fatalf("List: %v %v", objs, err)
	}
	for in, want := range map[string]string{
		"- a\n":                              "not an object",
		"kind: Pod\nmetadata: {name: p}\n":   "no apiVersion",
		"apiVersion: v1\nkind: Pod\n":        "no metadata.name",
		"apiVersion: v1\nkind: Pod\nmeta: [": "",
	} {
		if _, err := Objects("x.yaml", []byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("CA"), 0o600)
	os.WriteFile(filepath.Join(dir, "token"), []byte("from-file\n"), 0o600)
	first := `apiVersion: v1
kind: Config
current-context: dev
clusters:
  - name: dev
    cluster:
      server: https://dev.test:6443/
      certificate-authority: ca.pem
contexts:
  - name: dev
    context: {cluster: dev, user: dev, namespace: apps}
  - name: prod
    context: {cluster: prod, user: prod}
users:
  - name: dev
    user:
      tokenFile: token
`
	second := `current-context: prod
clusters:
  - name: dev
    cluster: {server: https://ignored.test}
  - name: prod
    cluster:
      server: https://prod.test
      certificate-authority-data: Q0E=
      tls-server-name: api.prod
users:
  - name: prod
    user:
      exec:
        command: ./get-token
        args: [--cluster, prod]
        env: [{name: REGION, value: north}]
`
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	os.WriteFile(a, []byte(first), 0o600)
	os.WriteFile(b, []byte(second), 0o600)

	c, err := LoadConfig([]string{a, filepath.Join(dir, "missing"), b}, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != "https://dev.test:6443" || string(c.CA) != "CA" || c.Token != "from-file" || c.Namespace != "apps" {
		t.Fatalf("dev: %+v", c)
	}
	c, err = LoadConfig([]string{a, b}, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != "https://prod.test" || string(c.CA) != "CA" || c.ServerName != "api.prod" || c.Exec == nil ||
		c.Exec.Command != filepath.Join(dir, "get-token") || c.Exec.Env[0] != "REGION=north" {
		t.Fatalf("prod: %+v %+v", c, c.Exec)
	}
	for _, tc := range []struct {
		files   []string
		context string
		want    string
	}{
		{[]string{filepath.Join(dir, "missing")}, "", "no kubeconfig"},
		{[]string{a}, "nope", `no context "nope"`},
		{[]string{a}, "prod", `no cluster "prod"`},
	} {
		if _, err := LoadConfig(tc.files, tc.context); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v %s: %v", tc.files, tc.context, err)
		}
	}
}

// apiServer is a fake API server: discovery for v1, apps/v1 and, once a
// CustomResourceDefinition is applied, example.com/v1, and server-side
// apply that records what it got.
type apiServer struct {
	mu      sync.Mutex
	applied []string
	bodies  map[string]map[string]any
	crd     bool
	auth    string
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = r.Header.Get("Authorization")
	disc := map[string]string{
		"/api/v1":                       `{"resources":[{"name":"configmaps","kind":"ConfigMap","namespaced":true},{"name":"namespaces","kind":"Namespace","namespaced":false},{"name":"pods/log","kind":"Pod","namespaced":true}]}`,
		"/apis/apps/v1":                 `{"resources":[{"name":"deployments","kind":"Deployment","namespaced":true},{"name":"deployments/scale","kind":"Scale","namespaced":true}]}`,
		"/apis/apiextensions.k8s.io/v1": `{"resources":[{"name":"customresourcedefinitions","kind":"CustomResourceDefinition","namespaced":false}]}`,
	}
	if s.crd {
		disc["/apis/example.com/v1"] = `{"resources":[{"name":"widgets","kind":"Widget","namespaced":true}]}`
	}
	if r.Method == http.MethodGet {
		if b, ok := disc[r.URL.Path]; ok {
			io.WriteString(w, b)
			return
		}
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPatch || r.Header.Get("Content-Type") != "application/apply-patch+yaml" || r.URL.Query().Get("fieldManager") != "zgap" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	if strings.HasSuffix(r.URL.Path, "/conflicted") && r.URL.Query().Get("force") != "true" {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"kind":"Status","message":"Apply failed with 1 conflict"}`)
		return
	}
	if strings.Contains(r.URL.Path, "customresourcedefinitions") {
		s.crd = true
	}
	s.applied = append(s.applied, r.URL.Path)
	if s.bodies == nil {
		s.bodies = map[string]map[string]any{}
	}
	s.bodies[r.URL.Path] = body
	w.WriteHeader(http.StatusCreated)
	io.WriteString(w, "{}")
}

func TestApply(t *testing.T) {
	srv := &apiServer{}
	var log strings.Builder
	c := &Cluster{
		Config:    &Config{Server: "https://cluster.test", Namespace: "ctx-ns", Token: "secret"},
		Transport: ocitest.Transport{"cluster.test": srv},
		Wait:      -1,
		Log:       &log,
	}
	manifest := `apiVersion: v1
kind: Namespace
metadata: {name: apps}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec: {replicas: 2}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: conf, namespace: other}
data: {a: "1"}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: w}
`
	if err := c.Apply(context.Background(), "app.yaml", []byte(manifest), "apps"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/api/v1/namespaces/apps",
		"/apis/apps/v1/namespaces/apps/deployments/web",
		"/api/v1/namespaces/other/configmaps/conf",
		"/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets.example.com",
		"/apis/example.com/v1/namespaces/apps/widgets/w",
	}
	if strings.Join(srv.applied, "\n") != strings.Join(want, "\n") {
		t.Fatalf("applied\n%s\nwant\n%s", strings.Join(srv.applied, "\n"), strings.Join(want, "\n"))
	}
	if srv.auth != "Bearer secret" {
		t.Errorf("auth %q", srv.auth)
	}
	if spec, _ := srv.bodies[want[1]]["spec"].(map[string]any); spec["replicas"] != float64(2) {
		t.Errorf("body %v", srv.bodies[want[1]])
	}
	if !strings.Contains(log.String(), "deployment/web in apps created") {
		t.Errorf("log %q", log.String())
	}

	if err := c.Apply(context.Background(), "cm.yaml", []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if last := srv.applied[len(srv.applied)-1]; last != "/api/v1/namespaces/ctx-ns/configmaps/c" {
		t.Errorf("context namespace: %s", last)
	}

	conflict := []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: conflicted}\n")
	if err := c.Apply(context.Background(), "c.yaml", conflict, ""); err == nil || !strings.Contains(err.Error(), "--force-conflicts") {
		t.Errorf("conflict: %v", err)
	}
	c.Force = true
	if err := c.Apply(context.Background(), "c.yaml", conflict, ""); err != nil {
		t.Errorf("forced: %v", err)
	}
	if err := c.Apply(context.Background(), "g.yaml", []byte("apiVersion: example.com/v2\nkind: Gadget\nmetadata: {name: g}\n"), ""); err == nil || !strings.Contains(err.Error(), "serves no Gadget") {
		t.Errorf("unknown kind: %v", err)
	}
}

func TestExecCredential(t *testing.T) {
	dir := t.TempDir()
	plugin := filepath.Join(dir, "plugin")
	script := "#!/bin/sh\ncase \"$KUBERNETES_EXEC_INFO\" in *ExecCredential*) ;; *) exit 1;; esac\n" +
		"echo '{\"apiVersion\":\"client.authentication.k8s.io/v1\",\"kind\":\"ExecCredential\",\"status\":{\"token\":\"'\"$TOKEN\"'\"}}'\n"
	os.WriteFile(plugin, []byte(script), 0o755)
	srv := &apiServer{}
	c := &Cluster{
		Config:    &Config{Server: "https://cluster.test", Exec: &Exec{Command: plugin, Env: []string{"TOKEN=from-plugin"}}},
		Transport: ocitest.Transport{"cluster.test": srv},
		Wait:      -1,
	}
	if err := c.Apply(context.Background(), "cm.yaml", []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if srv.auth != "Bearer from-plugin" {
		t.Fatalf("auth %q", srv.auth)
	}
	c = &Cluster{Config: &Config{Server: "https://cluster.test", Exec: &Exec{Command: filepath.Join(dir, "none"), InstallHint: "install it"}}, Transport: c.Transport}
	if err := c.Apply(context.Background(), "cm.yaml", []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\n"), ""); err == nil {
		t.Fatal("missing plugin accepted")
	}
}
