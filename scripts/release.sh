#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
npm ci --prefix web
npm run build --prefix web
mkdir -p dist
# Include dashboard content in the binary build ID so asset-only changes get a new release.
ui_hash=$(find web/out -type f -exec shasum -a 256 {} \; | LC_ALL=C sort | shasum -a 256 | cut -d ' ' -f 1)
for arch in amd64 arm64; do
    bundle="dist/one-linux-$arch"
    mkdir -p "$bundle"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-s -w -X metalfleet/internal/one.BuildID=$ui_hash" -o "$bundle/one" ./cmd/one
    mkdir -p "$bundle/web"
    cp -R web/out/. "$bundle/web/"
    cp README.md LICENSE "$bundle/"
    cp -R docs "$bundle/"
    tar -czf "dist/one-linux-$arch.tar.gz" -C dist "one-linux-$arch"
done
go build -trimpath -o dist/one ./cmd/one

node scripts/install-local.mjs dist/one
