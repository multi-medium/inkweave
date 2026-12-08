#!/usr/bin/env bash
# Builds dist/vaultmcp.mcpb: one bundle for macOS, Linux and Windows.
# Usage: scripts/pack-mcpb.sh 0.2.0 [output.mcpb]
set -euo pipefail
version="${1:?usage: $0 VERSION [OUTPUT]}"
version="${version#v}"
root="$(cd "$(dirname "$0")/.." && pwd)"
out="${2:-$root/dist/vaultmcp.mcpb}"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/server" "$(dirname "$out")"

cp "$root/packaging/mcpb/server/vaultmcp.sh" "$work/server/"
cp "$root/LICENSE" "$work/"
jq --arg v "$version" '.version = $v' "$root/packaging/mcpb/manifest.json" > "$work/manifest.json"

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64; do
  os="${target%/*}" arch="${target#*/}"
  bin="$work/server/vaultmcp-$os-$arch"
  [ "$os" = windows ] && bin="$work/server/vaultmcp.exe"
  (cd "$root" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$bin" ./cmd/vaultmcp)
done

npx -y @anthropic-ai/mcpb pack "$work" "$out"
