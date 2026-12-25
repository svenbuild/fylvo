#!/usr/bin/env bash
# The tests the CI runs. Needs application/statics/assets.zip, so run scripts/build.sh first.
set -euo pipefail
cd "$(dirname "$0")/.."
go test ./...
# The languages of the web app, in Node.
node --experimental-strip-types --test frontend/scripts/languages.test.mjs
node --test frontend/scripts/file-state.test.mjs
node --test frontend/scripts/encrypt.test.mjs
node --test frontend/scripts/drop.test.mjs
node --test frontend/scripts/drawio.test.mjs
# The windows of the desktop app.
node --experimental-strip-types --test desktop/ui/scripts/utils.test.mjs
# Every language has every text.
python3 scripts/check_languages.py
