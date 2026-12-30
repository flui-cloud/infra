#!/bin/sh
# Lays out the Linux modules the way Flui reads the ones it ships with:
# <folder>/<arch>/<provider>/<version>/, each with its descriptor. Limit the
# architectures with ARCHS.
set -eu
out=${1:?usage: bundle-modules.sh <folder>}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/.."
packed=$(mktemp -d)
trap 'rm -rf "$packed"' EXIT
targets=""
for arch in ${ARCHS:-amd64 arm64}; do targets="$targets linux/$arch"; done
TARGETS="$targets" scripts/build-modules.sh "$packed" >/dev/null
for file in "$packed"/*-linux-*.gz; do
  name=$(basename "$file" .gz) arch=${file##*-linux-}
  arch=${arch%.gz} name=${name%-linux-*}
  go run "./cmd/$name" describe > "$packed/descriptor.json"
  version=$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$packed/descriptor.json")
  home=$out/$arch/${name#flui-provider-}/${version:?no version in the descriptor of $name}
  mkdir -p "$home"
  gunzip -c "$file" > "$home/$name"
  chmod 755 "$home/$name"
  cp "$packed/descriptor.json" "$home/descriptor.json"
  cp "$packed/THIRD_PARTY_LICENCES" "$home/THIRD_PARTY_LICENCES"
  chmod 644 "$home/descriptor.json" "$home/THIRD_PARTY_LICENCES"
done
