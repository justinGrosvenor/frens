#!/usr/bin/env sh
# Install frens to ~/.local/bin (override with PREFIX=/somewhere).
#
# Atomic on purpose: build, then mv the new binary into place (a fresh inode)
# instead of cp-ing over the existing one. A plain `cp` over the installed path
# while running `frens hub-drain` processes still hold that inode invalidates
# the Mach-O signature cache on macOS, and the kernel then SIGKILLs every new
# exec ("Killed: 9"). mv + ad-hoc re-sign avoids that entirely.
set -eu

PREFIX="${PREFIX:-$HOME/.local/bin}"
DIR="$(cd "$(dirname "$0")" && pwd)"

command -v go >/dev/null 2>&1 || { echo "install.sh: go is required" >&2; exit 1; }

mkdir -p "$PREFIX"
go build -o "$DIR/frens" "$DIR"
cp "$DIR/frens" "$PREFIX/frens.new"
chmod +x "$PREFIX/frens.new"
mv -f "$PREFIX/frens.new" "$PREFIX/frens"

# Fresh inode needs its own ad-hoc signature on macOS.
if command -v codesign >/dev/null 2>&1; then
  codesign --force --sign - "$PREFIX/frens" >/dev/null 2>&1 || true
fi

echo "installed frens -> $PREFIX/frens"
"$PREFIX/frens" -h
