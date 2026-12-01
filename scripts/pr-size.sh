#!/usr/bin/env bash
# Says how many lines a branch changes, without generated files, tests and texts. Above the guide value
# (CONTRIBUTING.md) it warns, it never fails.
# Usage: scripts/pr-size.sh <commit or branch to compare with>
set -euo pipefail
cd "$(dirname "$0")/.."
LIMIT=400

skip=(
  # Generated: lock files and the database code (except its schema)
  '**/*.lock' '**/package-lock.json' '**/go.sum' '**/*.svg'
  # Tests
  '**/*_test.go' '**/*.test.*' '**/testdata/**' 'frontend/e2e/**' 'android/app/src/test/**' 'android/app/src/androidTest/**'
  # Texts
  '**/*.md' 'docs/**' '**/locales/**' 'android/app/src/main/res/values*/strings*.xml'
)
code=$(git diff --numstat "$1...HEAD" -- . "${skip[@]/#/:(exclude,glob)}" |
  awk '$3 !~ /^ent\// || $3 ~ /^ent\/(schema|templates)\//')
# Binary files have "-" instead of numbers.
lines=$(awk '{ n += $1 + $2 } END { print n + 0 }' <<< "$code")

if [ "$lines" -le "$LIMIT" ]; then
  echo "$lines changed lines"
  exit
fi
message="$lines changed lines without generated files, tests and texts. Smaller pull requests (guide value $LIMIT) are easier to review, see CONTRIBUTING.md."
echo "::warning::$message"
sort -rn <<< "$code" | sed -n '1,20p'
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then echo "$message" >> "$GITHUB_STEP_SUMMARY"; fi
