package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkar/zgap/internal/spec"
)

func TestParseFlagsAnywhere(t *testing.T) {
	fs := newFlags("x", "<a>", &bytes.Buffer{})
	v := fs.Bool("v", false, "")
	var sets list
	fs.Var(&sets, "set", "")
	pos, err := parse(fs, []string{"pkg.tar.gz", "-v", "--set", "A=1", "--set=B=2"}, 1, 1)
	if err != nil || len(pos) != 1 || pos[0] != "pkg.tar.gz" || !*v || sets.String() != "A=1,B=2" {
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
	if err := run(context.Background(), nil, &out, &errb); !errors.Is(err, errUsage) {
		t.Fatalf("no args: %v", err)
	}
	if err := run(context.Background(), []string{"deploy", "x.tar.gz", "--set", "nope"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "want NAME=value") {
		t.Fatalf("bad --set: %v", err)
	}
	if err := run(context.Background(), []string{"deploy", "x.tar.gz", "--images", "dockr"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "--images") {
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
		p, err := spec.Load(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for _, c := range p.Components {
			for _, file := range c.Files {
				if strings.HasPrefix(file.Source, "http") {
					continue
				}
				if _, err := os.Stat(filepath.Join(filepath.Dir(f), file.Source)); err != nil {
					t.Errorf("%s: component %s: %v", f, c.Name, err)
				}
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
