# Build and release

`make check` runs the Go pins, gofmt, a cgo check, `go vet`, `go test
-race` and the cross-compile. Tests use in-process registries and download servers
through an `http.RoundTripper` and an SSH server over a Unix socket
pair, so they open no TCP listener and need no network.

go.mod's `toolchain` line is the Go that CI and a release build with,
and `everything.hcl` pins the one everything's actions fetch. A new Go
release moves both, and `make check` fails while they differ:

```sh
go get toolchain@go1.27.6
# version = "1.27.6" in everything.hcl, then:
everything lock -upgrade
```

Releases: `make check`, then push a `v*` tag. The release workflow runs
the checks on Linux and macOS, `make dist` and publishes `dist/`.

Not verified by the tests: pulls from Docker Hub, GHCR and other real
registries, the archive in real `docker load`, `podman load` and `ctr
import`, SSH to a real host, Windows as a deploy source, and applying to
a real Kubernetes API server (the tests use a fake one) or a real exec
credential plugin.
