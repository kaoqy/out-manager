#!/usr/bin/env bash
set -Eeuo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${ROOT}/dist"
mkdir -p "$OUT"
for arch in amd64 arm64; do
  echo "Building Linux/$arch agent"
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags='-s -w' -o "$OUT/egress-agent-linux-$arch" ./cmd/egress-agent)
done
echo "Building manager"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$OUT/egress-manager" ./cmd/egress-manager)
echo "Built artifacts in $OUT"
