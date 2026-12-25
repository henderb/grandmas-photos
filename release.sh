#!/usr/bin/env bash
# Publish the next version. Installed copies pick it up within about six hours
# of being open, and use it the next time they start.
set -euo pipefail
cd "$(dirname "$0")"
repo=henderb/grandmas-photos
notes=${1:-"Small improvements."}
[[ -z $(git status --porcelain) ]] || { echo "Commit your changes first."; exit 1; }
[[ $(go run ./cmd/sign key) == "$(cat update.pub)" ]] || { echo "Your update key doesn't match update.pub."; exit 1; }
go vet ./... && GOOS=windows go vet . && go test ./...
last=$(gh release list -R $repo --limit 100 --json tagName --jq '[.[].tagName | ltrimstr("v") | tonumber] | max // 0')
next=$((last + 1))
./build.sh $next https://github.com/$repo/releases/latest/download/update.json
go run ./cmd/sign release $next dist/GrandmasPhotos.exe dist/update.json
git push origin main
gh release create v$next -R $repo --target "$(git rev-parse HEAD)" --title "Version $next" --notes "$notes" --latest dist/GrandmasPhotos.exe dist/update.json
