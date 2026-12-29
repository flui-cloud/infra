#!/bin/sh
# Builds every provider module for every system into the folder given, each
# compressed, with one SHA256SUMS and the licences of what is inside. Limit the systems with TARGETS.
set -eu
out=${1:?usage: build-modules.sh <folder>}
targets=${TARGETS:-"linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."
for dir in cmd/flui-provider-*; do
  name=$(basename "$dir")
  [ "$name" = flui-provider-fake ] && [ -z "${WITH_FAKE:-}" ] && continue
  # It cannot make anything yet.
  [ "$name" = flui-provider-hetzner ] && [ -z "${WITH_FAKE:-}" ] && continue
  # Flui cannot use these yet.
  [ "$name" = flui-provider-aws ] && [ -z "${WITH_FAKE:-}" ] && continue
  [ "$name" = flui-provider-vultr ] && [ -z "${WITH_FAKE:-}" ] && continue
  [ "$name" = flui-provider-google ] && [ -z "${WITH_FAKE:-}" ] && continue
  [ "$name" = flui-provider-oracle ] && [ -z "${WITH_FAKE:-}" ] && continue
  [ "$name" = flui-provider-azure ] && [ -z "${WITH_FAKE:-}" ] && continue
  [ "$name" = flui-provider-proxmox ] && [ -z "${WITH_FAKE:-}" ] && continue
  # The tag keeps out of the Google Cloud module what it never uses: 5 MB instead of 8.
  for target in $targets; do
    os=${target%/*} arch=${target#*/} file=$out/$name-$os-$arch
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -tags grpcnotrace -trimpath -ldflags="-s -w -buildid=" -o "$file" "./$dir"
    gzip -9nf "$file"
  done
done
scripts/licences.sh > "$out/THIRD_PARTY_LICENCES"
cd "$out"
if command -v sha256sum >/dev/null; then sha256sum ./*.gz; else shasum -a 256 ./*.gz; fi | sed 's# \./# #' > SHA256SUMS
cat SHA256SUMS
