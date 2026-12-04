// Package bundle builds zgap packages, opens and verifies them, and deploys
// them to targets.
//
// A package is a gzipped tar named <name>-<version>-<os>-<arch>.zgap:
// zgap.json first, checksums.txt second (the sha256 of every other file,
// zgap.json included), then component files under
// components/<name>/files/<n>/ and images as an OCI layout under images/.
package bundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zoctl/zgap/oci"
	"github.com/zoctl/zgap/spec"
)

// ChecksumsFile lists the sha256 of every file in a package.
const ChecksumsFile = "checksums.txt"

// Ext ends every package's file name.
const Ext = ".zgap"

// CreateOptions configure Create.
type CreateOptions struct {
	// Spec is the package to build, from yamlspec.Load or made in Go.
	// Create works on a copy and leaves it as it was.
	Spec *spec.Package
	// Dir is where relative file sources are, usually the zgap.yaml's
	// directory. Defaults to the current directory.
	Dir string
	// OutDir gets the package. Defaults to the current directory.
	OutDir string
	// OS and Arch override the package's os and arch, which default to
	// this machine's. They fill ${ZGAP_OS} and ${ZGAP_ARCH} in from and
	// extract. Images are pulled for linux/<arch> whatever the OS:
	// containers run Linux.
	OS, Arch string
	// HTTP downloads file sources.
	HTTP *http.Client
	// Images pulls images.
	Images *oci.Client
	Log    io.Writer
	// Version is the zgap that makes the package, recorded in its build.
	Version string
	Now     func() time.Time
}

// Created describes a package Create wrote.
type Created struct {
	Path   string
	SHA256 string
	Size   int64
}

