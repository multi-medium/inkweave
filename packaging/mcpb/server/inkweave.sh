#!/bin/sh
# Picks the binary for this OS and CPU inside the MCPB bundle, then replaces itself with it.
dir=$(cd "$(dirname "$0")" && pwd)
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "inkweave: unsupported CPU $(uname -m)" >&2; exit 1 ;;
esac
bin="$dir/inkweave-$os-$arch"
if [ ! -f "$bin" ]; then
  echo "inkweave: no binary for $os/$arch in this bundle" >&2
  exit 1
fi
[ -x "$bin" ] || chmod +x "$bin" 2>/dev/null
exec "$bin" "$@"
