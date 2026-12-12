#!/bin/bash
# Collect module-level license and notice files for the selected build.
set -euo pipefail
cd "$(dirname "$0")/.."
modules=$(mktemp .build/modules.XXXXXXXX)
notices=$(mktemp .build/notices.XXXXXXXX)
trap 'rm -f "$modules" "$notices"' EXIT
go list -tags "${1:-}" -deps -f '{{if and .Module (not .Module.Main)}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}' ./cmd/rootplex | sort -u >"$modules"
{
    printf 'Go %s\n\n' "$(go env GOVERSION)"
    golicense="$(go env GOROOT)/LICENSE"
    [[ -f "$golicense" ]] || golicense="$(go env GOROOT)/../LICENSE"
    cat "$golicense"
    printf '\nlibghostty-vt\n\n'
    cat "${GHOSTTY_SRC:-../ghostty-dec20}/LICENSE"
    while read -r module version dir; do
        printf '\n%s %s\n\n' "$module" "$version"
        found=0
        for file in "$dir"/{LICENSE*,LICENCE*,NOTICE*,COPYING*}; do
            if [[ -f "$file" ]]; then
                cat "$file"
                printf '\n'
                found=1
            fi
        done
        if (( ! found )); then
            echo "No license file found for $module" >&2
            exit 1
        fi
    done <"$modules"
} >"$notices"
mv "$notices" .build/THIRD_PARTY_NOTICES.txt
