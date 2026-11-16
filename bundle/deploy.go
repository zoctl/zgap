package bundle

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pkar/zgap/oci"
	"github.com/pkar/zgap/spec"
	"github.com/pkar/zgap/target"
)

// ImageDest is where deploy puts images: a command on the target that
// reads an image archive on stdin, or a registry zgap pushes to.
type ImageDest struct {
	Load      string
	Registry  string
	Prefix    string
	PlainHTTP bool
}

// LoadCommands are the --images shortcuts.
var LoadCommands = map[string]string{
	"docker":  "docker load",
	"podman":  "podman load",
	"nerdctl": "nerdctl load",
	"ctr":     "ctr -n k8s.io images import -",
	"k3s":     "k3s ctr -n k8s.io images import -",
}

// ParseImageDest parses --images: a LoadCommands name, cmd:<command>, or
// a registry URL such as https://registry.internal:5000/mirror.
func ParseImageDest(s string) (ImageDest, error) {
	switch {
	case s == "":
		return ImageDest{}, nil
	case LoadCommands[s] != "":
		return ImageDest{Load: LoadCommands[s]}, nil
	case strings.HasPrefix(s, "cmd:"):
		c := strings.TrimSpace(strings.TrimPrefix(s, "cmd:"))
		if c == "" {
			return ImageDest{}, fmt.Errorf("--images cmd: needs a command")
		}
		return ImageDest{Load: c}, nil
	case strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://"):
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.User != nil {
			return ImageDest{}, fmt.Errorf("--images %q: want http(s)://host[:port][/prefix]", s)
		}
		return ImageDest{Registry: u.Host, Prefix: strings.Trim(u.Path, "/"), PlainHTTP: u.Scheme == "http"}, nil
	}
	return ImageDest{}, fmt.Errorf("--images %q: want docker, podman, nerdctl, ctr, k3s, cmd:<command> or a registry URL", s)
}

// Address is host[:port][/prefix], what ${ZGAP_REGISTRY} holds.
func (d ImageDest) Address() string {
	if d.Prefix == "" {
		return d.Registry
	}
	return d.Registry + "/" + d.Prefix
}

func (d ImageDest) String() string {
	if d.Load != "" {
		return d.Load
	}
	return d.Address()
}

// DeployOptions configure Deploy.
type DeployOptions struct {
	// With adds optional components to the ones that aren't. Only
	// deploys exactly the components it names instead.
	With, Only []string
	Set        map[string]string
	Images     ImageDest
	// Registry pushes images when Images is a registry.
	Registry *oci.Client
	DryRun   bool
	// Stdout and Stderr get action and image load output.
	Stdout, Stderr io.Writer
	Log            io.Writer
}

// Select returns the components to deploy, in package order: every one
// that isn't optional plus those in with, or exactly those in only.
func Select(p *spec.Package, with, only []string) ([]spec.Component, error) {
	if len(with) > 0 && len(only) > 0 {
		return nil, fmt.Errorf("--with adds to the components, --only replaces them: pass one")
	}
	want := map[string]bool{}
	for _, n := range append(append([]string{}, with...), only...) {
		found := false
		for _, c := range p.Components {
			found = found || c.Name == n
		}
		if !found {
			return nil, fmt.Errorf("no component %q in %s", n, p.Name)
		}
		want[n] = true
	}
	var out []spec.Component
	for _, c := range p.Components {
		if want[c.Name] || (len(only) == 0 && !c.Optional) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("nothing to deploy: every component is optional, pass --with")
	}
	return out, nil
}

type deployer struct {
	o    *Opened
	t    target.Target
	name string
	opts DeployOptions
	vars map[string]string
	idx  oci.Index
}

