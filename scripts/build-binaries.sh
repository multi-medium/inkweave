#!/usr/bin/env bash
# Builds inkweave-<os>-<arch>[.exe] for every supported platform into OUTDIR.
# The MCPB bundle and the npm package both ship these files.
# Usage: scripts/build-binaries.sh VERSION OUTDIR
set -euo pipefail
version="${1:?usage: $0 VERSION OUTDIR}"
version="${version#v}"
out="${2:?usage: $0 VERSION OUTDIR}"
root="$(cd "$(dirname "$0")/.." && pwd)"
mkdir -p "$out"
out="$(cd "$out" && pwd)"

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${target%/*}" arch="${target#*/}" ext=""
  [ "$os" = windows ] && ext=".exe"
  (cd "$root" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/inkweave-$os-$arch$ext" ./cmd/inkweave)
done
