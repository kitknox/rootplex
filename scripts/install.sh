#!/bin/sh
# Install rootplex from GitHub Releases with SHA256 verification.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/kitknox/rootplex/main/scripts/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/kitknox/rootplex/main/scripts/install.sh | sh -s -- --version v0.1.0 --dir "$HOME/.local/bin"
set -eu

REPO="${ROOTPLEX_REPO:-kitknox/rootplex}"
VERSION="${ROOTPLEX_VERSION:-}"
INSTALL_DIR="${ROOTPLEX_INSTALL_DIR:-}"

usage() {
    cat <<'EOF'
Usage: install.sh [OPTIONS]

Options:
  -v, --version VERSION   Install a specific release tag (e.g. v0.1.0); defaults to latest
  -d, --dir DIR           Installation directory (default: /usr/local/bin if writable, else ~/.local/bin)
  -h, --help              Show this help message

Environment variables:
  ROOTPLEX_VERSION        Same as --version
  ROOTPLEX_INSTALL_DIR    Same as --dir
  ROOTPLEX_REPO           Override GitHub repository (default: kitknox/rootplex)
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        -v|--version)
            [ $# -ge 2 ] || { echo "error: $1 requires a value" >&2; exit 2; }
            VERSION="$2"
            shift 2
            ;;
        -d|--dir)
            [ $# -ge 2 ] || { echo "error: $1 requires a value" >&2; exit 2; }
            INSTALL_DIR="$2"
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "error: unknown option: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

need_cmd() {
    command -v "$1" >/dev/null 2>&1 || {
        echo "error: required command not found: $1" >&2
        exit 1
    }
}

need_cmd uname
need_cmd tar
need_cmd mktemp

if command -v curl >/dev/null 2>&1; then
    DOWNLOADER="curl"
elif command -v wget >/dev/null 2>&1; then
    DOWNLOADER="wget"
else
    echo "error: curl or wget is required" >&2
    exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
    SHA_CMD="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
    SHA_CMD="shasum"
else
    echo "error: sha256sum or shasum is required for checksum verification" >&2
    exit 1
fi

download() {
    url="$1"
    dest="$2"
    if [ "$DOWNLOADER" = "curl" ]; then
        curl -fsSL --retry 3 -o "$dest" "$url"
    else
        wget -qO "$dest" "$url"
    fi
}

resolve_latest_tag() {
    latest_url="https://github.com/${REPO}/releases/latest"
    if [ "$DOWNLOADER" = "curl" ]; then
        effective=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$latest_url")
    else
        effective=$(wget --max-redirect=5 --spider -S "$latest_url" 2>&1 | awk '/^  Location:/ {loc=$2} END {print loc}' | tr -d '\r')
    fi
    tag=$(printf '%s' "$effective" | sed -n 's|.*/releases/tag/\([^/?#]*\).*|\1|p')
    if [ -z "$tag" ]; then
        echo "error: could not determine latest release tag from ${latest_url}" >&2
        exit 1
    fi
    printf '%s' "$tag"
}

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
    darwin|linux) ;;
    *)
        echo "error: unsupported OS: $OS (supported: darwin, linux)" >&2
        exit 1
        ;;
esac

ARCH=$(uname -m)
case "$ARCH" in
    x86_64|amd64) ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *)
        echo "error: unsupported architecture: $ARCH (supported: amd64, arm64)" >&2
        exit 1
        ;;
esac

if [ -z "$VERSION" ]; then
    VERSION=$(resolve_latest_tag)
fi
case "$VERSION" in
    v*) TAG="$VERSION"; VER="${VERSION#v}" ;;
    *)  TAG="v${VERSION}"; VER="$VERSION" ;;
esac

if [ -z "$INSTALL_DIR" ]; then
    if [ -d "/usr/local/bin" ] && [ -w "/usr/local/bin" ]; then
        INSTALL_DIR="/usr/local/bin"
    else
        INSTALL_DIR="${HOME}/.local/bin"
    fi
fi

ARCHIVE="rootplex_${VER}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"

TMPDIR_WORK=$(mktemp -d)
trap 'rm -rf "$TMPDIR_WORK"' EXIT INT TERM

echo "Downloading rootplex ${TAG} (${OS}/${ARCH})..."
download "${BASE_URL}/${ARCHIVE}" "${TMPDIR_WORK}/${ARCHIVE}"
download "${BASE_URL}/SHA256SUMS" "${TMPDIR_WORK}/SHA256SUMS"

EXPECTED=$(awk -v f="$ARCHIVE" '$2 == f || $2 == "*" f { print $1; exit }' "${TMPDIR_WORK}/SHA256SUMS")
if [ -z "$EXPECTED" ]; then
    echo "error: checksum for ${ARCHIVE} not found in SHA256SUMS" >&2
    exit 1
fi

if [ "$SHA_CMD" = "sha256sum" ]; then
    ACTUAL=$(sha256sum "${TMPDIR_WORK}/${ARCHIVE}" | awk '{ print $1 }')
else
    ACTUAL=$(shasum -a 256 "${TMPDIR_WORK}/${ARCHIVE}" | awk '{ print $1 }')
fi

if [ "$EXPECTED" != "$ACTUAL" ]; then
    echo "error: SHA256 checksum mismatch for ${ARCHIVE}" >&2
    echo "  expected: ${EXPECTED}" >&2
    echo "  actual:   ${ACTUAL}" >&2
    exit 1
fi

tar -xzf "${TMPDIR_WORK}/${ARCHIVE}" -C "${TMPDIR_WORK}"

BIN_SRC=$(find "${TMPDIR_WORK}" -maxdepth 2 -type f -name rootplex | head -n 1)
if [ -z "$BIN_SRC" ]; then
    echo "error: rootplex binary not found in archive" >&2
    exit 1
fi

mkdir -p "$INSTALL_DIR"
TMP_BIN="${INSTALL_DIR}/.rootplex.tmp.$$"
cp "$BIN_SRC" "$TMP_BIN"
chmod 755 "$TMP_BIN"
mv -f "$TMP_BIN" "${INSTALL_DIR}/rootplex"

echo "Installed rootplex to ${INSTALL_DIR}/rootplex"
"${INSTALL_DIR}/rootplex" version || true

case ":${PATH}:" in
    *":${INSTALL_DIR}:"*) ;;
    *)
        echo ""
        echo "Note: ${INSTALL_DIR} is not in your PATH. Add it with:"
        echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
        ;;
esac

echo ""
echo "Next steps:"
echo "  rootplex server install    # optional: start rootplex on login"
echo "  rootplex completion zsh    # shell completions (bash, zsh, fish, powershell, nu)"