// Deploy installs the selected components of an opened package on t. In a
// dry run t may be nil and nothing runs.
func Deploy(ctx context.Context, o *Opened, t target.Target, opts DeployOptions) error {
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	comps, err := Select(o.Spec, opts.With, opts.Only)
	if err != nil {
		return err
	}
	vars, err := o.Spec.ResolveVars(opts.Set)
	if err != nil {
		return err
	}
	var withImages []string
	for _, c := range comps {
		if len(c.Images) > 0 {
			withImages = append(withImages, c.Name)
		}
	}
	d := &deployer{o: o, t: t, opts: opts, vars: vars, name: "dry run"}
	if t != nil {
		d.name = t.Name()
	}
	if len(withImages) > 0 {
		if opts.Images == (ImageDest{}) {
			return fmt.Errorf("components %s have images: pass --images (docker, podman, nerdctl, ctr, k3s, cmd:<command> or a registry URL)", strings.Join(withImages, ", "))
		}
		if d.idx, err = o.Layout().ReadIndex(); err != nil {
			return fmt.Errorf("package images: %w", err)
		}
		if opts.Images.Registry != "" && opts.Registry == nil {
			return fmt.Errorf("no registry client")
		}
	}
	if t == nil && !opts.DryRun {
		return fmt.Errorf("no target")
	}
	for _, c := range comps {
		if err := d.component(ctx, c); err != nil {
			return fmt.Errorf("%s: component %s: %w", d.name, c.Name, err)
		}
	}
	d.logf("%s: deployed %s %s", d.name, o.Spec.Name, o.Spec.Version)
	return nil
}

func (d *deployer) logf(format string, args ...any) {
	fmt.Fprintf(d.opts.Log, format+"\n", args...)
}

// env is what ${NAME} turns into and what actions get as environment
// variables: the package's vars, saved values and the built-ins.
func (d *deployer) env(component string) map[string]string {
	m := map[string]string{
		spec.NameVar:      d.o.Spec.Name,
		spec.VersionVar:   d.o.Spec.Version,
		spec.OSVar:        d.o.Spec.OS,
		spec.ArchVar:      d.o.Spec.Arch,
		spec.ComponentVar: component,
		spec.RegistryVar:  d.opts.Images.Address(),
	}
	if d.opts.Images.Registry == "" {
		m[spec.RegistryVar] = ""
	}
	for k, v := range d.vars {
		m[k] = v
	}
	return m
}

func (d *deployer) component(ctx context.Context, c spec.Component) error {
	d.logf("%s: component %s", d.name, c.Name)
	err := d.actions(ctx, c.Name, c.Before)
	if err == nil {
		err = d.files(ctx, c)
	}
	if err == nil {
		err = d.images(ctx, c)
	}
	if err == nil {
		err = d.actions(ctx, c.Name, c.After)
	}
	if err != nil && len(c.Rollback) > 0 && !d.opts.DryRun {
		d.logf("%s: component %s failed, rolling back", d.name, c.Name)
		if rerr := d.actions(ctx, c.Name, c.Rollback); rerr != nil {
			d.logf("%s: rollback: %v", d.name, rerr)
		}
	}
	return err
}

func (d *deployer) actions(ctx context.Context, component string, list []spec.Action) error {
	for _, a := range list {
		desc := a.Description
		if desc == "" {
			desc, _, _ = strings.Cut(strings.TrimSpace(a.Run), "\n")
		}
		d.logf("  run %s", desc)
		env := d.env(component)
		dir, err := spec.Expand(a.Dir, env)
		if err != nil {
			return fmt.Errorf("%q: dir: %w", desc, err)
		}
		if d.opts.DryRun {
			if a.Save != "" {
				d.vars[a.Save] = "<" + a.Save + ">"
			}
			continue
		}
		stdout := d.opts.Stdout
		var out bytes.Buffer
		if a.Save != "" {
			stdout = &out
		}
		if err := d.t.Run(ctx, target.Script(env, dir, a.Run), nil, stdout, d.opts.Stderr); err != nil {
			return fmt.Errorf("%q: %w", desc, err)
		}
		if a.Save != "" {
			d.vars[a.Save] = strings.TrimRight(out.String(), "\r\n")
		}
	}
	return nil
}

