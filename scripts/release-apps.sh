#!/usr/bin/env bash
# For release.yml: puts the apps of the draft release into .build/apps, checked by scripts/unpack-app-updates.sh,
# with their sums in apps.sha256, and prints draft=true if there is a draft, otherwise draft=false. Stops if the
# release is published already.
# Each job that needs one of these asks anew, so that a job that is started again never goes by an old answer.
# Needs GH_TOKEN (that may see drafts) and GH_REPO.
# Usage: scripts/release-apps.sh v1.2.3
set -euo pipefail
cd "$(dirname "$0")/.."

TAG="$1"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

release="$(gh release list --limit 1000 --json tagName,isDraft --jq ".[] | select(.tagName == \"$TAG\") | .isDraft")"
[ "$release" != "false" ] || { echo "Release $TAG is published already" >&2; exit 1; }
bundle="fylvo-app-updates-${TAG#v}.tar.gz"
found=""
# Not inside the "if": an error of gh must stop the release, not look like a draft without apps.
[ "$release" != "true" ] || found="$(gh release view "$TAG" --json assets --jq ".assets[] | select(.name == \"$bundle\") | .name")"
if [ -n "$found" ]; then
  gh release download "$TAG" --pattern "$bundle" --dir "$WORK" >&2
  scripts/unpack-app-updates.sh "$WORK/$bundle" >&2
else
  echo "::warning::No draft release with $bundle: the image carries no apps" >&2
fi
(cd .build/apps && find . -type f ! -name .gitkeep -exec sha256sum {} + | sort) > apps.sha256
echo "draft=${release:-false}"
