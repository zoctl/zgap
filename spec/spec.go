// Package spec defines a zgap package: metadata, variables and components
// made of files, images and actions. A program can build a Package in Go;
// package yamlspec reads one from zgap.yaml. Inside a package archive the
// definition is zgap.json, so reading a package needs only the standard
// library.
package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kind is the only accepted value of the kind field.
const Kind = "ZgapPackage"

// FileName is the package definition in a package source directory.
const FileName = "zgap.yaml"

// ManifestName is the package definition at the start of every package
// archive, written by zgap create with the build recorded.
const ManifestName = "zgap.json"

// Package is a zgap.yaml, or the zgap.json in a package.
type Package struct {
	Kind       string      `json:"kind" yaml:"kind"`
	Metadata   Metadata    `json:"metadata" yaml:"metadata"`
	Build      *Build      `json:"build,omitempty" yaml:"build,omitempty"`
	Variables  []Variable  `json:"variables,omitempty" yaml:"variables,omitempty"`
	Components []Component `json:"components" yaml:"components"`
}

// Metadata names the package.
type Metadata struct {
	Name         string `json:"name" yaml:"name"`
	Version      string `json:"version,omitempty" yaml:"version,omitempty"`
	Description  string `json:"description,omitempty" yaml:"description,omitempty"`
	OS           string `json:"os,omitempty" yaml:"os,omitempty"`
	Architecture string `json:"architecture,omitempty" yaml:"architecture,omitempty"`
}

// Build is written by zgap create.
type Build struct {
	Timestamp    string `json:"timestamp" yaml:"timestamp"`
	Version      string `json:"version" yaml:"version"`
	OS           string `json:"os" yaml:"os"`
	Architecture string `json:"architecture" yaml:"architecture"`
}

// Variable is set at deploy time with --set NAME=value. Files with template
// true get ###ZGAP_VAR_NAME### replaced, actions get $ZGAP_VAR_NAME.
type Variable struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Default     string `json:"default,omitempty" yaml:"default,omitempty"`
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
}

// Component is a unit of deployment. Required components always deploy,
// default ones deploy when --components isn't given, the rest only by name.
type Component struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Required    bool     `json:"required,omitempty" yaml:"required,omitempty"`
	Default     bool     `json:"default,omitempty" yaml:"default,omitempty"`
	Files       []File   `json:"files,omitempty" yaml:"files,omitempty"`
	Images      []string `json:"images,omitempty" yaml:"images,omitempty"`
	Actions     Actions  `json:"actions,omitzero" yaml:"actions,omitempty"`
}

// File is fetched at create time from Source (a URL, a local file or a local
// directory) and written to Target at deploy time. ###ZGAP_OS### and
// ###ZGAP_ARCH### in Source, SHA256 and Extract become the package's OS and
// architecture at create time.
type File struct {
	Source string `json:"source" yaml:"source"`
	SHA256 string `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	// SHA256s pins one sum per os/arch for a source that names
	// ###ZGAP_OS### or ###ZGAP_ARCH###. Packaging for a platform missing
	// from it is an error.
	SHA256s  map[string]string `json:"sha256s,omitempty" yaml:"sha256s,omitempty"`
	Extract  string            `json:"extract,omitempty" yaml:"extract,omitempty"`
	Target   string            `json:"target" yaml:"target"`
	Mode     string            `json:"mode,omitempty" yaml:"mode,omitempty"`
	Template bool              `json:"template,omitempty" yaml:"template,omitempty"`

	// Set by zgap create.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	Dir  bool   `json:"dir,omitempty" yaml:"dir,omitempty"`
}

// Actions run on the target around a component's files and images.
type Actions struct {
	Before    []Action `json:"before,omitempty" yaml:"before,omitempty"`
	After     []Action `json:"after,omitempty" yaml:"after,omitempty"`
	OnFailure []Action `json:"onFailure,omitempty" yaml:"onFailure,omitempty"`
}

// Action is a shell command run with sh -c on the target.
type Action struct {
	Cmd         string `json:"cmd" yaml:"cmd"`
	Dir         string `json:"dir,omitempty" yaml:"dir,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	SetVariable string `json:"setVariable,omitempty" yaml:"setVariable,omitempty"`
}

var (
	nameRE     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	varRE      = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	platformRE = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)
	// PlatformPart is what an OS or an architecture may look like.
	PlatformPart = regexp.MustCompile(`^[a-z0-9]+$`)
)

