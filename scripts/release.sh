#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
npm ci --prefix web
# Random Next build IDs invalidate every exported page on backend-only releases.
ONE_UI_BUILD_ID=$(find web/app web/design-system web/public web/next.config.ts web/package*.json web/tsconfig.json -type f -exec shasum -a 256 {} + | LC_ALL=C sort | shasum -a 256 | cut -d ' ' -f 1)
export ONE_UI_BUILD_ID
npm run build --prefix web
mkdir -p dist
stage=$(mktemp -d dist/.one-release.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
# Include dashboard content in the binary build ID so asset-only changes get a new release.
ui_hash=$(find web/out -type f -exec shasum -a 256 {} + | LC_ALL=C sort | shasum -a 256 | cut -d ' ' -f 1)
version=${ONE_RELEASE_VERSION:-$(go run ./cmd/one version | cut -d ' ' -f 2)}
printf '%s\n' "$version" | grep -Eq '^[0-9]+[.][0-9]+[.][0-9]+$' || exit 1
for platform in linux-amd64 linux-arm64 darwin-arm64; do
    name="one-$platform"
    bundle="$stage/$name"
    mkdir -p "$bundle/web"
    build() {
        CGO_ENABLED=0 GOOS="${platform%-*}" GOARCH="${platform#*-}" go build -buildvcs=false -trimpath -ldflags "-s -w $1" -o "$bundle/one" ./cmd/one
    }
    build ""
    runtime_id=$(shasum -a 256 "$bundle/one" | cut -d ' ' -f 1)
    build "-X metalfleet/internal/one.Version=$version -X metalfleet/internal/one.RuntimeID=$runtime_id -X metalfleet/internal/one.BuildID=$ui_hash"
    case "$platform" in linux-*)
        mkdir -p "$bundle/linuxvm"
        cp installer/linuxvm/driver.py installer/egress-guest.py "$bundle/linuxvm/"
    esac
    cp -R web/out/. "$bundle/web/"
    cp README.md PLAN.md LICENSE "$bundle/"
    cp -R docs "$bundle/"
    gzip -n -c "$bundle/one" > "$stage/one-cli-$platform.gz"
    node scripts/release-manifest.mjs "$stage" "$version" "$platform" "$ui_hash" "$runtime_id"
    COPYFILE_DISABLE=1 tar --no-xattrs -czf "$stage/$name.tar.gz" -C "$stage" "$name"
done
(cd "$stage" && shasum -a 256 one-*.tar.gz one-cli-* > SHA256SUMS)
node scripts/release-manifest.mjs "$stage" "$version"
go build -trimpath -ldflags "-X metalfleet/internal/one.Version=$version" -o "$stage/one" ./cmd/one

# Replace complete bundles so a removed page or old static asset cannot ship.
for platform in linux-amd64 linux-arm64 darwin-arm64; do
    name="one-$platform"
    if [ -d "dist/$name" ]; then mv "dist/$name" "$stage/$name.previous"; fi
    mv "$stage/$name" "dist/$name"
    mv "$stage/$name.tar.gz" "dist/$name.tar.gz"
done
mv "$stage"/one-cli-* "$stage/SHA256SUMS" "$stage/one-release.json" "$stage/one" dist/
node scripts/install-local.mjs dist/one
