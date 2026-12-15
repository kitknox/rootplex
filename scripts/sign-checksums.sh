#!/bin/bash
# Run in the signing workflow with an isolated GNUPGHOME.
set -euo pipefail
cd "$1"
tag="$2"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1
[[ "$GPG_KEY_ID" == 4C02757C260A0E06B5FE5FB1CE662E910DA14F59 ]] || exit 1

# Recompute the complete manifest, without interpreting paths from the download.
export LC_ALL=C
prefix="rootplex_${tag#v}"
sha256sum "${prefix}"_{darwin,linux}_{amd64,arm64}.tar.gz \
    "${prefix}"_linux_{amd64,arm64}.{apk,deb,rpm} | sort > computed
sort SHA256SUMS | diff -u computed -
rm computed

printf '%s\n' "${GPG_PASSPHRASE:-}" | gpg --batch --yes --pinentry-mode loopback \
    --passphrase-fd 0 --local-user "$GPG_KEY_ID" --armor --detach-sign SHA256SUMS
gpg --batch --verify SHA256SUMS.asc SHA256SUMS
gh release upload "$tag" SHA256SUMS.asc --clobber -R "$GITHUB_REPOSITORY"
