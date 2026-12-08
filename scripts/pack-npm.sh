#!/usr/bin/env bash
# Assembles the npm package @multi-medium/inkweave in OUTDIR (default dist/npm).
# The Claude plugin starts the server with `npx -y @multi-medium/inkweave@VERSION`.
# Usage: scripts/pack-npm.sh 0.3.0 [OUTDIR]   then: npm publish OUTDIR
set -euo pipefail
version="${1:?usage: $0 VERSION [OUTDIR]}"
version="${version#v}"
root="$(cd "$(dirname "$0")/.." && pwd)"
out="${2:-$root/dist/npm}"

rm -rf "$out"
mkdir -p "$out/bin"
jq --arg v "$version" '.version = $v' "$root/packaging/npm/package.json" > "$out/package.json"
cp "$root/packaging/npm/inkweave.js" "$root/packaging/npm/README.md" "$root/LICENSE" "$out/"
"$root/scripts/build-binaries.sh" "$version" "$out/bin"
