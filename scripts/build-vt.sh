#!/bin/sh
# Build an isolated copy of the static C library from a Ghostty checkout.
set -eu
cd "$(dirname "$0")/.."
prefix="$PWD/.build/ghostty"
export ZIG_GLOBAL_CACHE_DIR="$prefix/global" ZIG_LOCAL_CACHE_DIR="$prefix/cache"
cd "${GHOSTTY_SRC:-../ghostty-dec20}"
exec zig build -Demit-lib-vt -Doptimize=ReleaseFast \
  --prefix "$prefix" "$@"