func (d *deployer) files(ctx context.Context, c spec.Component) error {
	for i, f := range c.Files {
		env := d.env(c.Name)
		dst, err := spec.Expand(f.To, env)
		if err != nil {
			return fmt.Errorf("files[%d]: to: %w", i, err)
		}
		if dst = path.Clean(dst); !path.IsAbs(dst) {
			return fmt.Errorf("files[%d]: to %s is not absolute", i, dst)
		}
		if f.Path == "" {
			return fmt.Errorf("files[%d]: not in the package", i)
		}
		src := filepath.Join(d.o.Dir, filepath.FromSlash(f.Path))
		if f.Dir {
			d.logf("  dir %s/", dst)
			if d.opts.DryRun {
				continue
			}
			if err := pipe(func(w io.Writer) error { return writeTree(w, src, f.Template, env) },
				func(r io.Reader) error { return target.Untar(ctx, d.t, dst, r) }); err != nil {
				return err
			}
			continue
		}
		st, err := os.Stat(src)
		if err != nil {
			return err
		}
		mode := st.Mode().Perm()
		if f.Mode != "" {
			if mode, err = spec.ParseMode(f.Mode); err != nil {
				return err
			}
		}
		d.logf("  file %s (%o)", dst, mode)
		if d.opts.DryRun {
			continue
		}
		if err := d.writeFile(ctx, src, dst, mode, f.Template, env); err != nil {
			return err
		}
	}
	return nil
}

func (d *deployer) writeFile(ctx context.Context, src, dst string, mode fs.FileMode, template bool, env map[string]string) error {
	if template {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		s, err := spec.Expand(string(b), env)
		if err != nil {
			return fmt.Errorf("%s: %w", dst, err)
		}
		return target.WriteFile(ctx, d.t, dst, mode, strings.NewReader(s))
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	return target.WriteFile(ctx, d.t, dst, mode, f)
}

func (d *deployer) images(ctx context.Context, c spec.Component) error {
	if len(c.Images) == 0 {
		return nil
	}
	var refs []string
	var descs []oci.Descriptor
	for _, s := range c.Images {
		r, err := oci.ParseReference(s)
		if err != nil {
			return err
		}
		desc, ok := d.idx.Find(r.String())
		if !ok {
			return fmt.Errorf("image %s is not in the package", r)
		}
		refs = append(refs, r.String())
		descs = append(descs, desc)
	}
	dest := d.opts.Images
	if dest.Load != "" {
		d.logf("  load %d images with %s", len(refs), dest.Load)
		if d.opts.DryRun {
			return nil
		}
		return pipe(func(w io.Writer) error { return oci.WriteArchive(w, d.o.Layout(), refs) },
			func(r io.Reader) error {
				script := target.Script(d.env(c.Name), "", dest.Load)
				if err := d.t.Run(ctx, script, r, d.opts.Stdout, d.opts.Stderr); err != nil {
					return fmt.Errorf("%s: %w", dest.Load, err)
				}
				return nil
			})
	}
	for i, s := range refs {
		src, _ := oci.ParseReference(s)
		dst := oci.Reference{Registry: dest.Registry, Repository: path.Join(dest.Prefix, src.Repository), Tag: src.Tag}
		if dst.Tag == "" {
			dst.Digest = descs[i].Digest
		}
		d.logf("  push %s to %s", s, dst)
		if d.opts.DryRun {
			continue
		}
		if err := d.opts.Registry.Push(ctx, d.o.Layout(), descs[i], dst); err != nil {
			return err
		}
	}
	return nil
}

// pipe streams what produce writes into consume. If consume stops reading
// early the producer is cut off instead of blocking.
func pipe(produce func(io.Writer) error, consume func(io.Reader) error) error {
	pr, pw := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		err := produce(pw)
		pw.CloseWithError(err)
		errc <- err
	}()
	cerr := consume(pr)
	pr.CloseWithError(errors.New("target stopped reading"))
	perr := <-errc
	if cerr != nil {
		return cerr
	}
	return perr
}

// writeTree writes dir as a tar stream with root ownership, rendering
// files when template is set.
func writeTree(w io.Writer, dir string, template bool, env map[string]string) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: filepath.ToSlash(rel), ModTime: info.ModTime(), Mode: int64(info.Mode().Perm())}
		if e.IsDir() {
			hdr.Typeflag, hdr.Name = tar.TypeDir, hdr.Name+"/"
			return tw.WriteHeader(hdr)
		}
		hdr.Typeflag = tar.TypeReg
		if template {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s, err := spec.Expand(string(b), env)
			if err != nil {
				return fmt.Errorf("%s: %w", hdr.Name, err)
			}
			b = []byte(s)
			hdr.Size = int64(len(b))
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			_, err = tw.Write(b)
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		hdr.Size = info.Size()
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
