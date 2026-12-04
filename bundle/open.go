package bundle

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/zoctl/zgap/oci"
	"github.com/zoctl/zgap/spec"
)

// Opened is a package extracted to a directory with every checksum
// verified.
type Opened struct {
	Dir  string
	Spec *spec.Package
}

// Layout is the package's image layout.
func (o *Opened) Layout() *oci.Layout { return &oci.Layout{Root: filepath.Join(o.Dir, "images")} }

// HasImages reports whether the package holds any image.
func (o *Opened) HasImages() bool {
	_, err := os.Stat(filepath.Join(o.Dir, "images", "index.json"))
	return err == nil
}

// Close removes the extracted directory.
func (o *Opened) Close() error { return os.RemoveAll(o.Dir) }

// Open extracts a package into a new directory under tmp (the system
// temporary directory if empty), checking every file against
// checksums.txt.
func Open(file, tmp string) (*Opened, error) {
	dir, err := os.MkdirTemp(tmp, "zgap-")
	if err != nil {
		return nil, err
	}
	p, err := extract(file, dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &Opened{Dir: dir, Spec: p}, nil
}

// Verify reads a whole package, checking every file against checksums.txt,
// without writing anything.
func Verify(file string) (*spec.Package, error) { return extract(file, "") }

// ReadSpec reads only the zgap.json at the start of a package.
func ReadSpec(file string) (*spec.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr, err := packageReader(f)
	if err != nil {
		return nil, err
	}
	b, err := readEntry(tr, spec.ManifestName)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return spec.ParseManifest(b)
}

func packageReader(f io.Reader) (*tar.Reader, error) {
	zr, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("not a zgap package: %w", err)
	}
	return tar.NewReader(zr), nil
}

func readEntry(tr *tar.Reader, want string) ([]byte, error) {
	h, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("not a zgap package: %w", err)
	}
	if h.Name == spec.FileName && want == spec.ManifestName {
		return nil, fmt.Errorf("made by an older zgap, which put %s first: create it again", spec.FileName)
	}
	if h.Name != want || h.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("not a zgap package: entry %q where %s should be", h.Name, want)
	}
	if h.Size > 16<<20 {
		return nil, fmt.Errorf("%s is %d bytes", want, h.Size)
	}
	return io.ReadAll(tr)
}

// extract unpacks file into dir, or only checks it when dir is empty.
func extract(file, dir string) (*spec.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr, err := packageReader(f)
	if err != nil {
		return nil, err
	}
	specBytes, err := readEntry(tr, spec.ManifestName)
	if err != nil {
		return nil, err
	}
	sumBytes, err := readEntry(tr, ChecksumsFile)
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(sumBytes)), "\n") {
		sum, name, ok := strings.Cut(line, "  ")
		if !ok || len(sum) != 64 {
			return nil, fmt.Errorf("%s: bad line %q", ChecksumsFile, line)
		}
		if err := safeName(name); err != nil {
			return nil, err
		}
		if _, dup := sums[name]; dup {
			return nil, fmt.Errorf("%s lists %s twice", ChecksumsFile, name)
		}
		sums[name] = sum
	}
	seen := map[string]bool{}
	check := func(name, got string) error {
		want, ok := sums[name]
		if !ok {
			return fmt.Errorf("%s is not in %s", name, ChecksumsFile)
		}
		if seen[name] {
			return fmt.Errorf("%s is in the package twice", name)
		}
		seen[name] = true
		if got != want {
			return fmt.Errorf("%s: checksum mismatch: the package is corrupt or was changed", name)
		}
		return nil
	}
	s := sha256.Sum256(specBytes)
	if err := check(spec.ManifestName, hex.EncodeToString(s[:])); err != nil {
		return nil, err
	}
	p, err := spec.ParseManifest(specBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.ManifestName, err)
	}
	if dir != "" {
		if err := os.WriteFile(filepath.Join(dir, spec.ManifestName), specBytes, 0o644); err != nil {
			return nil, err
		}
	}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(h.Name, "/")
		if err := safeName(name); err != nil {
			return nil, err
		}
		to := ""
		if dir != "" {
			to = filepath.Join(dir, filepath.FromSlash(name))
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if to != "" {
				if err := os.MkdirAll(to, 0o755); err != nil {
					return nil, err
				}
			}
		case tar.TypeReg:
			got, err := extractFile(tr, to, os.FileMode(h.Mode))
			if err != nil {
				return nil, err
			}
			if err := check(name, got); err != nil {
				if to != "" {
					os.Remove(to)
				}
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%s: unsupported entry type %q", name, h.Typeflag)
		}
	}
	for name := range sums {
		if !seen[name] {
			return nil, fmt.Errorf("%s is missing from the package", name)
		}
	}
	return p, nil
}

func safeName(name string) error {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
		return fmt.Errorf("unsafe path %q in package", name)
	}
	return nil
}

func extractFile(r io.Reader, to string, mode os.FileMode) (string, error) {
	h := sha256.New()
	if to == "" {
		if _, err := io.Copy(h, r); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	if err := writeFile(to, mode, io.TeeReader(r, h)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
