# Package format

A gzipped tar, `.zgap`. `zgap.json` (the definition as JSON, so reading a
package needs no YAML parser) is first and `checksums.txt` (sha256 of
every other file, `zgap.json` included) second, so `inspect` reads only
the start. Files sit under `components/<name>/files/<n>/`, manifests under
`components/<name>/manifests/<n>/`, images in an OCI
image layout under `images/` with `org.opencontainers.image.ref.name`
holding each full reference. Opening a package rejects any entry that
isn't in `checksums.txt`, has a different sum, is missing, is a link or
escapes the directory.
