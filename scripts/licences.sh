#!/bin/sh
# Prints the licence of every library inside the provider modules, or inside the
# programs of another Go module: licences.sh [folder] [package]. Whoever hands
# out a program has to hand these out with it.
set -eu
cd "$(dirname "$0")/../${1:-.}"
programs=${2:-./cmd/flui-provider-...}
list=$(mktemp)
trap 'rm -f "$list"' EXIT
for os in linux darwin windows; do
  GOOS=$os go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' "$programs"
done | sort -u > "$list"
printf 'Go\n\n'
cat "$(go env GOROOT)/LICENSE"
while read -r path version dir; do
  found=
  for file in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
    [ -f "$file" ] || continue
    found=1
    printf '\n----------------------------------------\n%s %s\n\n' "$path" "$version"
    cat "$file"
  done
  [ -n "$found" ] || { echo "$path has no licence file." >&2; exit 1; }
done < "$list"
