# Commands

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
