#!/bin/bash
# Build all macOS and Linux release artifacts locally on macOS (Apple Silicon or Intel).
#
# Usage:
#   ./scripts/release-local.sh 0.1.2                # dry-run: build everything into .build/release-0.1.2/dist
#   ./scripts/release-local.sh 0.1.2 --publish      # also create GitHub Release v0.1.2 and Homebrew tap
#   ./scripts/release-local.sh 0.1.2-rc.1 --publish # publish as GitHub prerelease (skips Homebrew tap)
#
# Environment:
#   GHOSTTY_SRC         Path to Ghostty git checkout (default: .build/ghostty-src or ../ghostty)
#   ROOTPLEX_REPO       GitHub repo (default: kitknox/rootplex)
#   ROOTPLEX_TAP_REPO   Homebrew tap repo (default: kitknox/homebrew-rootplex)
#   RELEASE_TAGS        Go build tags (default: "tailscale tailcat tmux")
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ $# -lt 1 ]]; then
    echo "Usage: $0 <version> [--publish] [--skip-tap]" >&2
    exit 2
fi

RAW_VERSION="$1"
shift
VERSION="${RAW_VERSION#v}"
TAG="v${VERSION}"
PUBLISH=0
SKIP_TAP=0

while [[ $# -gt 0 ]]; do
    case "$1" in
        --publish)  PUBLISH=1; shift ;;
        --skip-tap) SKIP_TAP=1; shift ;;
        -h|--help)
            sed -n '2,15p' "$0"
            exit 0
            ;;
        *)
            echo "error: unknown option: $1" >&2
            exit 2
            ;;
    esac
done

REPO="${ROOTPLEX_REPO:-kitknox/rootplex}"
TAP_REPO="${ROOTPLEX_TAP_REPO:-kitknox/homebrew-rootplex}"
RELEASE_TAGS="${RELEASE_TAGS:-tailscale tailcat tmux}"
MODULE="github.com/kitknox/rootplex"
REV=$(cat scripts/ghostty-revision)
BUILT_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
HOST_ARCH=$(go env GOARCH)

if [[ -z "${GHOSTTY_SRC:-}" ]]; then
    if [[ -d .build/ghostty-src ]]; then
        export GHOSTTY_SRC="$PWD/.build/ghostty-src"
    else
        export GHOSTTY_SRC="$PWD/../ghostty"
    fi
fi

if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]]; then
    echo "error: invalid release version" >&2
    exit 2
fi

OUT_ROOT="$PWD/.build/release-${VERSION}"
STAGE="${OUT_ROOT}/stage"
DIST="${OUT_ROOT}/dist"
VT_CACHE="$PWD/.build/release-vt/${REV}"
rm -rf "$STAGE" "$DIST"
mkdir -p "$STAGE" "$DIST" "$VT_CACHE"

# Ensure nfpm is available
NFPM_BIN=$(command -v nfpm || true)
if [[ -z "$NFPM_BIN" ]]; then
    GOBIN_DIR="$(go env GOPATH)/bin"
    if [[ -x "${GOBIN_DIR}/nfpm" ]]; then
        NFPM_BIN="${GOBIN_DIR}/nfpm"
    else
        echo "==> Installing nfpm via go install..."
        go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest
        NFPM_BIN="${GOBIN_DIR}/nfpm"
    fi
fi

build_target() {
    local goos="$1"
    local goarch="$2"
    local zig_target="$3"
    local cc="$4"
    local extra_ldflags="$5"
    local key="${goos}_${goarch}"
    local vt_dir="${VT_CACHE}/${key}"

    echo "==> Building ${goos}/${goarch}..."
    rm -rf .build/ghostty
    if [[ -s "${vt_dir}/lib/libghostty-vt.a" ]]; then
        cp -R "$vt_dir" .build/ghostty
    else
        if [[ -n "$zig_target" ]]; then
            ./scripts/build-vt.sh -Dtarget="$zig_target"
        else
            ./scripts/build-vt.sh --if-needed
        fi
        rm -rf "$vt_dir"
        cp -R .build/ghostty "$vt_dir"
    fi

    local base_cflags
    base_cflags="$(go env CGO_CFLAGS) -DROOTPLEX_VT_SAFE_${REV}"
    mkdir -p "${STAGE}/${key}"

    local env_cmd=(env CGO_ENABLED=1 GOOS="$goos" GOARCH="$goarch" CGO_CFLAGS="$base_cflags")
    if [[ -n "$cc" ]]; then
        env_cmd+=(CC="$cc")
    fi
    if [[ -n "$extra_ldflags" ]]; then
        env_cmd+=(CGO_LDFLAGS="$extra_ldflags")
    fi

    "${env_cmd[@]}" go build -trimpath \
        -ldflags "-X ${MODULE}/internal/wire.builtAt=${BUILT_AT} -X ${MODULE}/internal/wire.releaseVersion=${VERSION}" \
        -tags "${RELEASE_TAGS}" \
        -o "${STAGE}/${key}/rootplex" \
        ./cmd/rootplex

    file "${STAGE}/${key}/rootplex"

    GOOS="$goos" GOARCH="$goarch" ./scripts/notices.sh "${RELEASE_TAGS}"
    cp .build/THIRD_PARTY_NOTICES.txt "${STAGE}/${key}/THIRD_PARTY_NOTICES.txt"
}

# Build all 4 targets
if [[ "$HOST_ARCH" == "arm64" ]]; then
    build_target darwin arm64 "" "" ""
    build_target darwin amd64 "x86_64-macos" "clang -arch x86_64" "-arch x86_64"
else
    build_target darwin amd64 "" "" ""
    build_target darwin arm64 "aarch64-macos" "clang -arch arm64" "-arch arm64"
