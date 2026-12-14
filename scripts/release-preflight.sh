#!/usr/bin/env bash
# Checks .github/workflows/drivetek-release.yml makes before it publishes.
#
# Usage: release-preflight.sh [unpublished] [channel]   (no argument: both)
#
#   unpublished  Fail when the tag's GitHub release is already published (not
#                a draft, not a prerelease). The release action would replace
#                its assets with this run's new build, or a test run would
#                turn it into a prerelease, under installed copies that
#                download those assets by the hashes in the live manifests.
#   channel      Write to $GITHUB_OUTPUT:
#                  make_latest     true only for a channel run of the newest
#                                  dtc release, so a run of an older tag never
#                                  moves "Latest";
#                  deploy_channel  true only for a channel run whose version
#                                  is not older than the newest published
#                                  release nor than the live channel's
#                                  version.json: the channel never moves
#                                  backwards.
#
# Environment: TAG (dtc-X.Y), VERSION (X.Y), PUBLISH_CHANNEL (true/false),
#   GITHUB_REPOSITORY, GH_TOKEN; for channel also CHANNEL_URL, GITHUB_OUTPUT.

set -euo pipefail

fail() { echo "$*" >&2; exit 1; }
newest() { printf '%s\n' "$@" | sort -t. -k1,1n -k2,2n -k3,3n -k4,4n | tail -1; }

check_unpublished=false
check_channel=false
[ $# -gt 0 ] || set -- unpublished channel
for arg in "$@"; do
    case "$arg" in
        unpublished) check_unpublished=true ;;
        channel) check_channel=true ;;
        *) fail "usage: release-preflight.sh [unpublished] [channel]" ;;
    esac
done

[[ ${TAG:-} =~ ^dtc-[0-9]+\.[0-9]+$ ]] || fail "Invalid TAG: ${TAG:-}"
[ "${VERSION:-}" = "${TAG#dtc-}" ] || fail "VERSION ${VERSION:-} does not match $TAG"
case "${PUBLISH_CHANNEL:-}" in true | false) ;; *) fail "PUBLISH_CHANNEL must be true or false" ;; esac

# Every release this token can see (drafts only with write access), one line
# each: tag, draft, prerelease.
releases=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases" \
    --jq '.[] | [.tag_name, .draft, .prerelease] | @tsv')

if $check_unpublished; then
    state=$(printf '%s\n' "$releases" | awk -F'\t' -v t="$TAG" '$1 == t && !n++ { print $2 "/" $3 }')
    if [ "$state" = false/false ]; then
        what="replace its assets with a new build"
        [ "$PUBLISH_CHANNEL" = true ] || what="$what and mark it a prerelease"
        fail "The release $TAG is already published, and this run would $what under the live update channel. To redeploy the channel, re-run only the failed publish-channel job of the run that published it. To rebuild $TAG, delete its GitHub release first."
    fi
    echo "Release $TAG (draft/prerelease): ${state:-none yet}"
fi

$check_channel || exit 0
[ -n "${GITHUB_OUTPUT:-}" ] || fail "GITHUB_OUTPUT is not set"
if [ "$PUBLISH_CHANNEL" != true ]; then
    echo "Test run: a prerelease, not Latest, and the update channel is left alone"
    { echo "make_latest=false"; echo "deploy_channel=false"; } >> "$GITHUB_OUTPUT"
    exit 0
fi

# The newest published (not prerelease, not draft) dtc-X.Y release. Every one
# of them went to the channel, so this holds even when the Pages CDN serves a
# stale or missing version.json.
latest_release=$(printf '%s\n' "$releases" | awk -F'\t' '$2 == "false" && $3 == "false" { print $1 }' |
    sed -n 's/^dtc-\([0-9]\{1,\}\.[0-9]\{1,\}\)$/\1/p' | sort -t. -k1,1n -k2,2n | tail -1)

make_latest=true
deploy_channel=true
if [ -n "$latest_release" ] && [ "$(newest "$latest_release" "$VERSION")" != "$VERSION" ]; then
    echo "::warning::dtc-$latest_release is released, newer than $VERSION: $TAG does not become Latest, and the update channel is left alone"
    make_latest=false
    deploy_channel=false
fi

current_json=$(mktemp)
trap 'rm -f "$current_json"' EXIT
code=$(curl -sS -o "$current_json" -w '%{http_code}' -H 'Cache-Control: no-cache' \
    "$CHANNEL_URL/linux-client/version.json?run=${GITHUB_RUN_ID:-0}" || true)
if [ "$code" = 200 ]; then
    current=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["latestVersion"])' "$current_json")
    [[ $current =~ ^[0-9]+(\.[0-9]+)*$ ]] || fail "The channel's version.json has an unexpected latestVersion: $current"
    if [ "$(newest "$current" "$VERSION")" != "$VERSION" ]; then
        echo "::warning::The channel is at $current, newer than $VERSION; leaving the channel"
        deploy_channel=false
    fi
elif [ "$code" = 404 ]; then
    # "No channel yet": allowed only when no newer release exists.
    if [ "$deploy_channel" = false ]; then
        fail "The channel has no version.json, but dtc-$latest_release, newer than $VERSION, is released: re-run publish-channel for dtc-$latest_release"
    fi
else
    fail "Could not read the channel's current version (HTTP $code)"
fi

echo "make_latest=$make_latest deploy_channel=$deploy_channel"
{ echo "make_latest=$make_latest"; echo "deploy_channel=$deploy_channel"; } >> "$GITHUB_OUTPUT"
