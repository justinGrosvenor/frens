# CLI versions

Use annotated Git tags of the form `vMAJOR.MINOR.PATCH` for CLI releases
(for example, `v0.1.0`). From a Git checkout, `./install.sh` stamps the
binary with `git describe`. Run `frens --version` to see the release tag,
the distance and commit hash after a tag, or the short hash before the first
tag. A modified checkout adds `-dirty`.

A plain `go build` or a versioned `go install` reports the module version
or revision embedded by Go. When building from a source archive without
VCS metadata, supply its version explicitly, for example:

```sh
go build -ldflags="-X main.version=v0.1.0" .
```
