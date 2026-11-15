//go:build unix

package target

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuoteSurvivesSh(t *testing.T) {
	for _, s := range []string{"", "plain", "it's", `"$HOME" $(id) ` + "`x`", "a\nb", `\'\\`} {
		out, err := exec.Command("sh", "-c", "printf %s "+Quote(s)).Output()
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != s {
			t.Errorf("Quote(%q) came back as %q", s, out)
		}
	}
}

func TestScript(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	err := Local{}.Run(context.Background(), Script(map[string]string{"ZGAP_VAR_X": "it's $here"}, dir, `printf '%s|%s' "$ZGAP_VAR_X" "$(pwd -P)"`), nil, &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if want := "it's $here|" + real; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

// testTargets runs a test against the local target. sshtarget runs the same
// tests over SSH.
func testTargets(t *testing.T, fn func(t *testing.T, tg Target)) {
	t.Run("local", func(t *testing.T) { fn(t, Local{}) })
}

func TestWriteFile(t *testing.T) {
	testTargets(t, func(t *testing.T, tg Target) {
		name := filepath.Join(t.TempDir(), "a dir", "it's.conf")
		if err := WriteFile(context.Background(), tg, name, 0o640, strings.NewReader("hello\n")); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(name)
		st, _ := os.Stat(name)
		if err != nil || string(b) != "hello\n" || st.Mode().Perm() != 0o640 {
			t.Fatalf("got %q %v %v", b, st.Mode(), err)
		}
		if err := WriteFile(context.Background(), tg, name, 0o644, strings.NewReader("again\n")); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(name); string(b) != "again\n" {
			t.Fatalf("overwrite: %q", b)
		}
		if _, err := os.Stat(name + ".zgap-tmp"); !os.IsNotExist(err) {
			t.Fatal("left the temporary file behind")
		}
		if err := WriteFile(context.Background(), tg, "relative", 0o644, strings.NewReader("")); err == nil {
			t.Fatal("wrote a relative path")
		}
		dir := filepath.Join(t.TempDir(), "taken")
		os.Mkdir(dir, 0o755)
		if err := WriteFile(context.Background(), tg, dir, 0o644, strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("onto a directory: %v", err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("wrote into the directory: %v", entries)
		}
	})
}

func TestUntar(t *testing.T) {
	testTargets(t, func(t *testing.T, tg Target) {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "sub/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "sub/run.sh", Typeflag: tar.TypeReg, Mode: 0o755, Size: 3})
		tw.Write([]byte("hi\n"))
		tw.Close()
		dir := filepath.Join(t.TempDir(), "out")
		if err := Untar(context.Background(), tg, dir, &buf); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, "sub", "run.sh"))
		if err != nil || st.Mode().Perm()&0o100 == 0 {
			t.Fatalf("%v %v", st, err)
		}
	})
}

func TestRunReportsExitStatus(t *testing.T) {
	testTargets(t, func(t *testing.T, tg Target) {
		var stderr bytes.Buffer
		err := tg.Run(context.Background(), "echo oops >&2; exit 3", nil, io.Discard, &stderr)
		if err == nil || !strings.Contains(err.Error(), "exit status 3") || stderr.String() != "oops\n" {
			t.Fatalf("got %v, stderr %q", err, stderr.String())
		}
	})
}

type recorder struct{ scripts []string }

func (r *recorder) Name() string { return "rec" }
func (r *recorder) Run(_ context.Context, s string, _ io.Reader, _, _ io.Writer) error {
	r.scripts = append(r.scripts, s)
	return nil
}
func (r *recorder) Close() error { return nil }

func TestSudo(t *testing.T) {
	rec := &recorder{}
	if err := Sudo(rec).Run(context.Background(), "id -u", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rec.scripts[0] != "exec sudo -n sh -c 'id -u'" {
		t.Fatalf("got %q", rec.scripts[0])
	}
}
