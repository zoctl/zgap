package yamlspec

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zoctl/zgap/spec"
)

const valid = `zgap: 1
name: demo
version: 1.0.0
vars:
  PREFIX:
  PORT: "8080"
  EMPTY: ""
  MODE: {default: fast, description: how hard to try}
components:
  - name: app
    images: [nginx:1.27]
    files:
      - from: https://example.com/app-${ZGAP_VERSION}-${ZGAP_OS}-${ZGAP_ARCH}.tar.gz
        sha256: {linux/arm64: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}
        extract: app/bin/app
        to: ${PREFIX}/bin/app
      - from: app.conf
        to: ${PREFIX}/etc/app.conf
        template: true
        mode: "0640"
      - from: k8s
        to: /var/lib/manifests
        images: true
    manifests:
      - from: deploy.yaml
        template: true
        namespace: apps
      - from: https://example.com/crds.yaml
        sha256: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    before: [echo before]
    after:
      - run: hostname
        save: HOST
      - run: echo $HOST
        dir: ${PREFIX}
    rollback: [echo undo]
  - name: docs
    optional: true
    files:
      - from: docs
        to: /srv/${HOST}/docs
`

func TestParseValid(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if m := p.Components[0].Manifests; len(m) != 2 || m[0].Namespace != "apps" || !m[0].Template || len(m[1].SHA256) != 1 || !p.Components[0].Files[2].Images {
		t.Fatalf("manifests: %+v", m)
	}
	if !p.Vars["PREFIX"].Required || p.Vars["PORT"].Default != "8080" || p.Vars["EMPTY"] != (spec.Var{}) || p.Vars["MODE"].Description == "" {
		t.Fatalf("vars: %+v", p.Vars)
	}
	c := p.Components[0]
	if c.Before[0].Run != "echo before" || c.After[0].Save != "HOST" || c.Files[1].Mode != "0640" || !p.Components[1].Optional {
		t.Fatalf("parsed %+v", p)
	}
	if sum, ok := c.Files[0].SHA256.For("linux", "arm64"); !ok || len(sum) != 64 {
		t.Fatalf("sha256: %v", c.Files[0].SHA256)
	}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, short := range []string{"PREFIX: null", "PORT: \"8080\"", "- echo before", "- echo undo"} {
		if !strings.Contains(string(b), short) {
			t.Errorf("marshalled without %q:\n%s", short, b)
		}
	}
	q, err := Parse(b)
	if err != nil {
		t.Fatalf("marshalled package doesn't parse: %v\n%s", err, b)
	}
	if !reflect.DeepEqual(p, q) {
		t.Fatalf("YAML round trip changed the package:\n%s", b)
	}
}

