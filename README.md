# zgap

zgap packages software on a machine with internet into one tarball, then
installs that tarball on machines without it. It's one static Go binary
with nothing to install on either side, and it installs anywhere, not
only into Kubernetes: this machine, SSH hosts, Docker, Podman, containerd,
k3s, or any OCI registry (and so any cluster that pulls from one). It
applies Kubernetes manifests itself, with their images pointed at where
the deploy put them, so the cluster needs no kubectl and nothing
installed in it.

```
zgap create examples/node-exporter --os linux --arch arm64
zgap verify node-exporter-1.8.2-linux-arm64.zgap
zgap deploy node-exporter-1.8.2-linux-arm64.zgap --sudo --target ops@host1 --target ops@host2
```

## Install

Each [release](https://github.com/zoctl/zgap/releases) has zgap for
macOS (arm64, amd64), Linux (arm64, amd64, arm) and Windows (amd64), with
`checksums.txt`. `install.sh` fetches the latest for this machine, checks
it against `checksums.txt` and puts it in `~/.local/bin`:

```sh
curl -fsSLO https://raw.githubusercontent.com/zoctl/zgap/main/install.sh
sh install.sh   # ZGAP_VERSION=v0.1.0 for another, ZGAP_INSTALL_DIR=... elsewhere
```

Where there's no binary it builds the same tag with Go. The checksums
come from the same release, so they catch a bad download, not a
tampered release. From source, `go install github.com/zoctl/zgap@latest`,
or `make install` in a clone (`BINDIR=...` to change where).

Carry the binary over with the package; the target needs only `sh`,
coreutils and `tar`, plus `sshd` for SSH targets.

Releases: `make check`, then push a `v*` tag. The release workflow runs
the checks on Linux and macOS, `make dist` and publishes `dist/`.

## zgap.yaml

```yaml
zgap: 1                     # format version
name: notes                 # lowercase, digits, dashes
version: 1.0.0
os: linux                   # optional; --os, else this machine's
arch: amd64                 # optional; --arch, else this machine's
vars:
  DIR: /opt/notes           # a default
  DB_PASSWORD:              # no default: deploy needs --set DB_PASSWORD=...
  PORT: {default: "8080", description: where it listens}
components:
  - name: notes
    images:
      - postgres:17-alpine  # pulled for linux/<arch>
    files:
      - from: compose.yaml                 # file or directory next to zgap.yaml
        to: ${DIR}/compose.yaml
        template: true                     # fill ${NAME} in the content
        mode: "0600"
      - from: https://example.com/tool-${ZGAP_VERSION}-${ZGAP_ARCH}.tar.gz
        sha256: 0123...                    # checked at create time
        extract: tool/bin/tool             # a file or directory in a tar, tar.gz or zip
        to: /usr/local/bin/tool
      - from: https://example.com/cli_${ZGAP_OS}_${ZGAP_ARCH}.zip
        sha256:                            # one pin per os/arch; others fail create
          linux/amd64: 4567...
          darwin/arm64: 89ab...
        to: /opt/cli.zip
    before: ["systemctl stop notes || true"]
    after:
      - run: docker compose up -d
        dir: ${DIR}
      - run: hostname
        save: HOST                         # stdout becomes ${HOST}
    rollback: [docker compose down]
  - name: docs
    optional: true                         # only with --with docs
    files: [{from: docs, to: "${DIR}/docs"}]
```

Every component deploys unless it's `optional`; `--with` adds optional
ones and `--only` picks exactly which. A component runs `before`, writes
its files, loads its images, applies its `manifests` (see Kubernetes
below) and runs `after`; if anything fails,
`rollback` runs and the deploy stops. A step is a command string, or a
mapping with `run`, `dir`, `save` and `description`.

`${NAME}` is a var in `to`, `dir`, template contents and actions (which
get every var as an environment variable of the same name, so `$DIR`
works in a command too). Validation and `create` check every `${NAME}`,
templates included, so a typo fails on the connected machine, not on
the target. `$${` is a literal `${`, and anything that isn't `${NAME}`
(`${1}`, `${x:-y}`, `$HOME`) is left alone. `from` and `extract` are read
when the package is made, so they take only the first four built-ins:

| Var | Value |
| --- | --- |
| `ZGAP_OS`, `ZGAP_ARCH` | the package's platform |
| `ZGAP_NAME`, `ZGAP_VERSION` | the package's name and version |
| `ZGAP_COMPONENT` | the component being deployed |
| `ZGAP_REGISTRY` | `host:port/prefix` when `--images` is a registry, else empty |

Var names are uppercase and can't start with `ZGAP_` or replace a shell
variable such as `PATH` or `HOME`.

`examples/` has a release binary with a systemd unit (`node-exporter`), a
Docker Compose app (`compose`), images plus a manifest k3s picks up
(`k3s`), and manifests applied to any cluster through its registry
(`kubernetes`).

## Commands

Flags can go anywhere: `zgap --dry-run deploy pkg.zgap` works too.

`zgap create [dir]` reads `dir/zgap.yaml`, fills the built-ins in each
`from` and `extract` for `--os` and `--arch`, fetches each file
(checking its `sha256` pin for that platform, and printing the sum when
there's none), extracts what `extract` names, checks template vars,
pulls each image for `linux/<arch>` and writes
`<name>-<version>-<os>-<arch>.zgap`. Registry logins come from
`~/.docker/config.json`, credential helpers included. `--plain-http host`
pulls from a registry over http, `--insecure` skips TLS checks.

`zgap inspect <package>` prints the packaged definition as YAML, with
the build time and where each file is in the package.

`zgap verify <package>` reads the whole package against its
`checksums.txt` without writing anything.

`zgap deploy <package>` verifies the package while extracting it, then
installs the selected components on each `--target` in turn: `local`
(the default) or `[ssh://][user@]host[:port]`. Images go where `--images`
says:

| `--images` | What runs on the target |
| --- | --- |
| `docker`, `podman`, `nerdctl` | `docker load` and the like |
| `ctr` | `ctr -n k8s.io images import -` |
| `k3s` | `k3s ctr -n k8s.io images import -` |
| `cmd:<command>` | your command, with the image archive on stdin |
| `https://host:port/prefix` | nothing: zgap pushes from here to the registry |

The image archive is both an OCI layout and a `docker save` archive, so
any of those loaders read it. Registry pushes log in with
`ZGAP_REGISTRY_USERNAME` and `ZGAP_REGISTRY_PASSWORD`, else the Docker
config, and skip blobs the registry has. `--sudo` runs every step on the
target through `sudo -n`. `--dry-run` prints the steps without
connecting.

SSH reads `~/.ssh/config` (`HostName`, `User`, `Port`, `IdentityFile`),
offers keys from `ssh-agent` and `~/.ssh/id_*` (or `--identity`), and
trusts only host keys already in `~/.ssh/known_hosts`
(`--known-hosts`).

`zgap serve <package>` serves the package's images as a read-only
registry on `--addr` (default `:5000`), under both `library/nginx:1.27`
and `docker.io/library/nginx:1.27`, for a mirror or a
`registries.yaml` entry.

## Kubernetes

```yaml
components:
  - name: app
    images: [traefik/whoami:v1.10]
    manifests:
      - from: k8s                    # a file, a directory of .yaml/.yml/.json, a URL
        template: true               # fill ${NAME} first
        namespace: ${NAMESPACE}      # for namespaced objects that name none
      - from: https://example.com/crds.yaml
        sha256: 0123...
    files:
      - from: k3s.yaml               # or drop it where k3s applies it itself
        to: /var/lib/rancher/k3s/server/manifests/app.yaml
        images: true
```

`manifests` are fetched like files at create time and applied at deploy
time from the machine running zgap, not from the target, with
server-side apply (field manager `zgap`), as `kubectl apply
--server-side` would: in file order, a directory's files in name order,
their objects in document order, a `List` as its items. The cluster comes
from `--kubeconfig` (default `$KUBECONFIG`, else `~/.kube/config`) and
`--kube-context`, with its certificates, token, basic auth or exec
credential plugin. A kind the cluster doesn't serve yet, such as one a
CustomResourceDefinition earlier in the list defines, is looked up again
for up to 30 seconds. A field another manager owns fails the apply;
`--force-conflicts` takes it over. With more than one `--target` the
manifests apply once per target, which server-side apply makes a no-op
after the first.

Before a manifest is applied, or a file with `images: true` is written,
every image in it is pointed at where this deploy put it: with a registry
`--images`, `traefik/whoami:v1.10` becomes
`registry:5000/prefix/traefik/whoami:v1.10`; with a loader the name
stays, since that's what the node has. That covers every package image,
whichever component has it, so pass the same `--images` when you apply
manifests to a cluster whose registry the images went to. Any `image:`
value matches, however it's spelled, and so does any other string with
a tag or digest that names a package image, which covers custom
resources. An `image:` naming something the package doesn't have is
logged, since the cluster will try to pull it. Pods should keep
`imagePullPolicy: IfNotPresent` (the default for a tag other than
`latest`) when images are loaded onto the nodes.

There's no Helm: package the `helm` binary and the chart as files and run
`helm install` in `after`. Nothing is installed in the cluster, so pods an
operator makes later with image names of its own aren't rewritten.

## Package format

A gzipped tar, `.zgap`. `zgap.json` (the definition as JSON, so reading a
package needs no YAML parser) is first and `checksums.txt` (sha256 of
every other file, `zgap.json` included) second, so `inspect` reads only
the start. Files sit under `components/<name>/files/<n>/`, manifests under
`components/<name>/manifests/<n>/`, images in an OCI
image layout under `images/` with `org.opencontainers.image.ref.name`
holding each full reference. Opening a package rejects any entry that
isn't in `checksums.txt`, has a different sum, is missing, is a link or
escapes the directory.

## Packages

| Package | What it does |
| --- | --- |
| `spec` | package types, validation, vars and `${NAME}`, the `zgap.json` manifest |
| `spec/yamlspec` | `zgap.yaml` strict parsing and writing (`go.yaml.in/yaml/v3`) |
| `oci` | references, registry client (pull by platform, push, token and basic auth), OCI layout, archive writer, read-only registry server, Docker credentials |
| `oci/ocitest` | in-memory registry and a host-to-handler `http.RoundTripper` for tests |
| `target` | the `Target` interface, the local target, file and tar writes through `sh`, `sudo` |
| `target/sshtarget` | SSH targets: `ssh_config`, agent, keys, known_hosts only (`golang.org/x/crypto`) |
| `bundle` | `Create`, `Open` and `Verify`, `Deploy` |
| `kube` | image rewriting in manifests, kubeconfig, server-side apply; `kube.Cluster` is `DeployOptions.Kube` (`go.yaml.in/yaml/v3`) |

## From Go

`spec`, `bundle`, `oci` and `target`, tests included, import only the
standard library (`TestLibraryIsStdlib` keeps it so), so a program with
no other dependencies can build and install packages itself. Add
`spec/yamlspec` to read `zgap.yaml`, `target/sshtarget` for SSH and
`kube` for manifests.

```go
p := &spec.Package{
	Zgap:    spec.Format,
	Name:    "tool",
	Version: "1.0.0",
	Components: []spec.Component{{
		Name: "tool",
		Files: []spec.File{{
			From:   "https://example.com/tool_${ZGAP_OS}_${ZGAP_ARCH}.zip",
			SHA256: spec.Sums{"linux/arm64": "0123..."},
			To:     "/opt/tool/tool.zip",
		}},
	}},
}
c, err := bundle.Create(ctx, bundle.CreateOptions{Spec: p, OS: "linux", Arch: "arm64"})

// Later, offline:
o, err := bundle.Open(c.Path, "")
defer o.Close()
err = bundle.Deploy(ctx, o, target.Local{}, bundle.DeployOptions{})
```

## Verification

`make check` runs gofmt, a cgo check, `go vet`, `go test -race` and the
cross-compile. Tests use in-process registries and download servers
through an `http.RoundTripper` and an SSH server over a Unix socket
pair, so they open no TCP listener and need no network.

Not verified by the tests: pulls from Docker Hub, GHCR and other real
registries, the archive in real `docker load`, `podman load` and `ctr
import`, SSH to a real host, Windows as a deploy source, and applying to
a real Kubernetes API server (the tests use a fake one) or a real exec
credential plugin.

## Security

Report a hole privately, as `SECURITY.md` says. A package is code: deploy
only ones you trust.

## License

Apache License 2.0 (`LICENSE`), Copyright 2026 Zoxobit LLC. `NOTICE` lists
what's included from others. Contributions are welcome, under the same
license (its section 5).