// ParseManifest decodes and validates a package's zgap.json. Unknown fields
// and trailing data are errors.
func ParseManifest(b []byte) (*Package, error) {
	var p Package
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("%s: data after the package", ManifestName)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Manifest encodes the package as a zgap.json.
func (p *Package) Manifest() ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Validate checks names, paths, modes and references between fields.
func (p *Package) Validate() error {
	if p.Kind != Kind {
		return fmt.Errorf("kind must be %s, got %q", Kind, p.Kind)
	}
	if !nameRE.MatchString(p.Metadata.Name) {
		return fmt.Errorf("metadata.name %q: use lowercase letters, digits and dashes", p.Metadata.Name)
	}
	if strings.ContainsAny(p.Metadata.Version, "/\\ ") {
		return fmt.Errorf("metadata.version %q: no slashes or spaces", p.Metadata.Version)
	}
	for field, v := range map[string]string{"os": p.Metadata.OS, "architecture": p.Metadata.Architecture} {
		if v != "" && !PlatformPart.MatchString(v) {
			return fmt.Errorf("metadata.%s %q: use lowercase letters and digits", field, v)
		}
	}
	seen := map[string]bool{}
	for _, v := range p.Variables {
		if !varRE.MatchString(v.Name) {
			return fmt.Errorf("variable %q: use uppercase letters, digits and underscores", v.Name)
		}
		if seen[v.Name] {
			return fmt.Errorf("variable %s declared twice", v.Name)
		}
		seen[v.Name] = true
	}
	if len(p.Components) == 0 {
		return fmt.Errorf("no components")
	}
	names := map[string]bool{}
	for _, c := range p.Components {
		if !nameRE.MatchString(c.Name) {
			return fmt.Errorf("component name %q: use lowercase letters, digits and dashes", c.Name)
		}
		if names[c.Name] {
			return fmt.Errorf("component %s declared twice", c.Name)
		}
		names[c.Name] = true
		for i, f := range c.Files {
			if err := f.validate(); err != nil {
				return fmt.Errorf("component %s: files[%d]: %w", c.Name, i, err)
			}
		}
		for i, img := range c.Images {
			if strings.TrimSpace(img) == "" {
				return fmt.Errorf("component %s: images[%d] is empty", c.Name, i)
			}
		}
		for _, list := range [][]Action{c.Actions.Before, c.Actions.After, c.Actions.OnFailure} {
			for _, a := range list {
				if strings.TrimSpace(a.Cmd) == "" {
					return fmt.Errorf("component %s: action without cmd", c.Name)
				}
				if a.SetVariable != "" && !varRE.MatchString(a.SetVariable) {
					return fmt.Errorf("component %s: setVariable %q: use uppercase letters, digits and underscores", c.Name, a.SetVariable)
				}
			}
		}
	}
	return nil
}

func (f File) validate() error {
	if f.Source == "" {
		return fmt.Errorf("source is required")
	}
	if f.Target == "" {
		return fmt.Errorf("target is required (quote a value starting with ###, YAML reads it as a comment)")
	}
	if !strings.HasPrefix(f.Target, "/") && !strings.HasPrefix(f.Target, "###ZGAP_") {
		return fmt.Errorf("target %q must be absolute", f.Target)
	}
	if f.Mode != "" {
		if _, err := ParseMode(f.Mode); err != nil {
			return err
		}
	}
	if f.SHA256 != "" && !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(f.SHA256) {
		return fmt.Errorf("sha256 %q is not 64 lowercase hex digits", f.SHA256)
	}
	for k := range f.SHA256s {
		if !platformRE.MatchString(k) {
			return fmt.Errorf("sha256s key %q: want os/arch, such as linux/arm64", k)
		}
		if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(f.SHA256s[k]) {
			return fmt.Errorf("sha256s %s: %q is not 64 lowercase hex digits", k, f.SHA256s[k])
		}
	}
	if f.SHA256 != "" && len(f.SHA256s) > 0 {
		return fmt.Errorf("use sha256 or sha256s, not both")
	}
	if f.Extract != "" && (path.IsAbs(f.Extract) || path.Clean(f.Extract) == ".." || strings.HasPrefix(path.Clean(f.Extract), "../")) {
		return fmt.Errorf("extract %q must be a relative path inside the archive", f.Extract)
	}
	return nil
}

// ParseMode parses an octal file mode such as "0755".
func ParseMode(s string) (os.FileMode, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o7777 {
		return 0, fmt.Errorf("mode %q is not an octal file mode", s)
	}
	return os.FileMode(n), nil
}

// ResolveVariables merges defaults with set and checks required variables.
// Keys of the result are variable names without the ZGAP_VAR_ prefix.
func (p *Package) ResolveVariables(set map[string]string) (map[string]string, error) {
	vals := map[string]string{}
	declared := map[string]bool{}
	for _, v := range p.Variables {
		declared[v.Name] = true
		if v.Default != "" {
			vals[v.Name] = v.Default
		}
	}
	var unknown []string
	for k, v := range set {
		if !declared[k] {
			unknown = append(unknown, k)
			continue
		}
		vals[k] = v
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown variables: %s", strings.Join(unknown, ", "))
	}
	for _, v := range p.Variables {
		if _, ok := vals[v.Name]; v.Required && !ok {
			return nil, fmt.Errorf("variable %s is required: pass --set %s=...", v.Name, v.Name)
		}
	}
	return vals, nil
}

// Render replaces ###KEY### for every key in vals, for example
// ###ZGAP_VAR_PORT###.
func Render(s string, vals map[string]string) string {
	if !strings.Contains(s, "###") {
		return s
	}
	pairs := make([]string, 0, 2*len(vals))
	for k, v := range vals {
		pairs = append(pairs, "###"+k+"###", v)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}
