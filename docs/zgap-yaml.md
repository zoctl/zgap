# zgap.yaml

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
its files, loads its images, applies its `manifests`
([kubernetes.md](kubernetes.md)) and runs `after`; if anything fails,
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