fi
build_target linux amd64 "x86_64-linux-gnu.2.28" "zig cc -target x86_64-linux-gnu.2.28" ""
build_target linux arm64 "aarch64-linux-gnu.2.28" "zig cc -target aarch64-linux-gnu.2.28" ""

# Restore native host libghostty-vt so local `make` stays warm
rm -rf .build/ghostty
cp -R "${VT_CACHE}/darwin_${HOST_ARCH}" .build/ghostty

# Generate shell completions using native macOS binary
echo "==> Generating shell completions..."
NATIVE_BIN="${STAGE}/darwin_${HOST_ARCH}/rootplex"
"$NATIVE_BIN" version
mkdir -p "${STAGE}/completions"
"$NATIVE_BIN" completion bash > "${STAGE}/completions/rootplex.bash"
"$NATIVE_BIN" completion zsh  > "${STAGE}/completions/_rootplex"
"$NATIVE_BIN" completion fish > "${STAGE}/completions/rootplex.fish"

# Create release tarballs
echo "==> Packaging tarballs..."
for key in darwin_arm64 darwin_amd64 linux_amd64 linux_arm64; do
    pkg_dir="${STAGE}/pkg/rootplex_${VERSION}_${key}"
    mkdir -p "${pkg_dir}/completions"
    install -m 755 "${STAGE}/${key}/rootplex" "${pkg_dir}/rootplex"
    cp LICENSE "${pkg_dir}/LICENSE"
    cp "${STAGE}/${key}/THIRD_PARTY_NOTICES.txt" "${pkg_dir}/THIRD_PARTY_NOTICES.txt"
    cp "${STAGE}/completions/"* "${pkg_dir}/completions/"
    COPYFILE_DISABLE=1 tar -C "${STAGE}/pkg" -czf "${DIST}/rootplex_${VERSION}_${key}.tar.gz" "rootplex_${VERSION}_${key}"
done

# Build Linux packages (.deb, .rpm, .apk) via nFPM
echo "==> Packaging .deb, .rpm, .apk..."
for arch in amd64 arm64; do
    bin_path="${STAGE}/linux_${arch}/rootplex"
    notices_path="${STAGE}/linux_${arch}/THIRD_PARTY_NOTICES.txt"
    nfpm_cfg="${STAGE}/nfpm-${arch}.yaml"
    sed \
        -e "s|\${ARCH}|${arch}|g" \
        -e "s|\${VERSION}|${VERSION}|g" \
        -e "s|\${BIN_PATH}|${bin_path}|g" \
        -e "s|\${COMPLETIONS_DIR}|${STAGE}/completions|g" \
        -e "s|\${NOTICES_PATH}|${notices_path}|g" \
        packaging/nfpm.yaml > "$nfpm_cfg"
    "$NFPM_BIN" package -f "$nfpm_cfg" -p deb -t "${DIST}/rootplex_${VERSION}_linux_${arch}.deb"
    "$NFPM_BIN" package -f "$nfpm_cfg" -p rpm -t "${DIST}/rootplex_${VERSION}_linux_${arch}.rpm"
    "$NFPM_BIN" package -f "$nfpm_cfg" -p apk -t "${DIST}/rootplex_${VERSION}_linux_${arch}.apk"
done

# Generate SHA256SUMS and Homebrew formula
echo "==> Generating SHA256SUMS and Homebrew formula..."
(
    cd "$DIST"
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum rootplex_* > SHA256SUMS
    else
        shasum -a 256 rootplex_* > SHA256SUMS
    fi
)
./scripts/render-homebrew-formula.sh "$VERSION" "${DIST}/SHA256SUMS" > "${DIST}/rootplex.rb"

echo ""
echo "==> Built release artifacts in ${DIST}:"
ls -lh "$DIST"

if [[ "$PUBLISH" -eq 0 ]]; then
    echo ""
    echo "Dry run complete. Re-run with --publish to upload GitHub Release ${TAG} and update ${TAP_REPO}."
    exit 0
fi

PRERELEASE_ARGS=()
IS_PRERELEASE=0
if [[ "$TAG" == *-* ]]; then
    PRERELEASE_ARGS+=(--prerelease)
    IS_PRERELEASE=1
fi

echo "==> Publishing GitHub Release ${TAG} to ${REPO}..."
if gh release view "$TAG" -R "$REPO" >/dev/null 2>&1; then
    echo "error: refusing to replace published assets for $TAG" >&2
    exit 1
else
    gh release create "$TAG" "${DIST}"/* \
        -R "$REPO" \
        --target "$(git rev-parse HEAD)" \
        --title "$TAG" \
        --generate-notes \
        ${PRERELEASE_ARGS[@]+"${PRERELEASE_ARGS[@]}"}
fi

if [[ "$IS_PRERELEASE" -eq 0 && "$SKIP_TAP" -eq 0 ]]; then
    echo "==> Updating Homebrew tap ${TAP_REPO}..."
    tap_dir=$(mktemp -d)
    trap 'rm -rf "$tap_dir"' EXIT
    git clone "git@github.com:${TAP_REPO}.git" "$tap_dir"
    mkdir -p "${tap_dir}/Formula"
    cp "${DIST}/rootplex.rb" "${tap_dir}/Formula/rootplex.rb"
    (
        cd "$tap_dir"
        git add Formula/rootplex.rb
        if ! git diff --cached --quiet; then
            git commit -m "rootplex ${VERSION}"
            git push
        else
            echo "Homebrew formula unchanged."
        fi
    )
fi

echo ""
echo "Release ${TAG} published!"
echo "For stable releases, verify SHA256SUMS.asc and the signed APT/RPM repositories after the Publish Linux Package Repos workflow completes."
