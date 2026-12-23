#!/bin/sh
# Copies the licenses of everything compiled into the image to the given directory.
set -eu

out=$1
mkdir -p "$out/go"
cp LICENSE "$out/MediaManager.txt"
cp internal/web/assets/LICENSES.md "$out/web-assets.md"
cp "$(go env GOROOT)/LICENSE" "$out/go/LICENSE"

go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/mediamanager ./cmd/container-init |
  sort -u | while read -r module dir; do
    mkdir -p "$out/$module"
    found=0
    for file in "$dir"/LICENSE* "$dir"/COPYING* "$dir"/NOTICE*; do
      [ -f "$file" ] || continue
      cp "$file" "$out/$module/"
      found=1
    done
    if [ "$found" = 0 ]; then
      echo "no license file found for $module" >&2
      exit 1
    fi
  done
