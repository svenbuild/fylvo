#!/usr/bin/env bash
# Builds the Fylvo server for Linux with the web app embedded.
# Result: release/fylvo-linux-<arch> for each architecture in FYLVO_ARCH (default: amd64),
# for example FYLVO_ARCH="amd64 arm64". FYLVO_VERSION is the Fylvo release (default: dev).
# FYLVO_KEEP_WEB=true takes the web app of the build before (application/statics/assets.zip).
# Usage: scripts/build.sh
set -euo pipefail
cd "$(dirname "$0")/.."

# Server and web app must report the same base version, otherwise the server rejects the embedded
# web app at startup. It is the version of the Cloudreve base, which the database migration and the
# apps compare against; the Fylvo release is FYLVO_VERSION.
VERSION="4.19.1"
FYLVO_VERSION="${FYLVO_VERSION:-dev}"
ARCHES="${FYLVO_ARCH:-amd64}"
COMMIT="$(git rev-parse --short HEAD)"
MODULE="github.com/cloudreve/Cloudreve/v4"

build_web() {
  # The second one: Vite makes masses of short-lived objects, with the usual 16 MB Node.js mostly cleans up.
  export NODE_OPTIONS="--max-old-space-size=8192 --max-semi-space-size=256"
  # yarn version rewrites frontend/package.json; put back exactly what was there before.
  PACKAGE_COPY="$(mktemp)"
  cp frontend/package.json "$PACKAGE_COPY"
  trap 'cp "$PACKAGE_COPY" frontend/package.json; rm -f "$PACKAGE_COPY"' EXIT
  (
    cd frontend
    rm -rf build
    corepack yarn install --frozen-lockfile --network-timeout 1000000
    corepack yarn version --new-version "$VERSION" --no-git-tag-version
    corepack yarn run build
  )

  # The server embeds the frontend as a zip whose entries start with assets/build/.
  STAGE="$(mktemp -d)"
  mkdir -p "$STAGE/assets"
  cp -r frontend/build "$STAGE/assets/build"
  if command -v zip >/dev/null 2>&1; then
    (cd "$STAGE" && zip -q -r -n .br assets.zip assets)
  else
    (cd "$STAGE" && python - <<'PY'
import os, zipfile
with zipfile.ZipFile("assets.zip", "w", zipfile.ZIP_DEFLATED) as z:
    for folder, _, files in os.walk("assets"):
        for name in files:
            path = os.path.join(folder, name)
            z.write(path, compress_type=zipfile.ZIP_STORED if name.endswith(".br") else None)
PY
    )
  fi
  mv "$STAGE/assets.zip" application/statics/assets.zip
  rm -rf "$STAGE"
}
if [ "${FYLVO_KEEP_WEB:-}" = true ]; then
  [ -s application/statics/assets.zip ] || { echo "There is no application/statics/assets.zip to keep" >&2; exit 1; }
else
  build_web
fi

mkdir -p release
LDFLAGS="-s -w -X '$MODULE/application/constants.BackendVersion=$VERSION'"
LDFLAGS="$LDFLAGS -X '$MODULE/application/constants.FylvoVersion=$FYLVO_VERSION'"
LDFLAGS="$LDFLAGS -X '$MODULE/application/constants.LastCommit=$COMMIT'"
for ARCH in $ARCHES; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags "$LDFLAGS" -o "release/fylvo-linux-$ARCH" .
  echo "Built release/fylvo-linux-$ARCH (Fylvo $FYLVO_VERSION, commit $COMMIT)"
done
