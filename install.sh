#!/usr/bin/env sh
# Install frens to ~/.local/bin (override with PREFIX=/somewhere).
#
# Stage on the destination filesystem so active hub drains can keep using
# the old inode while new processes open the signed replacement.
set -eu

PREFIX="${PREFIX:-$HOME/.local/bin}"

command -v go >/dev/null 2>&1 || { echo "install.sh: go is required" >&2; exit 1; }

mkdir -p "$PREFIX"
PREFIX=$(CDPATH= cd "$PREFIX" && pwd)
stage=$(mktemp -d "$PREFIX/.frens.XXXXXX")
trap 'rm -rf "$stage"' EXIT
GOBIN="$stage" go install github.com/justinGrosvenor/frens@latest

# Fresh inode needs its own ad-hoc signature on macOS.
if command -v codesign >/dev/null 2>&1; then
  codesign --force --sign - "$stage/frens" >/dev/null
fi
mv -f "$stage/frens" "$PREFIX/frens"

echo "installed frens -> $PREFIX/frens"
"$PREFIX/frens" -h
