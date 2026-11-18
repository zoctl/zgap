// Package spec defines a zgap package: its name, the vars it takes and the
// components it installs, each made of images, files, Kubernetes manifests
// and shell steps. A
// program can build a Package in Go; package yamlspec reads one from
// zgap.yaml. Inside a package archive the definition is zgap.json, so
// reading a package needs only the standard library.
//
// Strings name vars as ${NAME}, as sh does, and every name is checked
// against the package's vars when it's validated and when it's made,
// template contents included, so a typo fails on the connected machine
// instead of on the target. $${ is a literal ${.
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

// Format is the zgap: version this package reads and writes.
const Format = 1

// FileName is the package definition in a package source directory.
const FileName = "zgap.yaml"

// ManifestName is the package definition at the start of every package
// archive, written by zgap create with the build recorded.
const ManifestName = "zgap.json"

// The built-in vars. OSVar, ArchVar, NameVar and VersionVar are known when
// the package is made, so from and extract may use them; the rest only at
// deploy.
const (
	OSVar        = "ZGAP_OS"
	ArchVar      = "ZGAP_ARCH"
	NameVar      = "ZGAP_NAME"
	VersionVar   = "ZGAP_VERSION"
	ComponentVar = "ZGAP_COMPONENT"
	// RegistryVar is host[:port][/prefix] when images go to a registry,
	// else empty.
	RegistryVar = "ZGAP_REGISTRY"
)

// Package is a zgap.yaml, or the zgap.json in a package.
type Package struct {
	Zgap        int         `json:"zgap" yaml:"zgap"`
	Name        string      `json:"name" yaml:"name"`
	Version     string      `json:"version,omitempty" yaml:"version,omitempty"`
	Description string      `json:"description,omitempty" yaml:"description,omitempty"`
	OS          string      `json:"os,omitempty" yaml:"os,omitempty"`
	Arch        string      `json:"arch,omitempty" yaml:"arch,omitempty"`
	Vars        Vars        `json:"vars,omitempty" yaml:"vars,omitempty"`
	Components  []Component `json:"components" yaml:"components"`
	Build       *Build      `json:"build,omitempty" yaml:"build,omitempty"`
}

// Build is written by zgap create.
type Build struct {
	Time string `json:"time" yaml:"time"`
	Zgap string `json:"zgap,omitempty" yaml:"zgap,omitempty"`
}

// Vars are set at deploy with --set NAME=value. Actions get them as
// environment variables under the same names.
type Vars map[string]Var

