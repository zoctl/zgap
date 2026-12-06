# Kubernetes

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
