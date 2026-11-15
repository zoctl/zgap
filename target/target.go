// Package target runs shell scripts on the machine being installed to:
// this one, or another over SSH (package sshtarget). Everything zgap does to a target, writing
// files included, is a POSIX sh script, so a target needs sh and the usual
// mkdir, cat, chmod, mv and tar.
package target

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
)

// Target runs a script with sh -c.
type Target interface {
	Name() string
	Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error
	Close() error
}

// Quote quotes s for sh.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Script exports env, changes to dir if set and runs cmd.
func Script(env map[string]string, dir, cmd string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s=%s\n", k, Quote(env[k]))
	}
	if dir != "" {
		fmt.Fprintf(&b, "cd %s || exit 1\n", Quote(dir))
	}
	b.WriteString(cmd)
	return b.String()
}

// WriteFile writes r to name on the target with mode, creating parent
// directories. The file is written next to name and renamed over it. A
// directory at name is an error: mv would move the file into it.
func WriteFile(ctx context.Context, t Target, name string, mode os.FileMode, r io.Reader) error {
	if !path.IsAbs(name) {
		return fmt.Errorf("target path %q is not absolute", name)
	}
	q, tmp := Quote(name), Quote(name+".zgap-tmp")
	script := fmt.Sprintf("set -e\nif [ -d %s ]; then echo %s >&2; exit 1; fi\nmkdir -p %s\ncat > %s || { rm -f %s; exit 1; }\nchmod %o %s || { rm -f %s; exit 1; }\nmv -f %s %s\n",
		q, Quote(name+" is a directory"), Quote(path.Dir(name)), tmp, tmp, mode.Perm(), tmp, tmp, tmp, q)
	var stderr strings.Builder
	if err := t.Run(ctx, script, r, io.Discard, &stderr); err != nil {
		return fmt.Errorf("write %s on %s: %w%s", name, t.Name(), err, detail(stderr.String()))
	}
	return nil
}

// Untar extracts the tar stream r into dir on the target.
func Untar(ctx context.Context, t Target, dir string, r io.Reader) error {
	if !path.IsAbs(dir) {
		return fmt.Errorf("target path %q is not absolute", dir)
	}
	script := fmt.Sprintf("set -e\nmkdir -p %s\ntar -xf - -C %s\n", Quote(dir), Quote(dir))
	var stderr strings.Builder
	if err := t.Run(ctx, script, r, io.Discard, &stderr); err != nil {
		return fmt.Errorf("extract into %s on %s: %w%s", dir, t.Name(), err, detail(stderr.String()))
	}
	return nil
}

func detail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return ": " + s
}

// Sudo runs every script on t through sudo -n, so a password prompt fails
// instead of hanging.
func Sudo(t Target) Target { return sudo{t} }

type sudo struct{ Target }

func (s sudo) Name() string { return s.Target.Name() + " (sudo)" }

func (s sudo) Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error {
	return s.Target.Run(ctx, "exec sudo -n sh -c "+Quote(script), stdin, stdout, stderr)
}

// Local runs scripts on this machine.
type Local struct{}

// Name is "local".
func (Local) Name() string { return "local" }

// Run runs sh -c script.
func (Local) Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// Close does nothing.
func (Local) Close() error { return nil }
