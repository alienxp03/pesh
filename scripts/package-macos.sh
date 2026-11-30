#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?usage: package-macos.sh VERSION [arm64|amd64|all]}
arch=${2:-all}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo 'Expected a version like 0.1.0' >&2; exit 1; }
case "$arch" in arm64|amd64|all) ;; *) echo 'Expected arm64, amd64, or all' >&2; exit 1;; esac
mkdir -p dist
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
for target in arm64 amd64; do
    [[ "$arch" == all || "$arch" == "$target" ]] || continue
    CGO_ENABLED=0 GOOS=darwin GOARCH="$target" go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$stage/pesh" .
    COPYFILE_DISABLE=1 tar -czf "dist/pesh-${version}-darwin-${target}.tar.gz" -C "$stage" pesh
done
