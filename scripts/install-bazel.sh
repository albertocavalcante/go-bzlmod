#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ $# -lt 1 || $# -gt 2 ]]; then
  echo "Usage: $0 INSTALL_DIRECTORY [BAZEL_VERSION]" >&2
  exit 2
fi

# Digests published alongside each artifact at releases.bazel.build.
version=${2:-7.0.0}
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) platform=linux-x86_64 ;;
  Darwin-arm64) platform=darwin-arm64 ;;
  *)
    echo "Unsupported Bazel test platform" >&2
    exit 1
    ;;
esac
case "$version/$platform" in
  7.0.0/linux-x86_64)
    sha256=8b24f70542f9736e0ccbf9cb3335cb9f049b5a6787f1e5997ed1da80b9bbd46e
    ;;
  7.0.0/darwin-arm64)
    sha256=b1cf1c5783fa3eac60942bf2ec6169cfccecd2fa5a355587d8d35983bc1e1310
    ;;
  8.6.0/linux-x86_64)
    sha256=9860da9c9386bbc023feed8f43af3105d338727d77b644fa6aeca45a4a11957c
    ;;
  8.6.0/darwin-arm64)
    sha256=948a7186641f601c83344b63b88bc6943025585f2bb7f407e19cface5fe4aa3b
    ;;
  9.4.0/linux-x86_64)
    sha256=f7d70d1e2a3d34957b5dfe9c6af5951d86067c3ae0da424bbd8418c01fad7685
    ;;
  9.4.0/darwin-arm64)
    sha256=e5c965578ee480a1f1ada75f8679db1e32a1b1a6740a5c11100b8f9cbc803266
    ;;
  *)
    echo "Unsupported Bazel test version $version" >&2
    exit 1
    ;;
esac

mkdir -p "$1"
staged=$(mktemp "$1/.bazel.XXXXXX")
trap 'rm -f "$staged"' EXIT
curl --fail --silent --show-error --location \
  "https://releases.bazel.build/$version/release/bazel-$version-$platform" -o "$staged"
printf '%s  %s\n' "$sha256" "$staged" | shasum -a 256 -c -
chmod 700 "$staged"
mv "$staged" "$1/bazel"
