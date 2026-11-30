#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?usage: homebrew-formula.sh VERSION BASE_URL [arm64|amd64|all]}
base=${2:?usage: homebrew-formula.sh VERSION BASE_URL [arm64|amd64|all]}
arch=${3:-all}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
[[ "$base" =~ ^(https://|file:///)[A-Za-z0-9._~/%:+-]+$ ]] || { echo 'Expected an HTTPS or file URL without unescaped spaces' >&2; exit 1; }
case "$arch" in arm64|amd64|all) ;; *) exit 1;; esac
cat <<RUBY
# typed: false
# frozen_string_literal: true

class Pesh < Formula
  desc "Search and resume saved Pi and Codex sessions"
  homepage "https://github.com/alienxp03/pesh"
  version "$version"
  depends_on :macos

RUBY
for target in arm64 amd64; do
    [[ "$arch" == all || "$arch" == "$target" ]] || continue
    name="pesh-${version}-darwin-${target}.tar.gz"
    sum=$(shasum -a 256 "dist/$name" | cut -d ' ' -f 1)
    [[ ${#sum} == 64 ]]
    block=arm
    [[ "$target" == arm64 ]] || block=intel
    cat <<RUBY
  on_${block} do
    url "${base%/}/$name"
    sha256 "$sum"
  end

RUBY
done
cat <<'RUBY'
  def install
    bin.install "pesh"
  end

  test do
    assert_match "pesh #{version}", shell_output("#{bin}/pesh --version")
  end
end
RUBY
