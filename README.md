# zgap

zgap packages software on a machine with internet into one tarball, then
installs that tarball on machines without it. It's one static Go binary
with nothing to install on either side, and it installs anywhere, not
only into Kubernetes: this machine, SSH hosts, Docker, Podman, containerd,
k3s, or any OCI registry (and so any cluster that pulls from one).

```
zgap create examples/node-exporter --os linux --arch arm64
zgap verify zgap-node-exporter-linux-arm64-1.8.2.tar.gz
zgap deploy zgap-node-exporter-linux-arm64-1.8.2.tar.gz --sudo --target ops@host1 --target ops@host2
```

## Install

`make install` builds `zgap` into `~/.local/bin` (`BINDIR=...` to change
it). `make dist` builds it for macOS, Linux (arm64, amd64, arm) and
Windows into `dist/` with `SHA256SUMS`. Carry the binary over with the
package; the target needs only `sh`, coreutils and `tar`, plus `sshd` for
SSH targets.

## zgap.yaml

```yaml
kind: ZgapPackage
metadata:
  name: notes               # lowercase, digits, dashes
  version: 1.0.0
  os: linux                 # optional; --os, else this machine's
  architecture: amd64       # optional; --arch, else this machine's
variables:
  - name: DIR
    default: /opt/notes
  - name: DB_PASSWORD
    required: true          # deploy fails without --set DB_PASSWORD=...
components:
  - name: notes
    required: true          # always deployed
    images:
      - postgres:17-alpine  # pulled for linux/<arch>
    files:
      - source: compose.yaml               # file or directory next to zgap.yaml
        target: "###ZGAP_VAR_DIR###/compose.yaml"
        template: true                     # render ###ZGAP_...### in the content
        mode: "0600"
      - source: https://example.com/tool-###ZGAP_ARCH###.tar.gz
        sha256: 0123...                    # checked at create time
        extract: tool/bin/tool             # a file or directory in a tar, tar.gz or zip
        target: /usr/local/bin/tool
      - source: https://example.com/cli_###ZGAP_OS###_###ZGAP_ARCH###.zip
        sha256s:                           # one pin per os/arch; others fail create
          linux/amd64: 4567...
          darwin/arm64: 89ab...
        target: /opt/cli.zip
    actions:
      before: [{cmd: "systemctl stop notes || true"}]
      after:
        - dir: "###ZGAP_VAR_DIR###"
          cmd: docker compose up -d
        - cmd: hostname
          setVariable: HOST                # stdout becomes $ZGAP_VAR_HOST
      onFailure: [{cmd: "docker compose down"}]
```

A component deploys when it's `required`, when it's `default` and
`--components` isn't given, or when `--components` names it. Its order is
`before` actions, files, images, `after` actions; if any of them fails,
`onFailure` runs and the deploy stops.

File targets must be absolute once rendered. Quote values that start with
`###`, YAML reads an unquoted one as a comment. Actions run with `sh -c`
on the target and see these, which templates and targets get as
`###NAME###`:

| Name | Value |
| --- | --- |
| `ZGAP_VAR_<NAME>` | each variable, and each `setVariable` |
| `ZGAP_PACKAGE_NAME`, `ZGAP_PACKAGE_VERSION` | from metadata |
| `ZGAP_OS`, `ZGAP_ARCH` | the package OS and architecture |
| `ZGAP_COMPONENT` | the component being deployed |
| `ZGAP_REGISTRY` | `host:port/prefix` when `--images` is a registry |

`examples/` has a release binary with a systemd unit (`node-exporter`), a
Docker Compose app (`compose`), and images plus a manifest for k3s
(`k3s`).

## Commands

Flags can go anywhere: `zgap --dry-run deploy pkg.tar.gz` works too.

`zgap create [dir]` reads `dir/zgap.yaml`, fills `###ZGAP_OS###` and
`###ZGAP_ARCH###` in file sources and `extract` from `--os` and `--arch`,
downloads each file source (checking `sha256`, or the `sha256s` entry
for that platform, and printing the sum when there's no pin), extracts
what `extract` names, pulls each image for `linux/<arch>` and writes
`zgap-<name>-<os>-<arch>-<version>.tar.gz`. Registry logins come from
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

## Package format

A gzipped tar. `zgap.json` (the definition as JSON, so reading a
package needs no YAML parser) is first and `checksums.txt` (sha256 of
every other file, `zgap.json` included) second, so `inspect` reads only
the start. Files sit under `components/<name>/files/<n>/`, images in an OCI
image layout under `images/` with `org.opencontainers.image.ref.name`
holding each full reference. Opening a package rejects any entry that
isn't in `checksums.txt`, has a different sum, is missing, is a link or
escapes the directory.

## Packages

| Package | What it does |
| --- | --- |
| `spec` | package types, validation, variables, templates, the `zgap.json` manifest |
| `spec/yamlspec` | `zgap.yaml` strict parsing and writing (`go.yaml.in/yaml/v3`) |
| `oci` | references, registry client (pull by platform, push, token and basic auth), OCI layout, archive writer, read-only registry server, Docker credentials |
| `oci/ocitest` | in-memory registry and a host-to-handler `http.RoundTripper` for tests |
| `target` | the `Target` interface, the local target, file and tar writes through `sh`, `sudo` |
| `target/sshtarget` | SSH targets: `ssh_config`, agent, keys, known_hosts only (`golang.org/x/crypto`) |
| `bundle` | `Create`, `Open` and `Verify`, `Deploy` |

## From Go

`spec`, `bundle`, `oci` and `target`, tests included, import only the
standard library (`TestLibraryIsStdlib` keeps it so), so a program with
no other dependencies can build and install packages itself. Add
`spec/yamlspec` to read `zgap.yaml`, `target/sshtarget` for SSH.

```go
p := &spec.Package{
	Kind:     spec.Kind,
	Metadata: spec.Metadata{Name: "tool", Version: "1.0.0"},
	Components: []spec.Component{{
		Name: "tool", Required: true,
		Files: []spec.File{{
			Source:  "https://example.com/tool_###ZGAP_OS###_###ZGAP_ARCH###.zip",
			SHA256s: map[string]string{"linux/arm64": "0123..."},
			Target:  "/opt/tool/tool.zip",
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
import`, SSH to a real host, and Windows as a deploy source.
