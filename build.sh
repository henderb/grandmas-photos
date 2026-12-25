#!/usr/bin/env bash
# Build the Windows program. Usage: ./build.sh [version] [update-url]
set -euo pipefail
cd "$(dirname "$0")"
version=${1:-0} url=${2:-}
go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --icon winres/icon.png --manifest gui \
  --product-name "Grandma's Photos" --file-description "Grandma's Photos" --original-filename GrandmasPhotos.exe \
  --product-version "$version.0.0.0" --file-version "$version.0.0.0"
mkdir -p dist
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -H=windowsgui -X main.version=$version -X main.updateURL=$url" -o dist/GrandmasPhotos.exe .
ls -l dist/GrandmasPhotos.exe
