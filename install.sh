#!/usr/bin/env sh
# Install from this checkout to ~/.local/bin (override with PREFIX=/somewhere).
set -eu

PREFIX="${PREFIX:-$HOME/.local/bin}"
command -v go >/dev/null 2>&1 || { echo "install.sh: go is required" >&2; exit 1; }
src=$(CDPATH= cd "$(dirname "$0")" && pwd)
mkdir -p "$PREFIX"
PREFIX=$(CDPATH= cd "$PREFIX" && pwd)
[ ! -d "$PREFIX/frens" ] || { echo "install.sh: $PREFIX/frens is a directory" >&2; exit 1; }

# Stage a new inode beside the target so live hubs can keep using the old one.
stage=$(mktemp "$PREFIX/.frens.XXXXXX")
trap 'rm -f "$stage"' EXIT
trap 'exit 1' HUP INT TERM

(
  cd "$src"
  version=
  if [ -e .git ]; then
    version=$(git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --always --dirty) || version=
  fi
  go build -ldflags="-X main.version=$version" -o "$stage" .
)
# After the public flip, Go users can also run:
# go install github.com/justinGrosvenor/frens@latest

if [ "$(uname -s)" = Darwin ]; then
  codesign --force --sign - "$stage" >/dev/null
fi
mv -f "$stage" "$PREFIX/frens"

echo "installed frens -> $PREFIX/frens"
"$PREFIX/frens" -h
