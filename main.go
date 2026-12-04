// Command zgap packages software on a connected machine and installs it on
// machines that aren't: this one, SSH hosts, container runtimes and
// registries, so Kubernetes and Nomad nodes too.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zoctl/zgap/bundle"
	"github.com/zoctl/zgap/kube"
	"github.com/zoctl/zgap/oci"
	"github.com/zoctl/zgap/spec"
	"github.com/zoctl/zgap/spec/yamlspec"
	"github.com/zoctl/zgap/target"
	"github.com/zoctl/zgap/target/sshtarget"
)

var version = "dev"

const usage = `zgap packages software on a connected machine and installs it on machines
that aren't.

  zgap create [dir]          fetch what dir/zgap.yaml names into one package
  zgap inspect <package>     print a package's definition as zgap.yaml
  zgap verify <package>      check every file in a package against its checksums
  zgap deploy <package>      install a package here, over SSH, into a container
                             runtime, a registry or a Kubernetes cluster
  zgap serve <package>       serve a package's images as a read-only registry
  zgap version               print the version

Run zgap <command> -h for its flags.
`

var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "zgap:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errUsage
	}
	cmd, args := command(args)
	switch cmd {
	case "create":
		return create(ctx, args, stderr)
	case "inspect":
		return inspect(args, stdout, stderr)
	case "verify":
		return verify(args, stdout, stderr)
	case "deploy":
		return deploy(ctx, args, stdout, stderr)
	case "serve":
		return serve(ctx, args, stderr)
	case "version":
		fmt.Fprintln(stdout, "zgap", version)
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	fmt.Fprintf(stderr, "zgap: unknown command %q\n\n%s", cmd, usage)
	return errUsage
}

var commands = map[string]bool{"create": true, "inspect": true, "verify": true, "deploy": true, "serve": true, "version": true}

// boolFlags are the flags, across every command, that take no value.
// TestBoolFlags checks the list against each command's flags.
var boolFlags = map[string]bool{"insecure": true, "sudo": true, "dry-run": true, "force-conflicts": true, "h": true, "help": true}

// command splits off the command. Flags may come before it, as in
// zgap --dry-run deploy pkg: they go to the command, which takes flags
// anywhere. A flag's value is never the command, so with
// zgap --target create deploy pkg, create is a host.
func command(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			if commands[a] || i == 0 {
				return a, append(append([]string{}, args[:i]...), args[i+1:]...)
			}
			break
		}
		name := strings.TrimLeft(a, "-")
		if !strings.Contains(name, "=") && !boolFlags[name] {
			i++ // skip the value
		}
	}
	return args[0], args[1:]
}

// list is a repeatable string flag.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func newFlags(name, args string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: zgap %s %s\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

// parse lets flags come before or after the positional arguments.
func parse(fs *flag.FlagSet, args []string, min, max int) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		if args[0] == "--" {
			pos = append(pos, args[1:]...)
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if len(pos) < min || len(pos) > max {
		fs.Usage()
		return nil, errUsage
	}
	return pos, nil
}

func httpClient(insecure bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &http.Client{Transport: tr}
}

