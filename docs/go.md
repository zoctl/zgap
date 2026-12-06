# From Go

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
