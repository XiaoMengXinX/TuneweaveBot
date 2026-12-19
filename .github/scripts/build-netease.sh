#!/usr/bin/env bash
set -euo pipefail

(
  cd plugins/netease
  GOOS=wasip1 GOARCH=wasm go vet ./...
  go test -race ./...
)

export OUT_DIR=${OUT_DIR:-dist/plugins}
bash build-plugins.sh
wasm="$OUT_DIR/netease.wasm.gz"
info="$OUT_DIR/version.json"
jq -er --arg file "$wasm" '"\(.sha256)  \($file)"' "$info" | sha256sum -c -

# plugin-call 加载压缩包时由宿主校验ABI，再核对发布信息。
go run ./cmd/tuneweavebot plugin-call "$wasm" manifest |
  jq -e --slurpfile info "$info" --arg base "${RELEASE_URL:-}" --arg sha "$GITHUB_SHA" '
    .name == "netease" and
    .version == $info[0].version and .build_time == $info[0].build_time and
    .commit == $sha and .commit == $info[0].commit and
    (if $base == "" then
       (.update_url // "") == "" and (.version_url // "") == ""
     else
       .update_url == ($base + "/netease.wasm.gz") and .version_url == ($base + "/version.json")
     end)'
