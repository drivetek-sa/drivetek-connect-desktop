#!/bin/bash
# Generate the Linux update manifest: BLAKE2b-256 hashes of the deb, rpm and
# Arch packages, with where to download each, in build/linux/filelist.txt.
# Sign it with: ./sign-manifest.sh <secret-key-file> build/linux
# and publish build/linux/latest.sig as /linux-client/latest.sig on the update
# channel (see updater/constants_linux.go).
#
# Usage: ./generate-linux-manifest.sh [package files...]
#   With no files, uses build/drivetek-connect-client-*-*.deb, .rpm and
#   .pkg.tar.zst, and the Arch bridge packages build/drivetek-connect-*-*.pkg.tar.zst.
#
# Versions before 1.5 look for the package's earlier name,
# drivetek-connect-<arch>-<version>.*, so the manifest lists every package
# under both names: the deb and rpm lines under the old name point at the
# same file, and the Arch line at the bridge package
# (packaging/linux/arch-bridge/README.md). Keep listing them for as long as
# copies older than 1.5 may be out there.
#
# Optional environment variables:
#   DOWNLOAD_LOCATION_TEMPLATE: as in generate-manifest.sh, with %s for the
#     version and %s for the file name, or just %s for the file name.
#     Default: https://github.com/drivetek-sa/drivetek-connect-desktop/releases/download/dtc-%s/%s

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_DIR="${SCRIPT_DIR}/../build"
OUT_DIR="${BUILD_DIR}/linux"
MANIFEST_FILE="${OUT_DIR}/filelist.txt"
TEMPLATE="${DOWNLOAD_LOCATION_TEMPLATE:-https://github.com/drivetek-sa/drivetek-connect-desktop/releases/download/dtc-%s/%s}"
NAME_PREFIX="drivetek-connect-client"
LEGACY_PREFIX="drivetek-connect"

command -v b2sum >/dev/null || { echo "Error: b2sum is not installed." >&2; exit 1; }

if [ $# -eq 0 ]; then
    shopt -s nullglob
    set -- "${BUILD_DIR}/${NAME_PREFIX}"-*-*.deb "${BUILD_DIR}/${NAME_PREFIX}"-*-*.rpm \
        "${BUILD_DIR}/${NAME_PREFIX}"-*-*.pkg.tar.zst
    [ $# -gt 0 ] || { echo "Error: no packages in ${BUILD_DIR}; run make package-linux" >&2; exit 1; }
    for bridge in "${BUILD_DIR}/${LEGACY_PREFIX}"-*-*.pkg.tar.zst; do
        case "$(basename "${bridge}")" in "${NAME_PREFIX}"-*) continue ;; esac
        set -- "$@" "${bridge}"
    done
fi

mkdir -p "${OUT_DIR}"
: > "${MANIFEST_FILE}"
placeholders=$(printf '%s' "${TEMPLATE}" | grep -o '%s' | wc -l)

location() { # <version> <file name>
    case "${placeholders}" in
        2) printf "${TEMPLATE}" "$1" "$2" ;;
        1) printf "${TEMPLATE}" "$2" ;;
        *) printf '%s' "${TEMPLATE}" ;;
    esac
}

line() { # <hash> <name in the manifest> <location>
    echo "  $2 -> $3"
    echo "$1  $2  $3" >> "${MANIFEST_FILE}"
}

for PKG in "$@"; do
    NAME=$(basename "${PKG}")
    HASH=$(b2sum -l 256 "${PKG}" | awk '{print $1}')
    # drivetek-connect-client-<arch>-<version>.(deb|rpm|pkg.tar.zst)
    REST=$(echo "${NAME}" | sed -nE "s/^${NAME_PREFIX}-([^-]+-.+\.(deb|rpm|pkg\.tar\.zst))$/\1/p")
    if [ -n "${REST}" ]; then
        VERSION=$(echo "${REST}" | sed -nE 's/^[^-]+-(.+)\.(deb|rpm|pkg\.tar\.zst)$/\1/p')
        LOCATION=$(location "${VERSION}" "${NAME}")
        line "${HASH}" "${NAME}" "${LOCATION}"
        # The same deb or rpm under the old name; Arch gets the bridge below.
        case "${NAME}" in
            *.deb|*.rpm) line "${HASH}" "${LEGACY_PREFIX}-${REST}" "${LOCATION}" ;;
        esac
        continue
    fi
    # The Arch bridge, drivetek-connect-<arch>-<version>.pkg.tar.zst
    VERSION=$(echo "${NAME}" | sed -nE "s/^${LEGACY_PREFIX}-[^-]+-(.+)\.pkg\.tar\.zst$/\1/p")
    [ -n "${VERSION}" ] || { echo "Error: unexpected file name ${NAME}" >&2; exit 1; }
    line "${HASH}" "${NAME}" "$(location "${VERSION}" "${NAME}")"
done

echo "Manifest: ${MANIFEST_FILE}"
cat "${MANIFEST_FILE}"
