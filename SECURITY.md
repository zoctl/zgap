# Security

Report a hole privately: on GitHub, this repository's Security tab, then
"Report a vulnerability". Not in a public issue.

You get an answer within a week, and a fix or the reason there won't be
one before anything is made public. Only the latest release is fixed.

## What isn't a hole

- A package is code. `zgap deploy` runs its `before` and `after` actions
  on the target as whoever deploys it, and as root with `--sudo`: deploy
  only packages you trust.
- `checksums.txt` is inside the package. It says the package is whole,
  not who made it.
- `zgap serve` is a registry anyone who reaches its port can read.
