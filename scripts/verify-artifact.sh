#!/usr/bin/env bash
# Check a downloaded release artifact against the SHA-256 sums its producing
# job recorded with artifact-sums.sh, then move its files into place.
# (.github/workflows/drivetek-release.yml)
#
# Usage: ARTIFACT_SUMS="<sums>" verify-artifact.sh <dir> <dest> <file name>...
#   dir        where download-artifact put this one artifact (and nothing else)
#   dest       where to move the files once they pass; created if missing. A
#              file already there is an error, never overwritten.
#   file name  every file the artifact must hold, and no others
#   ARTIFACT_SUMS  the producing job's output: "<sha256>  <file name>" lines
#
# Fails unless the sums, the expected names and the files in <dir> are the
# same set and every file's hash matches. Runs in Git Bash on Windows too.

set -euo pipefail

fail() { echo "verify-artifact: $*" >&2; exit 1; }

[ $# -ge 3 ] || fail "usage: verify-artifact.sh <dir> <dest> <file name>..."
dir=$1
dest=$2
shift 2
if command -v cygpath >/dev/null 2>&1; then
    # Git Bash: a Windows path's backslashes would be glob escapes below.
    dir=$(cygpath -u "$dir")
    dest=$(cygpath -u "$dest")
fi
[ -d "$dir" ] && [ ! -L "$dir" ] || fail "no artifact directory $dir"
[ -n "${ARTIFACT_SUMS:-}" ] || fail "ARTIFACT_SUMS is empty: the producing job recorded no sums"

name_re='^[A-Za-z0-9][A-Za-z0-9._+-]*$'

declare -A expected=()
for name in "$@"; do
    [[ $name =~ $name_re ]] || fail "bad expected file name: $name"
    [ -z "${expected[$name]:-}" ] || fail "$name expected twice"
    expected[$name]=1
done

declare -A sums=()
while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    [ -n "$line" ] || continue
    [[ $line =~ ^([0-9a-f]{64})\ \ ([^ ]+)$ ]] || fail "malformed sums line: $line"
    hash=${BASH_REMATCH[1]}
    name=${BASH_REMATCH[2]}
    [[ $name =~ $name_re ]] || fail "bad file name in sums: $name"
    [ -n "${expected[$name]:-}" ] || fail "the producing job recorded an unexpected file: $name"
    [ -z "${sums[$name]:-}" ] || fail "$name recorded twice"
    sums[$name]=$hash
done <<< "$ARTIFACT_SUMS"
for name in "$@"; do
    [ -n "${sums[$name]:-}" ] || fail "the producing job recorded no sum for $name"
done

shopt -s nullglob dotglob
count=0
for path in "$dir"/*; do
    name=$(basename -- "$path")
    [ -n "${expected[$name]:-}" ] || fail "unexpected file in the artifact: $name"
    [ -f "$path" ] && [ ! -L "$path" ] || fail "not a regular file: $name"
    hash=$(sha256sum < "$path")
    hash=${hash%% *}
    [ "$hash" = "${sums[$name]}" ] || fail "$name: SHA-256 $hash, but the producing job recorded ${sums[$name]}"
    echo "ok  $hash  $name"
    count=$((count + 1))
done
[ "$count" -eq $# ] || fail "the artifact holds $count of the $# expected files"

if [ "$dest" != "$dir" ]; then
    mkdir -p "$dest"
    for name in "$@"; do
        [ ! -e "$dest/$name" ] && [ ! -L "$dest/$name" ] || fail "$dest/$name already exists"
        mv -- "$dir/$name" "$dest/$name"
    done
fi
