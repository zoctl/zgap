package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zoctl/zgap/spec/yamlspec"
)

// stdlibOnly are the library packages a program can import without taking
// on any module but zgap: YAML is in spec/yamlspec and SSH in
// target/sshtarget.
var stdlibOnly = []string{"spec", "bundle", "oci", "oci/ocitest", "target"}

// TestLibraryIsStdlib keeps those packages free of third-party imports, so
// a standard-library-only program can use them. Their tests count too: go
// mod tidy in a module that imports bundle reads bundle's tests, and a
// YAML import there lands the YAML module in that module's go.sum.
func TestLibraryIsStdlib(t *testing.T) {
	const module = "github.com/zoctl/zgap/"
	allowed := map[string]bool{}
	for _, p := range stdlibOnly {
		allowed[module+p] = true
	}
	for _, dir := range stdlibOnly {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		if len(files) == 0 {
			t.Fatalf("%s: no Go files", dir)
		}
		for _, file := range files {
			f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				first, _, _ := strings.Cut(path, "/")
				if strings.Contains(first, ".") && !allowed[path] {
					t.Errorf("%s imports %s", file, path)
				}
			}
		}
	}
}

func TestParseFlagsAnywhere(t *testing.T) {
	fs := newFlags("x", "<a>", &bytes.Buffer{})
	v := fs.Bool("v", false, "")
	var sets list
	fs.Var(&sets, "set", "")
	pos, err := parse(fs, []string{"pkg.zgap", "-v", "--set", "A=1", "--set=B=2"}, 1, 1)
	if err != nil || len(pos) != 1 || pos[0] != "pkg.zgap" || !*v || sets.String() != "A=1,B=2" {
		t.Fatalf("got %v %v %v %v", pos, *v, sets, err)
	}
	if _, err := parse(newFlags("x", "", &bytes.Buffer{}), []string{"a", "b"}, 1, 1); !errors.Is(err, errUsage) {
		t.Fatalf("two positionals: %v", err)
	}
	if _, err := parse(newFlags("x", "", &bytes.Buffer{}), []string{"-h"}, 0, 1); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("-h: %v", err)
	}
}

func TestRun(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"version"}, &out, &errb); err != nil || out.String() != "zgap dev\n" {
		t.Fatalf("version: %q %v", out.String(), err)
	}
	if err := run(context.Background(), []string{"bogus"}, &out, &errb); !errors.Is(err, errUsage) || !strings.Contains(errb.String(), `unknown command "bogus"`) {
		t.Fatalf("bogus: %v %q", err, errb.String())
	}
	if err := run(context.Background(), []string{"--set", "nope", "deploy", "x.zgap"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "want NAME=value") {
		t.Fatalf("flag before the command: %v", err)
	}
	if cmd, args := command([]string{"--dry-run", "deploy", "pkg.zgap"}); cmd != "deploy" || strings.Join(args, " ") != "--dry-run pkg.zgap" {
		t.Fatalf("command: %q %q", cmd, args)
	}
	if err := run(context.Background(), nil, &out, &errb); !errors.Is(err, errUsage) {
		t.Fatalf("no args: %v", err)
	}
	if err := run(context.Background(), []string{"deploy", "x.zgap", "--set", "nope"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "want NAME=value") {
		t.Fatalf("bad --set: %v", err)
	}
	if err := run(context.Background(), []string{"deploy", "x.zgap", "--images", "dockr"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "--images") {
		t.Fatalf("bad --images: %v", err)
	}
}

// TestExamples checks that every example zgap.yaml parses.
func TestExamples(t *testing.T) {
	files, _ := filepath.Glob("examples/*/zgap.yaml")
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	for _, f := range files {
		p, err := yamlspec.Load(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for _, c := range p.Components {
			type source struct {
				from     string
				template bool
			}
			var sources []source
			for _, file := range c.Files {
				sources = append(sources, source{file.From, file.Template})
			}
			for _, m := range c.Manifests {
				sources = append(sources, source{m.From, m.Template})
			}
			for _, s := range sources {
				if strings.HasPrefix(s.from, "http") {
					continue
				}
				src := filepath.Join(filepath.Dir(f), s.from)
				if _, err := os.Stat(src); err != nil {
					t.Errorf("%s: component %s: %v", f, c.Name, err)
					continue
				}
				if !s.template {
					continue
				}
				filepath.WalkDir(src, func(p2 string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					b, _ := os.ReadFile(p2)
					if err := p.CheckVars(string(b)); err != nil {
						t.Errorf("%s: %s: %v", f, p2, err)
					}
					return nil
				})
			}
		}
	}
}

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{12: "12 B", 2048: "2.0 KiB", 5 << 20: "5.0 MiB", 3 << 30: "3.0 GiB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestBoolFlags keeps boolFlags in step with the flags each command
// defines: command steps over the value of any other flag.
func TestBoolFlags(t *testing.T) {
	line := regexp.MustCompile(`^  -(\S+)(?: (\S+))?$`)
	got := map[string]bool{"h": true, "help": true}
	for cmd := range commands {
		if cmd == "version" {
			continue
		}
		var out, errb bytes.Buffer
		if err := run(context.Background(), []string{cmd, "-h"}, &out, &errb); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%s -h: %v", cmd, err)
		}
		for _, l := range strings.Split(errb.String(), "\n") {
			if m := line.FindStringSubmatch(l); m != nil && m[2] == "" {
				got[m[1]] = true
			}
		}
	}
	if !maps.Equal(got, boolFlags) {
		t.Fatalf("boolean flags are %v, boolFlags has %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(boolFlags)))
	}
}

func TestCommand(t *testing.T) {
	for in, want := range map[string]string{
		"deploy pkg":                       "deploy|pkg",
		"--dry-run deploy pkg":             "deploy|--dry-run pkg",
		"--target create deploy pkg":       "deploy|--target create pkg",
		"--set=A=deploy --sudo deploy pkg": "deploy|--set=A=deploy --sudo pkg",
		"-o verify create dir":             "create|-o verify dir",
		"bogus x":                          "bogus|x",
		"-h":                               "-h|",
		"--dry-run pkg.zgap":               "--dry-run|pkg.zgap",
	} {
		cmd, rest := command(strings.Fields(in))
		if got := cmd + "|" + strings.Join(rest, " "); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
