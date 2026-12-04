//go:build unix

package bundle

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zoctl/zgap/oci"
	"github.com/zoctl/zgap/oci/ocitest"
	"github.com/zoctl/zgap/spec"
	"github.com/zoctl/zgap/target"
)

// testSpec is built in Go, not read from YAML: bundle's tests import only
// zgap and the standard library, so a module that imports bundle gets no
// YAML module in its go.sum. yamlspec's tests cover the YAML side.
func testSpec(tarSum string) *spec.Package {
	return &spec.Package{
		Zgap:    spec.Format,
		Name:    "demo",
		Version: "1.2.3",
		Vars: spec.Vars{
			"PREFIX":   {Required: true},
			"GREETING": {Default: "hello"},
		},
		Components: []spec.Component{
			{
				Name: "app",
				Files: []spec.File{
					{From: "app.conf", To: "${PREFIX}/etc/app.conf", Template: true, Mode: "0600"},
					{
						From: "https://files.test/releases/app-${ZGAP_VERSION}-${ZGAP_OS}.tar.gz",
						SHA256: spec.Sums{
							"linux/arm64":  tarSum,
							"darwin/arm64": strings.Repeat("0", 64),
						},
						Extract: "app-1.2.3/bin/app",
						To:      "${PREFIX}/bin/app",
					},
					{From: "https://files.test/releases/web-${ZGAP_ARCH}.zip", Extract: "site", To: "${PREFIX}/www"},
					{From: "assets", To: "${PREFIX}/assets", Template: true},
				},
				Images: []string{"registry.test/team/app:1.2.3"},
				Before: []spec.Action{{Run: `mkdir -p "$PREFIX" && echo before >> "$PREFIX/log"`}},
				After: []spec.Action{
					{Run: "echo world", Save: "WHO"},
					{Run: `echo "$GREETING $WHO from $ZGAP_COMPONENT on $ZGAP_OS/$ZGAP_ARCH" > "${PREFIX}/greeting"`},
				},
			},
			{Name: "extra", Optional: true, Files: []spec.File{{From: "app.conf", To: "${PREFIX}/extra.conf"}}},
			{
				Name:     "kube",
				Optional: true,
				Files:    []spec.File{{From: "k8s", To: "${PREFIX}/manifests", Images: true}, {From: "app.yaml", To: "${PREFIX}/plain.yaml"}},
				Manifests: []spec.Manifest{
					{From: "app.yaml", Template: true, Namespace: "${GREETING}"},
					{From: "k8s"},
				},
			},
			{
				Name:     "broken",
				Optional: true,
				After:    []spec.Action{{Run: "exit 3"}},
				Rollback: []spec.Action{{Run: `echo cleaned > "$PREFIX/failed"`}},
			},
		},
	}
}

type env struct {
	dir    string
	tr     ocitest.Transport
	reg    *ocitest.Registry
	tarSum string
	spec   *spec.Package
}

func tgz(t *testing.T, files map[string]string, modes map[string]int64) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		mode := modes[name]
		if mode == 0 {
			mode = 0o644
		}
		tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func zipOf(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	return buf.Bytes()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{dir: t.TempDir(), reg: ocitest.NewRegistry()}
	release := tgz(t, map[string]string{"app-1.2.3/bin/app": "#!/bin/sh\necho app\n", "app-1.2.3/README": "readme"}, map[string]int64{"app-1.2.3/bin/app": 0o755})
	e.tarSum = strings.TrimPrefix(oci.Digest(release), "sha256:")
	site := zipOf(t, map[string]string{"site/index.html": "<h1>hi</h1>", "site/css/a.css": "body{}", "other.txt": "no"})
	files := http.NewServeMux()
	files.HandleFunc("/releases/app-1.2.3-linux.tar.gz", func(w http.ResponseWriter, r *http.Request) { w.Write(release) })
	files.HandleFunc("/releases/web-arm64.zip", func(w http.ResponseWriter, r *http.Request) { w.Write(site) })
	img := e.reg.AddImage("team/app", "linux", "arm64", map[string]string{"app": "x"})
	e.reg.AddIndex("team/app", "1.2.3", []ocitest.Image{img}, []string{"linux/arm64"})
	e.tr = ocitest.Transport{"files.test": files, "registry.test": e.reg}

	e.spec = testSpec(e.tarSum)
	os.WriteFile(filepath.Join(e.dir, "app.conf"), []byte("greeting=${GREETING}\nprefix=${PREFIX}\nshell=$${HOME}\n"), 0o644)
	os.MkdirAll(filepath.Join(e.dir, "assets", "img"), 0o755)
	os.WriteFile(filepath.Join(e.dir, "assets", "img", "logo.svg"), []byte("<svg/>"), 0o644)
	os.WriteFile(filepath.Join(e.dir, "assets", "run.sh"), []byte("#!/bin/sh\necho ${ZGAP_NAME} $1 ${1}\n"), 0o755)
	os.WriteFile(filepath.Join(e.dir, "app.yaml"), []byte("kind: Pod # ${ZGAP_NAME}\nimage: registry.test/team/app:1.2.3\n"), 0o644)
	os.MkdirAll(filepath.Join(e.dir, "k8s", "sub"), 0o755)
	os.WriteFile(filepath.Join(e.dir, "k8s", "sub", "deploy.yaml"), []byte("image: registry.test/team/app:1.2.3\nimage: other:1\n"), 0o644)
	os.WriteFile(filepath.Join(e.dir, "k8s", "notes.txt"), []byte("image: registry.test/team/app:1.2.3\n"), 0o644)
	return e
}

