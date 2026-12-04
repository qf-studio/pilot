#!/bin/bash
# Refuse release work for a version tag that is older than the newest one.
#
# Context (GH-6908, TASK-670): on 2026-12-02 a hand tag v2.331.4 reached
# GitHub six minutes after the release v2.332.0. Its docs version sync run
# closed the open sync pull request of v2.332.0, and its release runs had to
# be stopped by hand. The tag workflows run this script first.
#
# Usage: scripts/release-tag-guard.sh <tag>
#
# Exit codes:
#   0  the tag is not a plain version tag (vN.N.N): no check is made
#   0  no plain version tag on the remote is newer than the tag
#   1  the tag list could not be read
#   3  a newer plain version tag is on the remote
#
# The tag list comes from `git ls-remote --tags --refs origin`. When
# RELEASE_TAG_LIST_FILE is set, the names are read from that file instead,
# one on each line, and git is not called (for the tests).

set -euo pipefail

if [ "$#" -ne 1 ]; then
    echo "usage: $0 <tag>" >&2
    exit 2
fi

TAG="$1"
PLAIN_RE='^v([0-9]+)\.([0-9]+)\.([0-9]+)$'

if ! [[ "$TAG" =~ $PLAIN_RE ]]; then
    echo "not a plain version tag: ${TAG}; no check made"
    exit 0
fi
# 10# forces base 10: a leading zero must not read as octal.
tag_major=$((10#${BASH_REMATCH[1]}))
tag_minor=$((10#${BASH_REMATCH[2]}))
tag_patch=$((10#${BASH_REMATCH[3]}))

if [ -n "${RELEASE_TAG_LIST_FILE:-}" ]; then
    if [ ! -f "$RELEASE_TAG_LIST_FILE" ] || [ ! -r "$RELEASE_TAG_LIST_FILE" ]; then
        echo "error: cannot read tag list file ${RELEASE_TAG_LIST_FILE}" >&2
        exit 1
    fi
    if ! names=$(cat "$RELEASE_TAG_LIST_FILE"); then
        echo "error: cannot read tag list file ${RELEASE_TAG_LIST_FILE}" >&2
        exit 1
    fi
else
    if ! refs=$(git ls-remote --tags --refs origin); then
        echo "error: git ls-remote --tags --refs origin failed" >&2
        exit 1
    fi
    names=""
    while IFS=$'\t' read -r _ ref; do
        [ -n "${ref:-}" ] || continue
        names+="${ref#refs/tags/}"$'\n'
    done <<< "$refs"
fi

# The highest plain version tag of the list that is newer than TAG.
newest=""
new_major=$tag_major
new_minor=$tag_minor
new_patch=$tag_patch
while IFS= read -r name; do
    name="${name%$'\r'}"
    [[ "$name" =~ $PLAIN_RE ]] || continue
    major=$((10#${BASH_REMATCH[1]}))
    minor=$((10#${BASH_REMATCH[2]}))
    patch=$((10#${BASH_REMATCH[3]}))
    if [ "$major" -gt "$new_major" ] ||
        { [ "$major" -eq "$new_major" ] && [ "$minor" -gt "$new_minor" ]; } ||
        { [ "$major" -eq "$new_major" ] && [ "$minor" -eq "$new_minor" ] && [ "$patch" -gt "$new_patch" ]; }; then
        newest="$name"
        new_major=$major
        new_minor=$minor
        new_patch=$patch
    fi
done <<< "$names"

if [ -n "$newest" ]; then
    echo "older: ${TAG} is older than ${newest}"
    exit 3
fi
echo "newest: ${TAG}"
