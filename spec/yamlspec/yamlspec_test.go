package yamlspec

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pkar/zgap/spec"
)

const valid = `kind: ZgapPackage
metadata:
  name: demo
  version: 1.0.0
variables:
  - name: PREFIX
    required: true
  - name: PORT
    default: "8080"
components:
  - name: app
    required: true
    files:
      - source: app.conf
        target: "###ZGAP_VAR_PREFIX###/etc/app.conf"
        template: true
        mode: "0640"
    images:
      - nginx:1.27
    actions:
      after:
        - cmd: echo ok
          setVariable: STATUS
`

func TestParseValid(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if p.Metadata.Name != "demo" || len(p.Components) != 1 || p.Components[0].Files[0].Mode != "0640" {
		t.Fatalf("parsed %+v", p)
	}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b); err != nil {
		t.Fatalf("marshalled package doesn't parse: %v\n%s", err, b)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ name, from, to, want string }{
		{"kind", "kind: ZgapPackage", "kind: ZarfPackageConfig", "kind must be"},
		{"unknown field", "  version: 1.0.0", "  version: 1.0.0\n  colour: red", "field colour not found"},
		{"package name", "name: demo", "name: Demo", "metadata.name"},
		{"variable name", "name: PORT", "name: port", "variable \"port\""},
		{"relative target", `target: "###ZGAP_VAR_PREFIX###/etc/app.conf"`, "target: etc/app.conf", "must be absolute"},
		{"unquoted template target", `target: "###ZGAP_VAR_PREFIX###/etc/app.conf"`, "target: ###ZGAP_VAR_PREFIX###/etc/app.conf", "quote a value"},
		{"mode", `mode: "0640"`, `mode: "rw"`, "octal"},
		{"extract outside", `mode: "0640"`, `mode: "0640"` + "\n        extract: x/../../etc", "inside the archive"},
		{"extract dots", `mode: "0640"`, `mode: "0640"` + "\n        extract: app..v2/bin", ""},
		{"sha256s key", `mode: "0640"`, `mode: "0640"` + "\n        sha256s: {arm64: " + strings.Repeat("a", 64) + "}", "want os/arch"},
		{"sha256s value", `mode: "0640"`, `mode: "0640"` + "\n        sha256s: {linux/arm64: abc}", "not 64 lowercase hex"},
		{"sha256 and sha256s", `mode: "0640"`, `mode: "0640"` + "\n        sha256: " + strings.Repeat("a", 64) + "\n        sha256s: {linux/arm64: " + strings.Repeat("a", 64) + "}", "not both"},
		{"metadata os", "version: 1.0.0", "version: 1.0.0\n  os: Linux", "metadata.os"},
		{"setVariable", "setVariable: STATUS", "setVariable: status", "setVariable"},
		{"empty cmd", "cmd: echo ok", "cmd: ''", "without cmd"},
		{"duplicate component", "components:\n", "components:\n  - name: app\n", "declared twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(strings.Replace(valid, tc.from, tc.to, 1)))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestResolveVariables(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ResolveVariables(nil); err == nil || !strings.Contains(err.Error(), "PREFIX is required") {
		t.Fatalf("missing required variable: %v", err)
	}
	if _, err := p.ResolveVariables(map[string]string{"PREFIX": "/x", "PROT": "1"}); err == nil || !strings.Contains(err.Error(), "PROT") {
		t.Fatalf("unknown variable: %v", err)
	}
	v, err := p.ResolveVariables(map[string]string{"PREFIX": "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if v["PREFIX"] != "/x" || v["PORT"] != "8080" {
		t.Fatalf("got %v", v)
	}
	v, _ = p.ResolveVariables(map[string]string{"PREFIX": "/x", "PORT": "9"})
	if v["PORT"] != "9" {
		t.Fatalf("--set didn't override the default: %v", v)
	}
}

func TestRender(t *testing.T) {
	got := spec.Render("listen ###ZGAP_VAR_PORT### on ###ZGAP_VAR_HOST### ###OTHER###", map[string]string{"ZGAP_VAR_PORT": "80", "ZGAP_VAR_HOST": "0.0.0.0"})
	if want := "listen 80 on 0.0.0.0 ###OTHER###"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A package's zgap.json carries everything its zgap.yaml did, and reading
// it is as strict.
func TestManifestRoundTrip(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	p.Build = &spec.Build{Timestamp: "2026-01-02T03:04:05Z", Version: "v1", OS: "linux", Architecture: "arm64"}
	b, err := p.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	q, err := spec.ParseManifest(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if !reflect.DeepEqual(p, q) {
		t.Fatalf("round trip changed the package:\n%+v\n%+v", p, q)
	}
	for name, bad := range map[string]string{
		"unknown field": strings.Replace(string(b), `"kind"`, `"colour": "red", "kind"`, 1),
		"trailing data": string(b) + "{}",
		"invalid":       strings.Replace(string(b), `"ZgapPackage"`, `"Other"`, 1),
	} {
		if _, err := spec.ParseManifest([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
