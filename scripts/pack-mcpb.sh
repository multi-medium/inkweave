#!/usr/bin/env bash
# Builds dist/inkweave.mcpb: one bundle for macOS, Linux and Windows.
# Usage: scripts/pack-mcpb.sh 0.3.0 [output.mcpb]
set -euo pipefail
version="${1:?usage: $0 VERSION [OUTPUT]}"
version="${version#v}"
root="$(cd "$(dirname "$0")/.." && pwd)"
out="${2:-$root/dist/inkweave.mcpb}"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/server" "$(dirname "$out")"

cp "$root/packaging/mcpb/server/inkweave.sh" "$work/server/"
cp "$root/LICENSE" "$work/"
jq --arg v "$version" '.version = $v' "$root/packaging/mcpb/manifest.json" > "$work/manifest.json"
"$root/scripts/build-binaries.sh" "$version" "$work/server"

npx -y @anthropic-ai/mcpb pack "$work" "$out"
