#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
npm ci --prefix web
npm run build --prefix web
mkdir -p dist
stage=$(mktemp -d dist/.one-release.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
# Include dashboard content in the binary build ID so asset-only changes get a new release.
ui_hash=$(find web/out -type f -exec shasum -a 256 {} \; | LC_ALL=C sort | shasum -a 256 | cut -d ' ' -f 1)
for platform in linux-amd64 linux-arm64 darwin-arm64; do
    name="one-$platform"
    bundle="$stage/$name"
    mkdir -p "$bundle/web"
    CGO_ENABLED=0 GOOS="${platform%-*}" GOARCH="${platform#*-}" go build -trimpath -ldflags "-s -w -X metalfleet/internal/one.BuildID=$ui_hash" -o "$bundle/one" ./cmd/one
    cp -R web/out/. "$bundle/web/"
    cp README.md PLAN.md LICENSE "$bundle/"
    cp -R docs "$bundle/"
    COPYFILE_DISABLE=1 tar --no-xattrs -czf "$stage/$name.tar.gz" -C "$stage" "$name"
done
(cd "$stage" && shasum -a 256 one-*.tar.gz > SHA256SUMS)
go build -trimpath -o "$stage/one" ./cmd/one

# Replace complete bundles so a removed page or old static asset cannot ship.
for platform in linux-amd64 linux-arm64 darwin-arm64; do
    name="one-$platform"
    if [ -d "dist/$name" ]; then mv "dist/$name" "$stage/$name.previous"; fi
    mv "$stage/$name" "dist/$name"
    mv "$stage/$name.tar.gz" "dist/$name.tar.gz"
done
mv "$stage/SHA256SUMS" "$stage/one" dist/
node scripts/install-local.mjs dist/one