// Create fetches everything the spec names and writes the package.
func Create(ctx context.Context, o CreateOptions) (*Created, error) {
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.HTTP == nil {
		o.HTTP = http.DefaultClient
	}
	if o.Images == nil {
		o.Images = &oci.Client{HTTP: o.HTTP}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.OutDir == "" {
		o.OutDir = "."
	}
	if o.Spec == nil {
		return nil, fmt.Errorf("create: no package spec")
	}
	if err := o.Spec.Validate(); err != nil {
		return nil, err
	}
	// A deep copy through the manifest encoding, which carries every field.
	b, err := o.Spec.Manifest()
	if err != nil {
		return nil, err
	}
	p, err := spec.ParseManifest(b)
	if err != nil {
		return nil, err
	}
	arch := o.Arch
	if arch == "" {
		arch = p.Arch
	}
	if arch == "" {
		arch = runtime.GOARCH
	}
	goos := o.OS
	if goos == "" {
		goos = p.OS
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if !spec.PlatformPart.MatchString(goos) || !spec.PlatformPart.MatchString(arch) {
		return nil, fmt.Errorf("platform %s/%s: use lowercase letters and digits", goos, arch)
	}
	p.OS, p.Arch = goos, arch

	if err := os.MkdirAll(o.OutDir, 0o755); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(o.OutDir, ".zgap-create-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)

	vals := map[string]string{spec.OSVar: goos, spec.ArchVar: arch, spec.NameVar: p.Name, spec.VersionVar: p.Version}
	for ci := range p.Components {
		c := &p.Components[ci]
		for fi := range c.Files {
			f := &c.Files[fi]
			if f.From, err = spec.Expand(f.From, vals); err != nil {
				return nil, err
			}
			if f.Extract, err = spec.Expand(f.Extract, vals); err != nil {
				return nil, err
			}
			want := ""
			if len(f.SHA256) > 0 {
				sum, ok := f.SHA256.For(goos, arch)
				if !ok {
					return nil, fmt.Errorf("component %s: files[%d] %s: sha256 has no %s/%s", c.Name, fi, f.From, goos, arch)
				}
				want, f.SHA256 = sum, spec.Sum(sum)
			}
			rel := path.Join("components", c.Name, "files", strconv.Itoa(fi))
			if err := fetchFile(ctx, o, f, want, stage, rel); err != nil {
				return nil, fmt.Errorf("component %s: files[%d] %s: %w", c.Name, fi, f.From, err)
			}
			if f.Template {
				if err := checkTemplate(p, filepath.Join(stage, filepath.FromSlash(f.Path))); err != nil {
					return nil, fmt.Errorf("component %s: files[%d] %s: template %w", c.Name, fi, f.From, err)
				}
			}
		}
		for mi := range c.Manifests {
			m := &c.Manifests[mi]
			f := spec.File{From: m.From, Extract: m.Extract}
			if f.From, err = spec.Expand(f.From, vals); err != nil {
				return nil, err
			}
			if f.Extract, err = spec.Expand(f.Extract, vals); err != nil {
				return nil, err
			}
			m.From, m.Extract = f.From, f.Extract
			want := ""
			if len(m.SHA256) > 0 {
				sum, ok := m.SHA256.For(goos, arch)
				if !ok {
					return nil, fmt.Errorf("component %s: manifests[%d] %s: sha256 has no %s/%s", c.Name, mi, m.From, goos, arch)
				}
				want, m.SHA256 = sum, spec.Sum(sum)
			}
			rel := path.Join("components", c.Name, "manifests", strconv.Itoa(mi))
			if err := fetchFile(ctx, o, &f, want, stage, rel); err != nil {
				return nil, fmt.Errorf("component %s: manifests[%d] %s: %w", c.Name, mi, m.From, err)
			}
			m.Path, m.Dir = f.Path, f.Dir
			if m.Template {
				if err := checkTemplate(p, filepath.Join(stage, filepath.FromSlash(m.Path))); err != nil {
					return nil, fmt.Errorf("component %s: manifests[%d] %s: template %w", c.Name, mi, m.From, err)
				}
			}
		}
	}

	var refs []oci.Reference
	seen := map[string]bool{}
	for _, c := range p.Components {
		for _, s := range c.Images {
			r, err := oci.ParseReference(s)
			if err != nil {
				return nil, fmt.Errorf("component %s: %w", c.Name, err)
			}
			if !seen[r.String()] {
				seen[r.String()] = true
				refs = append(refs, r)
			}
		}
	}
	if len(refs) > 0 {
		l := &oci.Layout{Root: filepath.Join(stage, "images")}
		if err := l.Init(); err != nil {
			return nil, err
		}
		idx := oci.Index{SchemaVersion: 2, MediaType: oci.MediaTypeOCIIndex}
		platform := oci.Platform{OS: "linux", Architecture: arch}
		for _, r := range refs {
			fmt.Fprintf(o.Log, "pull %s for %s\n", r, platform)
			d, err := o.Images.Pull(ctx, r, platform, l)
			if err != nil {
				return nil, err
			}
			d.Annotations = map[string]string{oci.AnnotationRefName: r.String()}
			idx.Manifests = append(idx.Manifests, d)
		}
		if err := l.WriteIndex(idx); err != nil {
			return nil, err
		}
	}

	p.Build = &spec.Build{Time: o.Now().UTC().Format(time.RFC3339), Zgap: o.Version}
	y, err := p.Manifest()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(stage, spec.ManifestName), y, 0o644); err != nil {
		return nil, err
	}
	sums, err := checksums(stage)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(stage, ChecksumsFile), sums, 0o644); err != nil {
		return nil, err
	}

	name := p.Name
	if p.Version != "" {
		name += "-" + p.Version
	}
	out := filepath.Join(o.OutDir, name+"-"+goos+"-"+arch+Ext)
	created, err := writePackage(stage, out)
	if err != nil {
		return nil, err
	}
	return created, nil
}

func isURL(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// checkTemplate checks every ${NAME} in a template file, or in each file
// of a template directory, against the package's vars.
func checkTemplate(p *spec.Package, name string) error {
	return filepath.WalkDir(name, func(f string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := p.CheckVars(string(b)); err != nil {
			rel, _ := filepath.Rel(name, f)
			if rel == "." {
				return err
			}
			return fmt.Errorf("%s: %w", filepath.ToSlash(rel), err)
		}
		return nil
	})
}

// fetchFile puts one file source into the stage under rel, checking it
// against want if set, and records where in f.Path.
func fetchFile(ctx context.Context, o CreateOptions, f *spec.File, want, stage, rel string) error {
	dst := filepath.Join(stage, filepath.FromSlash(rel))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	var src string
	if isURL(f.From) {
		u, err := url.Parse(f.From)
		if err != nil {
			return err
		}
		base := path.Base(u.Path)
		if base == "." || base == "/" || base == "" {
			base = "file"
		}
		src = filepath.Join(dst, ".download")
		sum, err := download(ctx, o.HTTP, f.From, src)
		if err != nil {
			return err
		}
		if want != "" && sum != want {
			return fmt.Errorf("sha256 is %s, want %s", sum, want)
		}
		if want == "" {
			fmt.Fprintf(o.Log, "fetch %s (sha256 %s, pin it with sha256:)\n", f.From, sum)
		} else {
			fmt.Fprintf(o.Log, "fetch %s\n", f.From)
		}
		if f.Extract == "" {
			f.Path = rel + "/" + base
			return os.Rename(src, filepath.Join(dst, base))
		}
		defer os.Remove(src)
	} else {
		src = f.From
		if !filepath.IsAbs(src) {
			src = filepath.Join(o.Dir, src)
		}
		st, err := os.Stat(src)
		if err != nil {
			return err
		}
		if st.IsDir() {
			if f.Extract != "" || want != "" || f.Mode != "" {
				return fmt.Errorf("extract, sha256 and mode are for files, %s is a directory", src)
			}
			fmt.Fprintf(o.Log, "copy %s/\n", f.From)
			f.Path, f.Dir = rel+"/dir", true
			return copyTree(src, filepath.Join(dst, "dir"), stage)
		}
		if want != "" {
			sum, err := fileSHA256(src)
			if err != nil {
				return err
			}
			if sum != want {
				return fmt.Errorf("sha256 is %s, want %s", sum, want)
			}
		}
		if f.Extract == "" {
			fmt.Fprintf(o.Log, "copy %s\n", f.From)
			base := filepath.Base(src)
			f.Path = rel + "/" + base
			return copyFile(src, filepath.Join(dst, base), st.Mode().Perm())
		}
	}
	fmt.Fprintf(o.Log, "extract %s from %s\n", f.Extract, f.From)
	isDir, err := extractMember(src, f.Extract, dst)
	if err != nil {
		return err
	}
	if isDir {
		if f.Mode != "" {
			return fmt.Errorf("mode is for files, %s is a directory in the archive", f.Extract)
		}
		f.Path, f.Dir = rel+"/dir", true
		return nil
	}
	f.Path = rel + "/" + path.Base(f.Extract)
	return nil
}

func download(ctx context.Context, c *http.Client, src, dst string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", src, resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA256(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFile(dst, mode, in)
}

func writeFile(dst string, mode fs.FileMode, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, normMode(mode))
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chmod(dst, normMode(mode))
}

// normMode keeps the execute bits and nothing else: package files are
// 0644 or 0755.
func normMode(m fs.FileMode) fs.FileMode {
	if m&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

// copyTree copies src to dst, skipping the stage directory: with source .
// and the package written to the same directory, the stage is inside src.
func copyTree(src, dst, stage string) error {
	stageInfo, err := os.Stat(stage)
	if err != nil {
		return err
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if info, err := d.Info(); err == nil && os.SameFile(info, stageInfo) {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			return copyFile(p, to, info.Mode())
		default:
			return fmt.Errorf("%s: only regular files and directories are supported", p)
		}
	})
}

// checksums lists the sha256 of every regular file under dir, sorted by
// slash path.
func checksums(dir string) ([]byte, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		sum, err := fileSHA256(p)
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i][66:] < lines[j][66:] })
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// writePackage tars and gzips stage into out: zgap.json, checksums.txt,
// then everything else in lexical order.
func writePackage(stage, out string) (*Created, error) {
	tmp, err := os.CreateTemp(filepath.Dir(out), ".zgap-package-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(tmp, h))
	tw := tar.NewWriter(gz)
	add := func(rel string, d fs.DirEntry) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: rel, ModTime: info.ModTime().UTC().Truncate(time.Second), Format: tar.FormatPAX}
		if d.IsDir() {
			hdr.Typeflag, hdr.Name, hdr.Mode = tar.TypeDir, rel+"/", 0o755
			return tw.WriteHeader(hdr)
		}
		hdr.Typeflag, hdr.Mode, hdr.Size = tar.TypeReg, int64(normMode(info.Mode())), info.Size()
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(filepath.Join(stage, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	}
	for _, name := range []string{spec.ManifestName, ChecksumsFile} {
		entries, err := os.ReadDir(stage)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Name() == name {
				if err := add(name, e); err != nil {
					return nil, err
				}
			}
		}
	}
	err = filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == stage {
			return err
		}
		rel, err := filepath.Rel(stage, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == spec.ManifestName || rel == ChecksumsFile {
			return nil
		}
		return add(rel, d)
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	st, err := os.Stat(tmp.Name())
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), out); err != nil {
		return nil, err
	}
	return &Created{Path: out, SHA256: hex.EncodeToString(h.Sum(nil)), Size: st.Size()}, nil
}
