#!/usr/bin/env bash
# Record the SHA-256 of every file a release job uploads as an artifact, as a
# step output the job passes on as a job output (.github/workflows/
# drivetek-release.yml). The job that downloads the artifact checks it with
# verify-artifact.sh against that output, which only the producing job can
# set: any job's ACTIONS_RUNTIME_TOKEN can upload or replace artifacts, so
# the artifact itself proves nothing.
#
# Usage: artifact-sums.sh <output name> <file>...
# Prints the sums and appends them to $GITHUB_OUTPUT as <output name>, one
# "<sha256>  <file name>" line per file. Runs in Git Bash on Windows too.

set -euo pipefail

fail() { echo "artifact-sums: $*" >&2; exit 1; }

[ $# -ge 2 ] || fail "usage: artifact-sums.sh <output name> <file>..."
output=$1
shift
[[ $output =~ ^[a-z][a-z0-9_]*$ ]] || fail "bad output name: $output"
[ -n "${GITHUB_OUTPUT:-}" ] || fail "GITHUB_OUTPUT is not set"

declare -A seen=()
sums=""
for f in "$@"; do
    name=$(basename -- "$f")
    [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]] || fail "unexpected file name: $name"
    [ -f "$f" ] && [ ! -L "$f" ] || fail "not a regular file: $f"
    [ -z "${seen[$name]:-}" ] || fail "two files named $name"
    seen[$name]=1
    # Read from stdin: sha256sum then prints no file name and no binary-mode
    # marker, whatever the platform.
    hash=$(sha256sum < "$f")
    hash=${hash%% *}
    [[ $hash =~ ^[0-9a-f]{64}$ ]] || fail "could not hash $f"
    sums+="$hash  $name"$'\n'
done

printf '%s' "$sums"
delimiter="EOF_$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
{
    echo "$output<<$delimiter"
    printf '%s' "$sums"
    echo "$delimiter"
} >> "$GITHUB_OUTPUT"
