#!/usr/bin/env bash
# Builds one .mcpb per system into OUTDIR. Each bundle contains only that
# system's binary. GitHub Releases publishes the files; nothing is pushed here.
# Usage: scripts/pack-mcpb.sh 0.3.4 [OUTDIR]
set -euo pipefail
version="${1:?usage: $0 VERSION [OUTDIR]}"
version="${version#v}"
root="$(cd "$(dirname "$0")/.." && pwd)"
out="${2:-$root/dist}"
case "$out" in
  *.mcpb) echo "usage: $0 VERSION [OUTDIR]  (OUTDIR is a directory, not a .mcpb file)" >&2; exit 1 ;;
  /*) ;;
  *) out="$PWD/$out" ;;
esac
mkdir -p "$out"

bins="$(mktemp -d)"
work=""
cleanup() { rm -rf "$bins" ${work:+"$work"}; }
trap cleanup EXIT
"$root/scripts/build-binaries.sh" "$version" "$bins"

# goos|goarch|manifest platform|release filename
while IFS='|' read -r goos goarch platform asset; do
  [ -n "$goos" ] || continue
  work="$(mktemp -d)"
  mkdir -p "$work/server"
  ext=""
  [ "$goos" = windows ] && ext=".exe"
  bin="inkweave-$goos-$goarch$ext"
  cp "$bins/$bin" "$work/server/$bin"
  cp "$root/LICENSE" "$work/"
  if [ "$goos" = windows ]; then
    entry="server/$bin"
    jq --arg v "$version" --arg p "$platform" --arg e "$entry" \
      '.version = $v
       | .compatibility.platforms = [$p]
       | .server.entry_point = $e
       | .server.mcp_config.command = ("${__dirname}/" + $e)
       | .server.mcp_config.args = []
       | del(.server.mcp_config.platform_overrides)' \
      "$root/packaging/mcpb/manifest.json" > "$work/manifest.json"
  else
    cp "$root/packaging/mcpb/server/inkweave.sh" "$work/server/"
    chmod +x "$work/server/$bin" "$work/server/inkweave.sh"
    jq --arg v "$version" --arg p "$platform" \
      '.version = $v
       | .compatibility.platforms = [$p]
       | del(.server.mcp_config.platform_overrides)' \
      "$root/packaging/mcpb/manifest.json" > "$work/manifest.json"
  fi
  npx -y @anthropic-ai/mcpb pack "$work" "$out/$asset"
  rm -rf "$work"
  work=""
done <<'EOF'
darwin|arm64|darwin|inkweave-mac-apple-silicon.mcpb
darwin|amd64|darwin|inkweave-mac-intel.mcpb
windows|amd64|win32|inkweave-windows.mcpb
windows|arm64|win32|inkweave-windows-arm.mcpb
linux|amd64|linux|inkweave-linux.mcpb
linux|arm64|linux|inkweave-linux-arm.mcpb
EOF
