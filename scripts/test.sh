#!/usr/bin/env bash
# The tests the CI runs. Needs application/statics/assets.zip, so run scripts/build.sh first.
set -euo pipefail
cd "$(dirname "$0")/.."
# The simulated provider of development builds.
go test -tags fylvo_dev ./pkg/connected/ -run 'TestDev'
go test ./application/ ./pkg/alerts/ ./pkg/checksums/ ./pkg/activity/ ./pkg/auth/ ./pkg/connected/... ./pkg/email/ ./pkg/logging/ ./pkg/conf/ ./middleware/ ./pkg/attempts/ ./pkg/filemanager/... ./pkg/webdav/ ./pkg/setting/ ./pkg/util/ ./pkg/searcher/... ./pkg/request/... ./pkg/wopi/ ./inventory/... ./service/... ./routers/...
# The languages of the web app, in Node.
node --experimental-strip-types --test frontend/scripts/languages.test.mjs
# Every language has every text.
python3 scripts/check_languages.py