func create(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlags("create", "[dir]", stderr)
	out := fs.String("o", ".", "directory to write the package to")
	goos := fs.String("os", "", "OS to package files for, filling ${ZGAP_OS} (default the package's os, else this machine's)")
	arch := fs.String("arch", "", "architecture to package for, filling ${ZGAP_ARCH} and pulling linux/<arch> images (default the package's arch, else this machine's)")
	plain := fs.String("plain-http", "", "comma-separated registries to pull from over http")
	insecure := fs.Bool("insecure", false, "skip TLS verification for downloads and registries")
	pos, err := parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	p, err := yamlspec.Load(filepath.Join(dir, spec.FileName))
	if err != nil {
		return err
	}
	hc := httpClient(*insecure)
	images := &oci.Client{HTTP: hc, Credentials: oci.DockerConfig(), PlainHTTP: map[string]bool{}}
	for _, r := range strings.Split(*plain, ",") {
		if r = strings.TrimSpace(r); r != "" {
			images.PlainHTTP[r] = true
		}
	}
	c, err := bundle.Create(ctx, bundle.CreateOptions{
		Spec: p, Dir: dir, OutDir: *out, OS: *goos, Arch: *arch, HTTP: hc, Images: images,
		Log: stderr, Version: version,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "wrote %s (%s, sha256 %s)\n", c.Path, size(c.Size), c.SHA256)
	return nil
}

func inspect(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("inspect", "<package>", stderr)
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	p, err := bundle.ReadSpec(pos[0])
	if err != nil {
		return err
	}
	b, err := yamlspec.Marshal(p)
	if err != nil {
		return err
	}
	_, err = stdout.Write(b)
	return err
}

func verify(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("verify", "<package>", stderr)
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	p, err := bundle.Verify(pos[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s: ok, %s %s for %s/%s\n", pos[0], p.Name, p.Version, p.OS, p.Arch)
	return nil
}

func deploy(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("deploy", "<package>", stderr)
	var targets, sets, identities list
	fs.Var(&targets, "target", "where to install: local, or [ssh://][user@]host[:port] (repeatable, default local)")
	fs.Var(&sets, "set", "NAME=value for one of the package's vars (repeatable)")
	with := fs.String("with", "", "comma-separated optional components to deploy as well")
	only := fs.String("only", "", "comma-separated components to deploy instead of every one that isn't optional")
	images := fs.String("images", "", "where images go: docker, podman, nerdctl, ctr, k3s, cmd:<command reading an archive on stdin>, or a registry URL like https://registry:5000/prefix")
	sudo := fs.Bool("sudo", false, "run everything on the target through sudo -n")
	fs.Var(&identities, "identity", "SSH private key (repeatable, default ssh_config IdentityFile, then ~/.ssh/id_*)")
	knownHosts := fs.String("known-hosts", "", "known_hosts file (default ~/.ssh/known_hosts)")
	insecure := fs.Bool("insecure", false, "skip TLS verification when pushing to a registry")
	dryRun := fs.Bool("dry-run", false, "print what would happen without connecting to the target")
	tmp := fs.String("tmp", "", "directory to extract the package in (default the system temporary directory)")
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig for applying manifests (default $KUBECONFIG, else ~/.kube/config)")
	kubeContext := fs.String("kube-context", "", "kubeconfig context to apply manifests in (default its current-context)")
	force := fs.Bool("force-conflicts", false, "take over manifest fields another field manager owns instead of failing")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	set := map[string]string{}
	for _, s := range sets {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return fmt.Errorf("--set %q: want NAME=value", s)
		}
		set[k] = v
	}
	dest, err := bundle.ParseImageDest(*images)
	if err != nil {
		return err
	}
	cluster := &kube.Cluster{Context: *kubeContext, Force: *force, Log: stderr}
	if *kubeconfig != "" {
		cluster.Kubeconfig = filepath.SplitList(*kubeconfig)
	}
	opts := bundle.DeployOptions{With: names(*with), Only: names(*only), Set: set, Images: dest, Kube: cluster, DryRun: *dryRun, Stdout: stdout, Stderr: stderr, Log: stderr}
	if dest.Registry != "" {
		opts.Registry = &oci.Client{
			HTTP:        httpClient(*insecure),
			Credentials: oci.Env(dest.Registry, oci.DockerConfig()),
			PlainHTTP:   map[string]bool{dest.Registry: dest.PlainHTTP},
		}
	}

	o, err := bundle.Open(pos[0], *tmp)
	if err != nil {
		return err
	}
	defer o.Close()
	if *dryRun {
		return bundle.Deploy(ctx, o, nil, opts)
	}
	if len(targets) == 0 {
		targets = list{"local"}
	}
	for _, name := range targets {
		t, err := dial(ctx, name, sshtarget.Options{IdentityFiles: identities, KnownHosts: *knownHosts})
		if err != nil {
			return err
		}
		if *sudo {
			t = target.Sudo(t)
		}
		err = bundle.Deploy(ctx, o, t, opts)
		t.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func names(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func dial(ctx context.Context, name string, o sshtarget.Options) (target.Target, error) {
	if name == "local" {
		return target.Local{}, nil
	}
	return sshtarget.Dial(ctx, name, o)
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlags("serve", "<package>", stderr)
	addr := fs.String("addr", ":5000", "address to listen on")
	tmp := fs.String("tmp", "", "directory to extract the package in (default the system temporary directory)")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	o, err := bundle.Open(pos[0], *tmp)
	if err != nil {
		return err
	}
	defer o.Close()
	if !o.HasImages() {
		return fmt.Errorf("%s has no images", pos[0])
	}
	s, err := oci.NewServer(o.Layout())
	if err != nil {
		return err
	}
	for _, img := range s.Images() {
		fmt.Fprintf(stderr, "serving %s\n", img)
	}
	srv := &http.Server{Addr: *addr, Handler: s, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	fmt.Fprintf(stderr, "registry on %s, read-only, ctrl-c stops it\n", *addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shut)
	}
}

func size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
