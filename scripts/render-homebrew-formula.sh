#!/bin/bash
# Render a Homebrew formula for rootplex from a version string and SHA256SUMS file.
#
# Usage:
#   ./scripts/render-homebrew-formula.sh 0.1.0 dist/SHA256SUMS > Formula/rootplex.rb
set -euo pipefail

if [[ $# -ne 2 ]]; then
    echo "Usage: $0 <version> <sha256sums-file>" >&2
    exit 2
fi

VERSION="${1#v}"
SUMS_FILE="$2"
REPO="${ROOTPLEX_REPO:-kitknox/rootplex}"

lookup_sha() {
    local file="$1"
    local sha
    sha=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1; exit }' "$SUMS_FILE")
    if [[ -z "$sha" ]]; then
        echo "error: missing checksum for $file in $SUMS_FILE" >&2
        exit 1
    fi
    printf '%s' "$sha"
}

SHA_DARWIN_ARM64=$(lookup_sha "rootplex_${VERSION}_darwin_arm64.tar.gz")
SHA_DARWIN_AMD64=$(lookup_sha "rootplex_${VERSION}_darwin_amd64.tar.gz")
SHA_LINUX_ARM64=$(lookup_sha "rootplex_${VERSION}_linux_arm64.tar.gz")
SHA_LINUX_AMD64=$(lookup_sha "rootplex_${VERSION}_linux_amd64.tar.gz")

cat <<EOF
class Rootplex < Formula
  desc "Open-source workspace server and terminal multiplexer"
  homepage "https://github.com/${REPO}"
  version "${VERSION}"
  license "MIT"

  on_macos do
    on_arm do
      url "https://github.com/${REPO}/releases/download/v${VERSION}/rootplex_${VERSION}_darwin_arm64.tar.gz"
      sha256 "${SHA_DARWIN_ARM64}"
    end
    on_intel do
      url "https://github.com/${REPO}/releases/download/v${VERSION}/rootplex_${VERSION}_darwin_amd64.tar.gz"
      sha256 "${SHA_DARWIN_AMD64}"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/${REPO}/releases/download/v${VERSION}/rootplex_${VERSION}_linux_arm64.tar.gz"
      sha256 "${SHA_LINUX_ARM64}"
    end
    on_intel do
      url "https://github.com/${REPO}/releases/download/v${VERSION}/rootplex_${VERSION}_linux_amd64.tar.gz"
      sha256 "${SHA_LINUX_AMD64}"
    end
  end

  def install
    bin.install "rootplex"
    bash_completion.install "completions/rootplex.bash" => "rootplex"
    zsh_completion.install "completions/_rootplex"
    fish_completion.install "completions/rootplex.fish"
    doc.install "LICENSE", "THIRD_PARTY_NOTICES.txt"
  end

  def caveats
    <<~EOS
      To start rootplex automatically as a per-user login service:
        rootplex server install
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/rootplex version")
  end
end
EOF
