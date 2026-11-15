package bundle

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// extractMember pulls member out of the tar, tar.gz or zip archive src.
// A file lands in dst/<base>; a directory's contents land in dst/dir.
func extractMember(src, member, dst string) (bool, error) {
	member = strings.TrimSuffix(path.Clean(strings.TrimPrefix(member, "./")), "/")
	f, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	magic, _ := br.Peek(512)
	x := &extraction{member: member, dst: dst}
	switch {
	case bytes.HasPrefix(magic, []byte("PK\x03\x04")):
		err = x.zip(src)
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		zr, gerr := gzip.NewReader(br)
		if gerr != nil {
			return false, gerr
		}
		err = x.tar(tar.NewReader(zr))
	case len(magic) >= 262 && string(magic[257:262]) == "ustar":
		err = x.tar(tar.NewReader(br))
	default:
		return false, fmt.Errorf("extract: not a tar, tar.gz or zip archive")
	}
	if err != nil {
		return false, err
	}
	if x.n == 0 {
		return false, fmt.Errorf("extract: %s is not in the archive", member)
	}
	return x.isDir, nil
}

type extraction struct {
	member, dst string
	n           int
	isDir       bool
}

// to maps an archive entry to where it goes, or "" to skip it.
func (x *extraction) to(name string, dir bool) (string, error) {
	to, inDir, err := memberPath(name, x.member, x.dst)
	if err != nil || to == "" {
		return "", err
	}
	if dir && !inDir {
		to, inDir = filepath.Join(x.dst, "dir"), true
	}
	if inDir {
		x.isDir = true
	}
	x.n++
	return to, nil
}

// memberPath maps an archive entry to where it goes under dst, or "" if it
// isn't member or inside it.
func memberPath(name, member, dst string) (string, bool, error) {
	name = strings.TrimSuffix(path.Clean(strings.TrimPrefix(name, "./")), "/")
	if name == member {
		return filepath.Join(dst, path.Base(member)), false, nil
	}
	if member != "." && !strings.HasPrefix(name, member+"/") {
		return "", false, nil
	}
	rel := strings.TrimPrefix(name, member+"/")
	if member == "." {
		rel = name
	}
	if rel == "" || rel == "." || strings.HasPrefix(rel, "../") || rel == ".." || path.IsAbs(rel) {
		return "", false, fmt.Errorf("extract: unsafe entry %q", name)
	}
	return filepath.Join(dst, "dir", filepath.FromSlash(rel)), true, nil
}

func (x *extraction) tar(tr *tar.Reader) error {
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeSymlink, tar.TypeLink:
		default:
			continue
		}
		to, err := x.to(h.Name, h.Typeflag == tar.TypeDir)
		if err != nil || to == "" {
			if err != nil {
				return err
			}
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(to, 0o755)
		case tar.TypeReg:
			err = writeFile(to, fs.FileMode(h.Mode), tr)
		default:
			err = fmt.Errorf("extract: %s is a link; links are not supported", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func (x *extraction) zip(src string) error {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		mode := zf.Mode()
		if !mode.IsDir() && !mode.IsRegular() && mode&fs.ModeSymlink == 0 {
			continue
		}
		to, err := x.to(zf.Name, mode.IsDir())
		if err != nil {
			return err
		}
		if to == "" {
			continue
		}
		switch {
		case mode.IsDir():
			err = os.MkdirAll(to, 0o755)
		case mode.IsRegular():
			var rc io.ReadCloser
			if rc, err = zf.Open(); err == nil {
				err = writeFile(to, mode, rc)
				rc.Close()
			}
		default:
			err = fmt.Errorf("extract: %s is a link; links are not supported", zf.Name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
