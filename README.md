<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/icon-dark.svg">
  <img src="docs/icon.svg" width="72" alt="">
</picture>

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

## A package

`zgap.yaml`, next to the files it names:

```yaml
zgap: 1
name: node-exporter
version: 1.8.2
os: linux
vars:
  LISTEN: {default: ":9100"}
components:
  - name: node-exporter
    files:
      - from: https://github.com/prometheus/node_exporter/releases/download/v${ZGAP_VERSION}/node_exporter-${ZGAP_VERSION}.${ZGAP_OS}-${ZGAP_ARCH}.tar.gz
        extract: node_exporter-${ZGAP_VERSION}.${ZGAP_OS}-${ZGAP_ARCH}/node_exporter
        to: /usr/local/bin/node_exporter
        mode: "0755"
      - from: node-exporter.service
        to: /etc/systemd/system/node-exporter.service
        template: true
    after:
      - systemctl daemon-reload && systemctl enable --now node-exporter
```

| Command | |
| --- | --- |
| `zgap create [dir]` | fetches what `dir/zgap.yaml` names and writes `<name>-<version>-<os>-<arch>.zgap` |
| `zgap inspect <package>` | prints the packaged definition |
| `zgap verify <package>` | reads the whole package against its `checksums.txt` |
| `zgap deploy <package>` | installs it on each `--target`, `local` or an SSH host; `--images` says where the images go |
| `zgap serve <package>` | serves the package's images as a read-only registry |

`examples/` has a release binary with a systemd unit (`node-exporter`), a
Docker Compose app (`compose`), images plus a manifest k3s picks up
(`k3s`), and manifests applied to any cluster through its registry
(`kubernetes`).

## Docs

| Doc | What's in it |
| --- | --- |
| [docs/zgap-yaml.md](docs/zgap-yaml.md) | every field, components, steps, vars and `${NAME}` |
| [docs/commands.md](docs/commands.md) | each command and its flags, where images go, SSH |
| [docs/kubernetes.md](docs/kubernetes.md) | manifests, server-side apply, images pointed at where they went |
| [docs/format.md](docs/format.md) | what's inside a `.zgap` |
| [docs/go.md](docs/go.md) | zgap as a library, and its packages |
| [docs/development.md](docs/development.md) | `make check`, releases, what the tests don't cover |

## Security

Report a hole privately, as `SECURITY.md` says. A package is code: deploy
only ones you trust.

## License

Apache License 2.0 (`LICENSE`), Copyright 2026 Zoxobit LLC. `NOTICE` lists
what's included from others. Contributions are welcome, under the same
license (its section 5).
