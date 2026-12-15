#!/bin/bash
# Export committed files into the build directory. Never check out a new
# revision or generate files in the developer's source checkout.
set -euo pipefail
cd "$(dirname "$0")/.."
prefix="$PWD/.build/ghostty"
src=${GHOSTTY_SRC:-../ghostty}
revision=${GHOSTTY_REV:-$(cat scripts/ghostty-revision)}
if [[ ! $revision =~ ^[0-9a-f]{40}$ ]]; then
    echo "GHOSTTY_REV must be a full Git commit ID" >&2
    exit 1
fi

stamp="$prefix/build-info"
info="$revision ReleaseSafe baseline $(zig version) $(uname -sm)"
if [[ ${1:-} == --if-needed ]]; then
    shift
    if [[ -s "$prefix/lib/libghostty-vt.a" && -f "$prefix/include/ghostty/vt/snapshot.h" &&
          -f "$stamp" && $(cat "$stamp") == "$info" && $# == 0 ]]; then
        exit 0
    fi
fi
for arg in "$@"; do
    case "$arg" in
        -Doptimize|-Doptimize=*)
            echo "Rootplex builds the terminal library in ReleaseSafe mode" >&2
            exit 1
            ;;
    esac
done
export GIT_NO_REPLACE_OBJECTS=1
if [[ $(git -C "$src" cat-file -t "$revision" 2>/dev/null || true) != commit ]]; then
    echo "Ghostty commit $revision is missing from GHOSTTY_SRC ($src)" >&2
    exit 1
fi
mkdir -p "$prefix"
work=$(mktemp -d "$prefix/src.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
git -C "$src" archive --format=tar "$revision" | tar -xf - -C "$work"
if [[ ! -f "$work/include/ghostty/vt/snapshot.h" ]]; then
    echo "The selected revision lacks the terminal snapshot API" >&2
    exit 1
fi
# Keep downloaded Zig packages across source exports. A local package
# cache may already have the dependencies needed for an offline build.
export ZIG_LOCAL_PKG_DIR="$prefix/zig-pkg"
if [[ ! -d "$ZIG_LOCAL_PKG_DIR" && -d "$src/zig-pkg" ]]; then
    mkdir -p "$ZIG_LOCAL_PKG_DIR"
    cp -R "$src/zig-pkg/." "$ZIG_LOCAL_PKG_DIR/"
fi
export ZIG_GLOBAL_CACHE_DIR="$prefix/global" ZIG_LOCAL_CACHE_DIR="$prefix/cache"
export GIT_CEILING_DIRECTORIES="$prefix"
cd "$work"
rm -f "$stamp"
zig build -Demit-lib-vt -Doptimize=ReleaseSafe -Dcpu=baseline --prefix "$prefix" "$@"
cp LICENSE "$prefix/LICENSE"
if [[ $# == 0 ]]; then
    printf '%s\n' "$info" >"$stamp"
fi