// Var is one var. In zgap.yaml it's its default (DIR: /opt/app), null when
// deploy must set it (PASSWORD:), or a mapping of these fields.
type Var struct {
	Default     string `json:"default,omitempty" yaml:"default,omitempty"`
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Component is a unit of deployment. Every component deploys unless it's
// optional; optional ones deploy when named.
type Component struct {
	Name        string   `json:"name" yaml:"name"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"`
	Optional    bool     `json:"optional,omitempty" yaml:"optional,omitempty"`
	Images      []string `json:"images,omitempty" yaml:"images,omitempty"`
	Files       []File   `json:"files,omitempty" yaml:"files,omitempty"`
	// Manifests are applied to a Kubernetes cluster after the images.
	Manifests []Manifest `json:"manifests,omitempty" yaml:"manifests,omitempty"`
	// Before runs first, After last; Rollback runs if anything fails.
	Before   []Action `json:"before,omitempty" yaml:"before,omitempty"`
	After    []Action `json:"after,omitempty" yaml:"after,omitempty"`
	Rollback []Action `json:"rollback,omitempty" yaml:"rollback,omitempty"`
}

// File is fetched at create time from From (a URL, a local file or a local
// directory) and written to To at deploy time.
type File struct {
	From     string `json:"from" yaml:"from"`
	To       string `json:"to" yaml:"to"`
	SHA256   Sums   `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	Extract  string `json:"extract,omitempty" yaml:"extract,omitempty"`
	Mode     string `json:"mode,omitempty" yaml:"mode,omitempty"`
	Template bool   `json:"template,omitempty" yaml:"template,omitempty"`
	// Images points every image: in the file, YAML or JSON, at the image
	// the deploy loaded or pushed. In a directory it's every .yaml, .yml
	// and .json file.
	Images bool `json:"images,omitempty" yaml:"images,omitempty"`

	// Set by zgap create.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	Dir  bool   `json:"dir,omitempty" yaml:"dir,omitempty"`
}

// Manifest is Kubernetes YAML or JSON, fetched at create time like a file
// (a directory holds every .yaml, .yml and .json file in it) and applied
// to a cluster at deploy time, with every image: pointed at the image the
// deploy loaded or pushed.
type Manifest struct {
	From     string `json:"from" yaml:"from"`
	SHA256   Sums   `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	Extract  string `json:"extract,omitempty" yaml:"extract,omitempty"`
	Template bool   `json:"template,omitempty" yaml:"template,omitempty"`
	// Namespace holds namespaced objects that don't name one, instead of
	// the kubeconfig context's.
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`

	// Set by zgap create.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	Dir  bool   `json:"dir,omitempty" yaml:"dir,omitempty"`
}

// Sums pins a file's sha256: one sum under the key "" for any platform, or
// one per os/arch for a from that names ${ZGAP_OS} or ${ZGAP_ARCH}. In
// zgap.yaml it's a string or a mapping.
type Sums map[string]string

// Sum pins one sum for every platform.
func Sum(sha256 string) Sums { return Sums{"": sha256} }

// For returns the pin for a platform.
func (s Sums) For(goos, arch string) (string, bool) {
	if v, ok := s[""]; ok {
		return v, true
	}
	v, ok := s[goos+"/"+arch]
	return v, ok
}

// Action is a shell command run with sh -c on the target. In zgap.yaml a
// plain string is its run.
type Action struct {
	Run string `json:"run" yaml:"run"`
	Dir string `json:"dir,omitempty" yaml:"dir,omitempty"`
	// Save makes the command's stdout the var Save for the steps after it.
	Save        string `json:"save,omitempty" yaml:"save,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

var (
	nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	// VarName is what a var name may look like.
	VarName    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	platformRE = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)
	sumRE      = regexp.MustCompile(`^[a-f0-9]{64}$`)
	// PlatformPart is what an OS or an architecture may look like.
	PlatformPart = regexp.MustCompile(`^[a-z0-9]+$`)
)

// reserved are environment variables a var would clobber in actions.
var reserved = map[string]bool{
	"CDPATH": true, "ENV": true, "HOME": true, "HOSTNAME": true, "IFS": true, "LANG": true,
	"LOGNAME": true, "OLDPWD": true, "OPTARG": true, "OPTIND": true, "PATH": true, "PS1": true,
	"PS2": true, "PS4": true, "PWD": true, "SHELL": true, "TERM": true, "TMPDIR": true, "USER": true,
}

var createVars = map[string]bool{OSVar: true, ArchVar: true, NameVar: true, VersionVar: true}

// ParseManifest decodes and validates a package's zgap.json. Unknown fields
// and trailing data are errors.
func ParseManifest(b []byte) (*Package, error) {
	var head struct {
		Zgap *int `json:"zgap"`
	}
	if err := json.Unmarshal(b, &head); err == nil && head.Zgap == nil {
		return nil, fmt.Errorf("%s has no zgap: field, the package is from an older zgap: create it again", ManifestName)
	}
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

// Known reports the vars a deploy-time string may name: the built-ins, the
// package's vars and every action's save.
func (p *Package) Known() map[string]bool {
	m := map[string]bool{ComponentVar: true, RegistryVar: true}
	for k := range createVars {
		m[k] = true
	}
	for k := range p.Vars {
		m[k] = true
	}
	for _, c := range p.Components {
		for _, list := range [][]Action{c.Before, c.After, c.Rollback} {
			for _, a := range list {
				if a.Save != "" {
					m[a.Save] = true
				}
			}
		}
	}
	return m
}

// CheckVars reports every ${NAME} in s that isn't a var of the package.
func (p *Package) CheckVars(s string) error { return check(s, p.Known(), "") }

func check(s string, known map[string]bool, hint string) error {
	var bad []string
	for _, r := range Refs(s) {
		if !known[r] && !contains(bad, r) {
			bad = append(bad, r)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	for i, b := range bad {
		bad[i] = "${" + b + "}"
	}
	if hint == "" {
		hint = "declare it under vars, or write $${ for a literal ${"
	}
	return fmt.Errorf("%s: no such var (%s)", strings.Join(bad, ", "), hint)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Validate checks names, paths, modes, pins and every ${NAME}.
func (p *Package) Validate() error {
	if p.Zgap != Format {
		return fmt.Errorf("zgap: %d: this zgap reads zgap: %d", p.Zgap, Format)
	}
	if !nameRE.MatchString(p.Name) {
		return fmt.Errorf("name %q: use lowercase letters, digits and dashes", p.Name)
	}
	if strings.ContainsAny(p.Version, "/\\ ") {
		return fmt.Errorf("version %q: no slashes or spaces", p.Version)
	}
	for field, v := range map[string]string{"os": p.OS, "arch": p.Arch} {
		if v != "" && !PlatformPart.MatchString(v) {
			return fmt.Errorf("%s %q: use lowercase letters and digits", field, v)
		}
	}
	for _, k := range sortedKeys(p.Vars) {
		if err := varName(k); err != nil {
			return fmt.Errorf("vars: %w", err)
		}
		if v := p.Vars[k]; v.Required && v.Default != "" {
			return fmt.Errorf("vars: %s has a default, so it can't be required", k)
		}
	}
	if len(p.Components) == 0 {
		return fmt.Errorf("no components")
	}
	known := p.Known()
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
			if err := f.validate(known); err != nil {
				return fmt.Errorf("component %s: files[%d]: %w", c.Name, i, err)
			}
		}
		for i, m := range c.Manifests {
			if err := m.validate(known); err != nil {
				return fmt.Errorf("component %s: manifests[%d]: %w", c.Name, i, err)
			}
		}
		for i, img := range c.Images {
			if strings.TrimSpace(img) == "" {
				return fmt.Errorf("component %s: images[%d] is empty", c.Name, i)
			}
		}
		for step, list := range map[string][]Action{"before": c.Before, "after": c.After, "rollback": c.Rollback} {
			for i, a := range list {
				if strings.TrimSpace(a.Run) == "" {
					return fmt.Errorf("component %s: %s[%d] runs nothing", c.Name, step, i)
				}
				if a.Save != "" {
					if err := varName(a.Save); err != nil {
						return fmt.Errorf("component %s: %s[%d]: save: %w", c.Name, step, i, err)
					}
				}
				if err := check(a.Dir, known, ""); err != nil {
					return fmt.Errorf("component %s: %s[%d]: dir: %w", c.Name, step, i, err)
				}
			}
		}
	}
	return nil
}

func varName(k string) error {
	switch {
	case !VarName.MatchString(k):
		return fmt.Errorf("%q: use uppercase letters, digits and underscores", k)
	case strings.HasPrefix(k, "ZGAP_"):
		return fmt.Errorf("%s: ZGAP_ names are zgap's own", k)
	case reserved[k]:
		return fmt.Errorf("%s would replace the shell's own %s in actions", k, k)
	}
	return nil
}

func (m Manifest) validate(known map[string]bool) error {
	if err := validateSource(m.From, m.Extract, m.SHA256); err != nil {
		return err
	}
	if err := check(m.Namespace, known, ""); err != nil {
		return fmt.Errorf("namespace: %w", err)
	}
	if m.Namespace != "" && !strings.Contains(m.Namespace, "${") && (!nameRE.MatchString(m.Namespace) || len(m.Namespace) > 63) {
		return fmt.Errorf("namespace %q: use at most 63 lowercase letters, digits and dashes", m.Namespace)
	}
	return nil
}

func (f File) validate(known map[string]bool) error {
	if err := validateSource(f.From, f.Extract, f.SHA256); err != nil {
		return err
	}
	if f.To == "" {
		return fmt.Errorf("to is required")
	}
	if !strings.HasPrefix(f.To, "/") && !strings.HasPrefix(f.To, "${") {
		return fmt.Errorf("to %q must be absolute", f.To)
	}
	if err := check(f.To, known, ""); err != nil {
		return fmt.Errorf("to: %w", err)
	}
	if f.Mode != "" {
		if _, err := ParseMode(f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// validateSource checks what create reads: from, extract and the pins.
func validateSource(from, extract string, sums Sums) error {
	if from == "" {
		return fmt.Errorf("from is required")
	}
	const createHint = "from and extract are read when the package is made, when only ${ZGAP_OS}, ${ZGAP_ARCH}, ${ZGAP_NAME} and ${ZGAP_VERSION} are set"
	if err := check(from, createVars, createHint); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if err := check(extract, createVars, createHint); err != nil {
		return fmt.Errorf("extract: %w", err)
	}
	if _, any := sums[""]; any && len(sums) > 1 {
		return fmt.Errorf("sha256: one sum, or one per os/arch, not both")
	}
	for _, k := range sortedKeys(sums) {
		if k != "" && !platformRE.MatchString(k) {
			return fmt.Errorf("sha256 key %q: want os/arch, such as linux/arm64", k)
		}
		if !sumRE.MatchString(sums[k]) {
			return fmt.Errorf("sha256 %q is not 64 lowercase hex digits", sums[k])
		}
	}
	if extract != "" && (path.IsAbs(extract) || path.Clean(extract) == ".." || strings.HasPrefix(path.Clean(extract), "../")) {
		return fmt.Errorf("extract %q must be a relative path inside the archive", extract)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ParseMode parses an octal file mode such as "0755".
func ParseMode(s string) (os.FileMode, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o7777 {
		return 0, fmt.Errorf("mode %q is not an octal file mode", s)
	}
	return os.FileMode(n), nil
}

// ResolveVars gives every var its value: set, else its default. Required
// vars missing from set and names that aren't vars are errors.
func (p *Package) ResolveVars(set map[string]string) (map[string]string, error) {
	var unknown, missing []string
	for _, k := range sortedKeys(set) {
		if _, ok := p.Vars[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s: no such var in %s", strings.Join(unknown, ", "), p.Name)
	}
	vals := map[string]string{}
	for _, k := range sortedKeys(p.Vars) {
		v, ok := set[k]
		if !ok && p.Vars[k].Required {
			missing = append(missing, k)
		}
		if !ok {
			v = p.Vars[k].Default
		}
		vals[k] = v
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s is required: pass --set %s=...", strings.Join(missing, ", "), missing[0])
	}
	return vals, nil
}

// scan splits s into literal text and ${NAME} references. $${ is a
// literal ${; anything else after ${, such as ${1} or ${x:-y}, is text.
func scan(s string, text func(string), ref func(string)) {
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			text(s)
			return
		}
		if i > 0 && s[i-1] == '$' {
			text(s[:i-1] + "${")
			s = s[i+2:]
			continue
		}
		text(s[:i])
		if j := strings.IndexByte(s[i+2:], '}'); j >= 0 && VarName.MatchString(s[i+2:i+2+j]) {
			ref(s[i+2 : i+2+j])
			s = s[i+3+j:]
			continue
		}
		text("${")
		s = s[i+2:]
	}
}

// Refs lists the ${NAME} references in s, in order.
func Refs(s string) []string {
	var refs []string
	scan(s, func(string) {}, func(n string) { refs = append(refs, n) })
	return refs
}

// Expand replaces each ${NAME} in s with vals[NAME]. A name missing from
// vals is an error.
func Expand(s string, vals map[string]string) (string, error) {
	if !strings.Contains(s, "${") {
		return s, nil
	}
	var b strings.Builder
	var missing []string
	scan(s, func(t string) { b.WriteString(t) }, func(n string) {
		v, ok := vals[n]
		if !ok && !contains(missing, n) {
			missing = append(missing, n)
		}
		b.WriteString(v)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("${%s} has no value", strings.Join(missing, "}, ${"))
	}
	return b.String(), nil
}