func TestParseSingleSum(t *testing.T) {
	sum := strings.Repeat("b", 64)
	p, err := Parse([]byte(strings.Replace(valid, "{linux/arm64: "+strings.Repeat("a", 64)+"}", sum, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := p.Components[0].Files[0].SHA256.For("darwin", "amd64"); !ok || got != sum {
		t.Fatalf("one sum for every platform: %v", p.Components[0].Files[0].SHA256)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ name, from, to, want string }{
		{"format", "zgap: 1", "zgap: 2", "reads zgap: 1"},
		{"no format", "zgap: 1\n", "", "reads zgap: 1"},
		{"zarf", "zgap: 1\n", "kind: ZarfPackageConfig\n", "field kind not found"},
		{"unknown field", "version: 1.0.0", "version: 1.0.0\ncolour: red", "field colour not found"},
		{"unknown var field", "description: how hard", "colour: how hard", "field colour not found"},
		{"unknown action field", "save: HOST", "keep: HOST", "field keep not found"},
		{"package name", "name: demo", "name: Demo", "name \"Demo\""},
		{"var name", "PORT:", "port:", `"port": use uppercase`},
		{"reserved var", "PORT:", "PATH:", "replace the shell's own PATH"},
		{"zgap var", "PORT:", "ZGAP_PORT:", "zgap's own"},
		{"required with default", "MODE: {default: fast,", "MODE: {required: true, default: fast,", "can't be required"},
		{"to typo", "to: ${PREFIX}/bin/app", "to: ${PERFIX}/bin/app", "${PERFIX}: no such var"},
		{"dir typo", "dir: ${PREFIX}", "dir: ${PREFX}", "dir: ${PREFX}: no such var"},
		{"from uses a deploy var", "app-${ZGAP_VERSION}", "app-${PORT}", "read when the package is made"},
		{"relative to", "to: ${PREFIX}/etc/app.conf", "to: etc/app.conf", "must be absolute"},
		{"mode", `mode: "0640"`, `mode: "rw"`, "octal"},
		{"extract outside", "extract: app/bin/app", "extract: x/../../etc", "inside the archive"},
		{"extract dots", "extract: app/bin/app", "extract: app..v2/bin", ""},
		{"sum key", "{linux/arm64: ", "{arm64: ", "want os/arch"},
		{"sum value", "{linux/arm64: " + strings.Repeat("a", 64), "{linux/arm64: abc", "not 64 lowercase hex"},
		{"save", "save: HOST", "save: host", "save:"},
		{"empty run", "[echo before]", "['']", "runs nothing"},
		{"duplicate component", "components:\n", "components:\n  - name: app\n", "declared twice"},
		{"manifest from", "- from: deploy.yaml", "- extract: deploy.yaml", "from is required"},
		{"manifest namespace", "namespace: apps", "namespace: Apps", `namespace "Apps"`},
		{"manifest namespace var", "namespace: apps", "namespace: ${NS}", "${NS}: no such var"},
		{"manifest namespace from var", "namespace: apps", "namespace: ${PREFIX}", ""},
		{"manifest sum", "sha256: bbbb", "sha256: abc", "not 64 lowercase hex"},
		{"manifest to", "namespace: apps", "to: /x", "field to not found"},
		{"literal", "to: ${PREFIX}/bin/app", "to: ${PREFIX}/$${NOT_A_VAR}/app", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(valid, tc.from) {
				t.Fatalf("valid has no %q", tc.from)
			}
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

func TestResolveVars(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ResolveVars(nil); err == nil || !strings.Contains(err.Error(), "PREFIX is required") {
		t.Fatalf("missing required var: %v", err)
	}
	if _, err := p.ResolveVars(map[string]string{"PREFIX": "/x", "PROT": "1"}); err == nil || !strings.Contains(err.Error(), "PROT") {
		t.Fatalf("unknown var: %v", err)
	}
	v, err := p.ResolveVars(map[string]string{"PREFIX": "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if v["PREFIX"] != "/x" || v["PORT"] != "8080" || v["MODE"] != "fast" {
		t.Fatalf("got %v", v)
	}
	if e, ok := v["EMPTY"]; !ok || e != "" {
		t.Fatalf("a var with an empty default has no value: %v", v)
	}
	v, _ = p.ResolveVars(map[string]string{"PREFIX": "/x", "PORT": "9"})
	if v["PORT"] != "9" {
		t.Fatalf("--set didn't override the default: %v", v)
	}
}

func TestExpand(t *testing.T) {
	vals := map[string]string{"PORT": "80", "HOST": "0.0.0.0"}
	got, err := spec.Expand("listen ${PORT} on ${HOST} $${HOME} ${1} ${x} ${PORT:-1} $PORT ${", vals)
	if want := "listen 80 on 0.0.0.0 ${HOME} ${1} ${x} ${PORT:-1} $PORT ${"; err != nil || got != want {
		t.Fatalf("got %q %v, want %q", got, err, want)
	}
	if _, err := spec.Expand("${PORT} ${NOPE}", vals); err == nil || !strings.Contains(err.Error(), "${NOPE} has no value") {
		t.Fatalf("missing var: %v", err)
	}
	if refs := spec.Refs("${A}$${B}${C_1}${d}"); strings.Join(refs, ",") != "A,C_1" {
		t.Fatalf("refs %v", refs)
	}
}

// A package's zgap.json carries everything its zgap.yaml did, and reading
// it is as strict.
func TestManifestRoundTrip(t *testing.T) {
	p, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	p.Build = &spec.Build{Time: "2026-01-02T03:04:05Z", Zgap: "v1"}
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
		"unknown field":        strings.Replace(string(b), `"name"`, `"colour": "red", "name"`, 1),
		"unknown var field":    strings.Replace(string(b), `"description": "how hard`, `"colour": "how hard`, 1),
		"unknown action field": strings.Replace(string(b), `"save"`, `"keep"`, 1),
		"trailing data":        string(b) + "{}",
		"invalid":              strings.Replace(string(b), `"zgap": 1`, `"zgap": 7`, 1),
		"older zgap":           strings.Replace(string(b), `"zgap": 1`, `"kind": "ZgapPackage"`, 1),
	} {
		if _, err := spec.ParseManifest([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := spec.ParseManifest([]byte(strings.Replace(string(b), `"zgap": 1`, `"kind": "ZgapPackage"`, 1))); err == nil || !strings.Contains(err.Error(), "older zgap") {
		t.Errorf("older manifest: %v", err)
	}
}