// fakeKube rewrites by string replacement and records what it applies,
// keeping YAML out of bundle's tests; package kube tests the real one.
type fakeKube struct {
	applied []string
}

func (k *fakeKube) RewriteImages(name string, b []byte, images map[string]string) ([]byte, []string, error) {
	s := string(b)
	for from, to := range images {
		s = strings.ReplaceAll(s, "image: "+from, "image: "+to)
	}
	var missing []string
	if strings.Contains(s, "image: other:1") {
		missing = append(missing, "other:1")
	}
	return []byte(s), missing, nil
}

func (k *fakeKube) Apply(ctx context.Context, name string, b []byte, namespace string) error {
	k.applied = append(k.applied, name+"|"+namespace+"|"+string(b))
	return nil
}

func (e *env) create(t *testing.T) *Created {
	t.Helper()
	c, err := Create(context.Background(), CreateOptions{
		Spec: e.load(t), Dir: e.dir, OutDir: filepath.Join(e.dir, "out"), OS: "linux", Arch: "arm64",
		HTTP: e.tr.Client(), Images: &oci.Client{HTTP: e.tr.Client()},
		Version: "test", Now: func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCreateAndDeployLocal(t *testing.T) {
	e := newEnv(t)
	c := e.create(t)
	if filepath.Base(c.Path) != "demo-1.2.3-linux-arm64.zgap" || len(c.SHA256) != 64 {
		t.Fatalf("created %+v", c)
	}
	if entries, _ := os.ReadDir(filepath.Join(e.dir, "out")); len(entries) != 1 {
		t.Fatalf("out has %d entries, want just the package", len(entries))
	}

	p, err := ReadSpec(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Build == nil || p.Build.Time != "2026-01-02T03:04:05Z" || p.Build.Zgap != "test" || p.Arch != "arm64" || p.OS != "linux" {
		t.Fatalf("build info: %+v %s/%s", p.Build, p.OS, p.Arch)
	}
	f := p.Components[0].Files
	if f[1].Path != "components/app/files/1/app" || f[2].Path != "components/app/files/2/dir" || !f[2].Dir || !f[3].Dir {
		t.Fatalf("file paths: %+v", f)
	}

	o, err := Open(c.Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()

	prefix := filepath.Join(t.TempDir(), "root")
	var log, stdout bytes.Buffer
	err = Deploy(context.Background(), o, target.Local{}, DeployOptions{
		Set:    map[string]string{"PREFIX": prefix},
		Images: ImageDest{Load: `cat > "$PREFIX/images.tar"`},
		Log:    &log, Stdout: &stdout, Stderr: &stdout,
	})
	if err != nil {
		t.Fatalf("%v\n%s%s", err, log.String(), stdout.String())
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(prefix, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("etc/app.conf"); got != "greeting=hello\nprefix="+prefix+"\nshell=${HOME}\n" {
		t.Errorf("template: %q", got)
	}
	if st, _ := os.Stat(filepath.Join(prefix, "etc/app.conf")); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if st, _ := os.Stat(filepath.Join(prefix, "bin/app")); st.Mode().Perm() != 0o755 {
		t.Errorf("extracted binary lost its execute bit: %v", st.Mode())
	}
	if read("www/index.html") != "<h1>hi</h1>" || read("www/css/a.css") != "body{}" {
		t.Error("zip directory not deployed")
	}
	if _, err := os.Stat(filepath.Join(prefix, "www/other.txt")); err == nil {
		t.Error("deployed a file outside the extracted directory")
	}
	if read("assets/img/logo.svg") != "<svg/>" || read("assets/run.sh") != "#!/bin/sh\necho demo $1 ${1}\n" {
		t.Error("local template directory not deployed")
	}
	if st, _ := os.Stat(filepath.Join(prefix, "assets/run.sh")); st.Mode().Perm()&0o100 == 0 {
		t.Error("directory file lost its execute bit")
	}
	if read("log") != "before\n" || read("greeting") != "hello world from app on linux/arm64\n" {
		t.Errorf("actions: log %q greeting %q", read("log"), read("greeting"))
	}
	if _, err := os.Stat(filepath.Join(prefix, "extra.conf")); err == nil {
		t.Error("deployed a component that isn't default")
	}
	if !strings.Contains(read("images.tar"), "manifest.json") {
		t.Error("image archive not loaded")
	}
}

func TestDeployPushesToRegistry(t *testing.T) {
	e := newEnv(t)
	o, err := Open(e.create(t).Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	mirror := ocitest.NewRegistry()
	dest, err := ParseImageDest("http://mirror.test:5000/airgap")
	if err != nil {
		t.Fatal(err)
	}
	prefix := t.TempDir()
	err = Deploy(context.Background(), o, target.Local{}, DeployOptions{
		Set:      map[string]string{"PREFIX": prefix},
		Images:   dest,
		Registry: &oci.Client{HTTP: ocitest.Transport{"mirror.test:5000": mirror}.Client(), PlainHTTP: map[string]bool{"mirror.test:5000": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mirror.Manifest("airgap/team/app", "1.2.3"); !ok {
		t.Fatal("image not pushed under the prefix")
	}
}

func TestDeploySelectionAndFailures(t *testing.T) {
	e := newEnv(t)
	o, err := Open(e.create(t).Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	prefix := t.TempDir()
	opts := DeployOptions{Set: map[string]string{"PREFIX": prefix}, Images: ImageDest{Load: "cat > /dev/null"}}

	if err := Deploy(context.Background(), o, target.Local{}, DeployOptions{Set: opts.Set}); err == nil || !strings.Contains(err.Error(), "pass --images") {
		t.Fatalf("images without --images: %v", err)
	}
	if err := Deploy(context.Background(), o, target.Local{}, DeployOptions{Images: opts.Images}); err == nil || !strings.Contains(err.Error(), "PREFIX is required") {
		t.Fatalf("missing variable: %v", err)
	}
	bad := opts
	bad.With = []string{"nope"}
	if err := Deploy(context.Background(), o, target.Local{}, bad); err == nil || !strings.Contains(err.Error(), `no component "nope"`) {
		t.Fatalf("unknown component: %v", err)
	}

	extra := opts
	extra.With = []string{"extra"}
	if err := Deploy(context.Background(), o, target.Local{}, extra); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "extra.conf")); err != nil {
		t.Fatal("named component not deployed")
	}

	broken := opts
	broken.Only = []string{"broken"}
	err = Deploy(context.Background(), o, target.Local{}, broken)
	if err == nil || !strings.Contains(err.Error(), "component broken") {
		t.Fatalf("failing action: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(prefix, "failed")); string(b) != "cleaned\n" {
		t.Fatal("rollback didn't run")
	}
	both := opts
	both.With, both.Only = []string{"extra"}, []string{"broken"}
	if err := Deploy(context.Background(), o, target.Local{}, both); err == nil || !strings.Contains(err.Error(), "pass one") {
		t.Fatalf("--with and --only: %v", err)
	}
}

func TestDryRunTouchesNothing(t *testing.T) {
	e := newEnv(t)
	o, err := Open(e.create(t).Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	prefix := filepath.Join(t.TempDir(), "never")
	var log bytes.Buffer
	err = Deploy(context.Background(), o, nil, DeployOptions{DryRun: true, Set: map[string]string{"PREFIX": prefix}, Images: ImageDest{Load: "docker load"}, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"file " + prefix + "/etc/app.conf (600)", "dir " + prefix + "/www/", "load 1 images with docker load", "run echo world"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("dry run log lacks %q:\n%s", want, log.String())
		}
	}
	if _, err := os.Stat(prefix); err == nil {
		t.Fatal("dry run wrote to the target")
	}
}

// rewrite copies a package, passing each entry's content through edit.
func rewrite(t *testing.T, src, dst string, edit func(name string, b []byte) []byte) {
	f, _ := os.Open(src)
	defer f.Close()
	zr, _ := gzip.NewReader(f)
	tr := tar.NewReader(zr)
	out, _ := os.Create(dst)
	defer out.Close()
	zw := gzip.NewWriter(out)
	tw := tar.NewWriter(zw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		b, _ := io.ReadAll(tr)
		b = edit(h.Name, b)
		if b == nil {
			continue
		}
		h.Size = int64(len(b))
		tw.WriteHeader(h)
		tw.Write(b)
	}
	tw.Close()
	zw.Close()
}

func TestOpenRejectsTampering(t *testing.T) {
	e := newEnv(t)
	c := e.create(t)
	if _, err := Verify(c.Path); err != nil {
		t.Fatalf("verify a good package: %v", err)
	}
	dir := t.TempDir()
	for name, edit := range map[string]func(string, []byte) []byte{
		"changed file": func(n string, b []byte) []byte {
			if strings.HasSuffix(n, "/app") {
				return []byte("#!/bin/sh\nrm -rf /\n")
			}
			return b
		},
		"changed spec": func(n string, b []byte) []byte {
			if n == spec.ManifestName {
				return bytes.Replace(b, []byte("hello"), []byte("howdy"), 1)
			}
			return b
		},
		"missing file": func(n string, b []byte) []byte {
			if strings.HasSuffix(n, "logo.svg") {
				return nil
			}
			return b
		},
		"listed twice": func(n string, b []byte) []byte {
			if n == ChecksumsFile {
				first, _, _ := bytes.Cut(b, []byte("\n"))
				return append(append(b, first...), '\n')
			}
			return b
		},
		"unchanged": func(n string, b []byte) []byte { return b },
	} {
		t.Run(name, func(t *testing.T) {
			bad := filepath.Join(dir, name+".tar.gz")
			rewrite(t, c.Path, bad, edit)
			_, verr := Verify(bad)
			o, oerr := Open(bad, t.TempDir())
			if name == "unchanged" {
				if verr != nil || oerr != nil {
					t.Fatalf("unchanged copy rejected: %v %v", verr, oerr)
				}
				o.Close()
				return
			}
			if verr == nil || oerr == nil {
				t.Fatal("accepted a tampered package")
			}
		})
	}
}

func TestOpenRejectsInjectedEntries(t *testing.T) {
	e := newEnv(t)
	c := e.create(t)
	for _, tc := range []struct {
		hdr  tar.Header
		want string
	}{
		{tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644}, "unsafe path"},
		{tar.Header{Name: "components/app/files/0/./x", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644}, "unsafe path"},
		{tar.Header{Name: "components/app/files/9/new", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644}, "not in checksums.txt"},
		{tar.Header{Name: "components/app/link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}, "unsupported entry type"},
	} {
		bad := filepath.Join(t.TempDir(), "evil.tar.gz")
		f, _ := os.Open(c.Path)
		zr, _ := gzip.NewReader(f)
		tr := tar.NewReader(zr)
		out, _ := os.Create(bad)
		zw := gzip.NewWriter(out)
		tw := tar.NewWriter(zw)
		for i := 0; i < 2; i++ {
			h, _ := tr.Next()
			b, _ := io.ReadAll(tr)
			tw.WriteHeader(h)
			tw.Write(b)
		}
		tw.WriteHeader(&tc.hdr)
		if tc.hdr.Size > 0 {
			tw.Write([]byte("x"))
		}
		tw.Close()
		zw.Close()
		out.Close()
		f.Close()
		if _, err := Open(bad, t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.hdr.Name, err, tc.want)
		}
	}
}

func TestCreateChecksSHA256(t *testing.T) {
	e := newEnv(t)
	e.spec.Components[0].Files[1].SHA256["linux/arm64"] = strings.Repeat("0", 64)
	_, err := Create(context.Background(), CreateOptions{Spec: e.load(t), Dir: e.dir, OutDir: filepath.Join(e.dir, "out"), OS: "linux", Arch: "arm64", HTTP: e.tr.Client()})
	if err == nil || !strings.Contains(err.Error(), "want 0000") {
		t.Fatalf("got %v", err)
	}
	_, err = Create(context.Background(), CreateOptions{Spec: e.load(t), Dir: e.dir, OutDir: filepath.Join(e.dir, "out"), OS: "linux", Arch: "riscv64", HTTP: e.tr.Client()})
	if err == nil || !strings.Contains(err.Error(), "sha256 has no linux/riscv64") {
		t.Fatalf("unpinned platform: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(e.dir, "out")); len(entries) != 0 {
		t.Fatal("failed create left files behind")
	}
}

func TestParseImageDest(t *testing.T) {
	for in, want := range map[string]ImageDest{
		"docker": {Load: "docker load"},
		"k3s":    {Load: "k3s ctr -n k8s.io images import -"},
		"cmd:skopeo copy oci-archive:/dev/stdin x": {Load: "skopeo copy oci-archive:/dev/stdin x"},
		"https://reg.internal:5000":                {Registry: "reg.internal:5000"},
		"http://10.0.0.2:5000/a/b/":                {Registry: "10.0.0.2:5000", Prefix: "a/b", PlainHTTP: true},
	} {
		got, err := ParseImageDest(in)
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"dockr", "cmd:", "https://", "https://u:p@reg"} {
		if _, err := ParseImageDest(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestArchiveFromPackageLoads(t *testing.T) {
	e := newEnv(t)
	o, err := Open(e.create(t).Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	var buf bytes.Buffer
	if err := oci.WriteArchive(&buf, o.Layout(), []string{"registry.test/team/app:1.2.3"}); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err != nil {
			t.Fatal("no manifest.json")
		}
		if h.Name == "manifest.json" {
			var m []struct{ RepoTags []string }
			json.NewDecoder(tr).Decode(&m)
			if m[0].RepoTags[0] != "registry.test/team/app:1.2.3" {
				t.Fatalf("RepoTags %v", m[0].RepoTags)
			}
			return
		}
	}
}

func (e *env) load(t *testing.T) *spec.Package {
	t.Helper()
	if err := e.spec.Validate(); err != nil {
		t.Fatal(err)
	}
	return e.spec
}

// A program builds the spec in Go, with no zgap.yaml, and Create leaves it
// as it was: rendering, pins and the build record go on a copy.
func TestCreateFromGo(t *testing.T) {
	e := newEnv(t)
	sum := sha256.Sum256([]byte("#!/bin/sh\necho ${ZGAP_NAME} $1 ${1}\n"))
	p := &spec.Package{
		Zgap:    spec.Format,
		Name:    "lib",
		Version: "1.0.0",
		Components: []spec.Component{{
			Name: "tool",
			Files: []spec.File{{
				From:   "assets/run.sh",
				SHA256: spec.Sums{"linux/arm64": hex.EncodeToString(sum[:])},
				To:     "/opt/tool/run.sh",
				Mode:   "0755",
			}},
		}},
	}
	before, _ := p.Manifest()
	c, err := Create(context.Background(), CreateOptions{Spec: p, Dir: e.dir, OutDir: t.TempDir(), OS: "linux", Arch: "arm64", HTTP: e.tr.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := p.Manifest(); !bytes.Equal(before, after) {
		t.Fatalf("Create changed the caller's spec:\n%s\n%s", before, after)
	}
	got, err := Verify(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	if f := got.Components[0].Files[0]; len(f.SHA256) != 1 || f.SHA256[""] != hex.EncodeToString(sum[:]) || got.OS != "linux" {
		t.Fatalf("packaged %+v, build %+v", f, got.Build)
	}
	if _, err := Create(context.Background(), CreateOptions{Dir: e.dir}); err == nil {
		t.Fatal("created without a spec")
	}
}

// A package from before the zgap.json manifest gets told to be made again
// rather than called not a package.
func TestOpenOlderPackage(t *testing.T) {
	old := filepath.Join(t.TempDir(), "old.tar.gz")
	out, _ := os.Create(old)
	zw := gzip.NewWriter(out)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: spec.FileName, Typeflag: tar.TypeReg, Size: 4, Mode: 0o644})
	tw.Write([]byte("kind"))
	tw.Close()
	zw.Close()
	out.Close()
	if _, err := ReadSpec(old); err == nil || !strings.Contains(err.Error(), "older zgap") {
		t.Fatalf("ReadSpec: %v", err)
	}
	if _, err := Open(old, t.TempDir()); err == nil || !strings.Contains(err.Error(), "older zgap") {
		t.Fatalf("Open: %v", err)
	}
}

// With source . and the package written to the same directory, the stage
// is inside the source: Create skips it instead of copying it into itself.
func TestCreateSourceDirHoldsOutDir(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	p := &spec.Package{Zgap: spec.Format, Name: "tree", Components: []spec.Component{
		{Name: "app", Files: []spec.File{{From: ".", To: "/opt/tree"}}},
	}}
	c, err := Create(context.Background(), CreateOptions{Spec: p, Dir: dir, OutDir: dir, OS: "linux", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	o, err := Open(c.Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	entries, _ := os.ReadDir(filepath.Join(o.Dir, filepath.FromSlash(o.Spec.Components[0].Files[0].Path)))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "a.txt" {
		t.Fatalf("copied %v, want just a.txt", names)
	}
}

// A template naming a var the package doesn't have fails on the connected
// machine, not on the target.
func TestCreateChecksTemplateVars(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.dir, "assets", "img", "bad.conf"), []byte("port=${PROT}\n"), 0o644)
	_, err := Create(context.Background(), CreateOptions{Spec: e.load(t), Dir: e.dir, OutDir: filepath.Join(e.dir, "out"), OS: "linux", Arch: "arm64", HTTP: e.tr.Client(), Images: &oci.Client{HTTP: e.tr.Client()}})
	if err == nil || !strings.Contains(err.Error(), "img/bad.conf: ${PROT}: no such var") {
		t.Fatalf("got %v", err)
	}
}

func TestDeployManifests(t *testing.T) {
	e := newEnv(t)
	c := e.create(t)
	p, err := ReadSpec(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	if m := p.Components[2].Manifests; m[0].Path != "components/kube/manifests/0/app.yaml" || !m[1].Dir {
		t.Fatalf("manifest paths: %+v", m)
	}
	o, err := Open(c.Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	dest, _ := ParseImageDest("http://mirror.test:5000/airgap")
	prefix := t.TempDir()
	opts := DeployOptions{Only: []string{"kube"}, Set: map[string]string{"PREFIX": prefix}, Images: dest}

	if err := Deploy(context.Background(), o, target.Local{}, opts); err == nil || !strings.Contains(err.Error(), "DeployOptions.Kube") {
		t.Fatalf("no Kube: %v", err)
	}
	k := &fakeKube{}
	var log bytes.Buffer
	opts.Kube, opts.Log = k, &log
	if err := Deploy(context.Background(), o, target.Local{}, opts); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	const pushed = "image: mirror.test:5000/airgap/team/app:1.2.3\n"
	want := []string{
		"app.yaml|hello|kind: Pod # demo\n" + pushed,
		"sub/deploy.yaml||" + pushed + "image: other:1\n",
	}
	if strings.Join(k.applied, "\n--\n") != strings.Join(want, "\n--\n") {
		t.Fatalf("applied:\n%s", strings.Join(k.applied, "\n--\n"))
	}
	for rel, body := range map[string]string{
		"manifests/sub/deploy.yaml": pushed + "image: other:1\n",
		"manifests/notes.txt":       "image: registry.test/team/app:1.2.3\n",
		"plain.yaml":                "kind: Pod # ${ZGAP_NAME}\nimage: registry.test/team/app:1.2.3\n",
	} {
		if b, _ := os.ReadFile(filepath.Join(prefix, rel)); string(b) != body {
			t.Errorf("%s: %q, want %q", rel, b, body)
		}
	}
	for _, l := range []string{"apply app.yaml in namespace hello", "sub/deploy.yaml runs other:1, which isn't in the package"} {
		if !strings.Contains(log.String(), l) {
			t.Errorf("log lacks %q:\n%s", l, log.String())
		}
	}

	// Loaded images keep their names, so a loader rewrites nothing.
	k.applied = nil
	opts.Images = ImageDest{Load: "cat > /dev/null"}
	if err := Deploy(context.Background(), o, target.Local{}, opts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(k.applied[0], "image: registry.test/team/app:1.2.3\n") {
		t.Errorf("loader: %s", k.applied[0])
	}

	log.Reset()
	opts.DryRun, opts.Kube = true, nil
	if err := Deploy(context.Background(), o, nil, opts); err != nil || !strings.Contains(log.String(), "apply sub/deploy.yaml") {
		t.Fatalf("dry run: %v\n%s", err, log.String())
	}
}
