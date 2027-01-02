#!/usr/bin/env bash
# Builds the npx package: build.sh <output.tgz> [version].
# The package name lives only here; people run the package by its address.
set -euo pipefail
name=provider-setup
out=$(realpath -m "$1")
version=${2:-0.0.0}
here=$(cd "$(dirname "$0")" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/package/bin"
cp "$here/cli.js" "$stage/package/cli.js"
chmod 755 "$stage/package/cli.js"
printf '{"name":"%s","version":"%s","bin":{"%s":"cli.js"},"engines":{"node":">=18"}}\n' \
  "$name" "$version" "$name" > "$stage/package/package.json"
cd "$here/../../.."
for target in linux/amd64/linux-x64 linux/arm64/linux-arm64 darwin/amd64/darwin-x64 \
  darwin/arm64/darwin-arm64 windows/amd64/win32-x64.exe windows/arm64/win32-arm64.exe; do
  IFS=/ read -r os arch file <<< "$target"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags '-s -w' \
    -o "$stage/package/bin/$file" ./cmd/provider-setup
done
mkdir -p "$(dirname "$out")"
tar -C "$stage" -czf "$out" package
