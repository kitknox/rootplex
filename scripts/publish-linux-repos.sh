#!/bin/bash
# Build/update GPG-signed APT and DNF/RPM repositories for GitHub Pages.
#
# Usage:
#   GPG_KEY_ID=<fingerprint> [GPG_PASSPHRASE=...] ./scripts/publish-linux-repos.sh <dist-dir> <pages-dir>
set -euo pipefail

if [[ $# -ne 2 ]]; then
    echo "Usage: $0 <dist-dir> <pages-dir>" >&2
    exit 2
fi

DIST_DIR=$(cd "$1" && pwd)
PAGES_DIR=$(cd "$2" && pwd)
REPO_URL="${ROOTPLEX_PAGES_URL:-https://kitknox.github.io/rootplex}"
GPG_KEY_ID="${GPG_KEY_ID:-}"
GPG_PASSPHRASE="${GPG_PASSPHRASE:-}"

if [[ -z "$GPG_KEY_ID" ]]; then
    echo "error: GPG_KEY_ID is required" >&2
    exit 1
fi

gpg_sign() {
    if [[ -n "$GPG_PASSPHRASE" ]]; then
        gpg --batch --yes --pinentry-mode loopback --passphrase "$GPG_PASSPHRASE" --local-user "$GPG_KEY_ID" "$@"
    else
        gpg --batch --yes --pinentry-mode loopback --local-user "$GPG_KEY_ID" "$@"
    fi
}

mkdir -p \
    "${PAGES_DIR}/apt/pool/main" \
    "${PAGES_DIR}/apt/dists/stable/main/binary-amd64" \
    "${PAGES_DIR}/apt/dists/stable/main/binary-arm64" \
    "${PAGES_DIR}/rpm/x86_64" \
    "${PAGES_DIR}/rpm/aarch64"

# Export ASCII-armored public key
gpg --armor --export "$GPG_KEY_ID" > "${PAGES_DIR}/gpg.key"

# Prevent GitHub Pages from running Jekyll
touch "${PAGES_DIR}/.nojekyll"

# Copy .deb packages into APT pool
cp -f "${DIST_DIR}"/rootplex_*_linux_amd64.deb "${PAGES_DIR}/apt/pool/main/"
cp -f "${DIST_DIR}"/rootplex_*_linux_arm64.deb "${PAGES_DIR}/apt/pool/main/"

# Generate APT Packages indices
(
    cd "${PAGES_DIR}/apt"
    dpkg-scanpackages --multiversion --arch amd64 pool/main > dists/stable/main/binary-amd64/Packages
    gzip -k -f -9 dists/stable/main/binary-amd64/Packages

    dpkg-scanpackages --multiversion --arch arm64 pool/main > dists/stable/main/binary-arm64/Packages
    gzip -k -f -9 dists/stable/main/binary-arm64/Packages

    apt-ftparchive \
        -o APT::FTPArchive::Release::Origin="rootplex" \
        -o APT::FTPArchive::Release::Label="rootplex" \
        -o APT::FTPArchive::Release::Suite="stable" \
        -o APT::FTPArchive::Release::Codename="stable" \
        -o APT::FTPArchive::Release::Architectures="amd64 arm64" \
        -o APT::FTPArchive::Release::Components="main" \
        release dists/stable > dists/stable/Release

    rm -f dists/stable/Release.gpg dists/stable/InRelease
    gpg_sign --detach-sign --armor -o dists/stable/Release.gpg dists/stable/Release
    gpg_sign --clearsign -o dists/stable/InRelease dists/stable/Release
)

# Copy and sign .rpm packages
cp -f "${DIST_DIR}"/rootplex_*_linux_amd64.rpm "${PAGES_DIR}/rpm/x86_64/"
cp -f "${DIST_DIR}"/rootplex_*_linux_arm64.rpm "${PAGES_DIR}/rpm/aarch64/"

rpm_macros=$(mktemp)
trap 'rm -f "$rpm_macros"' EXIT
if [[ -n "$GPG_PASSPHRASE" ]]; then
    cat > "$rpm_macros" <<EOF
%_signature gpg
%_gpg_name ${GPG_KEY_ID}
%__gpg_sign_cmd %{__gpg} gpg --batch --yes --no-armor --pinentry-mode loopback --passphrase ${GPG_PASSPHRASE} -u "%{_gpg_name}" -sbo %{__signature_filename} %{__plaintext_filename}
EOF
else
    cat > "$rpm_macros" <<EOF
%_signature gpg
%_gpg_name ${GPG_KEY_ID}
%__gpg_sign_cmd %{__gpg} gpg --batch --yes --no-armor --pinentry-mode loopback -u "%{_gpg_name}" -sbo %{__signature_filename} %{__plaintext_filename}
EOF
fi

for rpm_file in "${PAGES_DIR}"/rpm/x86_64/rootplex_*.rpm "${PAGES_DIR}"/rpm/aarch64/rootplex_*.rpm; do
    rpmsign --macros="/usr/lib/rpm/macros:${rpm_macros}" --addsign "$rpm_file"
done

# Generate and sign RPM repodata
for arch in x86_64 aarch64; do
    createrepo_c --update "${PAGES_DIR}/rpm/${arch}"
    rm -f "${PAGES_DIR}/rpm/${arch}/repodata/repomd.xml.asc"
    gpg_sign --detach-sign --armor -o "${PAGES_DIR}/rpm/${arch}/repodata/repomd.xml.asc" "${PAGES_DIR}/rpm/${arch}/repodata/repomd.xml"
done

# Provide ready-to-use .repo file for Fedora/RHEL/openSUSE
cat > "${PAGES_DIR}/rootplex.repo" <<EOF
[rootplex]
name=rootplex
baseurl=${REPO_URL}/rpm/\$basearch
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=${REPO_URL}/gpg.key
EOF

# Minimal landing page
cat > "${PAGES_DIR}/index.html" <<'EOF'
<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>rootplex package repositories</title></head>
<body>
<h1>rootplex package repositories</h1>
<p>Signed APT and RPM repositories for <a href="https://github.com/kitknox/rootplex">rootplex</a>.</p>
<ul>
  <li><a href="gpg.key">GPG public key (gpg.key)</a></li>
  <li><a href="rootplex.repo">DNF / YUM repo file (rootplex.repo)</a></li>
  <li>APT repository: <code>deb [signed-by=/usr/share/keyrings/rootplex.gpg] https://kitknox.github.io/rootplex/apt stable main</code></li>
</ul>
</body>
</html>
EOF
