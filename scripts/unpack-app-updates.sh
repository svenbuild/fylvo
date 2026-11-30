#!/usr/bin/env bash
# Unpacks the app updates of a release into the folder the Dockerfile copies into the image, after
# checking them once more (release.yml; by hand for an own image).
#
#   scripts/unpack-app-updates.sh path/to/fylvo-app-updates-1.0.0.tar.gz [folder]
#
# The bundle was made with publish-android.sh and publish-desktop.sh on the PC that holds the
# signing keys (docs/releasing.md). Checked here: it holds nothing but releases, every file has the
# checksum and size of its release.json, the APK is signed with the Fylvo release key and has that
# version, the Linux packages carry the signature of the Fylvo key. The signature of the Windows
# package was checked by publish-desktop.sh and is checked by Windows.
#
# Needs jq, openssl 3 and, for the APK, the Android SDK build tools (ANDROID_HOME).
set -euo pipefail
shopt -s dotglob
export LC_ALL=C

fail() { echo "unpack-app-updates: $*" >&2; exit 1; }

BUNDLE="${1:?usage: unpack-app-updates.sh path/to/fylvo-app-updates-<version>.tar.gz [folder]}"
HERE="$(cd "$(dirname "$0")" && pwd)"
TARGET="${2:-$HERE/../.build/apps}"
[ -f "$BUNDLE" ] || fail "no file $BUNDLE"

# The keys the apps trust, from the publish scripts.
constant() { sed -n "s/^$2=\"\([0-9a-f]*\)\"\$/\1/p" "$HERE/$1"; }
CERT="$(constant publish-android.sh RELEASE_CERT)"
LINUX_PUBLIC="$(constant publish-desktop.sh LINUX_PUBLIC)"
[ "${#CERT}" = 64 ] && [ "${#LINUX_PUBLIC}" = 64 ] || fail "the keys are missing in the publish scripts"

NEW="$(mktemp -d)"
trap 'rm -rf "$NEW"' EXIT
tar --no-same-owner -xzf "$BUNDLE" -C "$NEW"
[ -z "$(find "$NEW" ! -type f ! -type d)" ] || fail "something in the bundle is neither a file nor a folder"

field() { jq -er ".$2" "$NEW/$1/release.json"; }

# check <folder> <extension>: exactly the file release.json names and release.json itself.
check() {
  local sha size
  [ -f "$NEW/$1/release.json" ] || fail "$1 has no release.json"
  sha="$(field "$1" sha256)"
  size="$(field "$1" size)"
  [[ "$sha" =~ ^[0-9a-f]{64}$ ]] || fail "$1: no checksum"
  [ "$(ls -A "$NEW/$1")" = "$(printf '%s\n' "$sha.$2" release.json | sort)" ] || fail "$1 holds other files"
  [ "$(wc -c < "$NEW/$1/$sha.$2" | tr -d ' ')" = "$size" ] || fail "$1: the size differs"
  [ "$(sha256sum "$NEW/$1/$sha.$2" | cut -c1-64)" = "$sha" ] || fail "$1: the checksum differs"
  FILE="$NEW/$1/$sha.$2"
}

check_android() {
  local tools certs code
  check android apk
  tools="$(ls -d "${ANDROID_HOME:?ANDROID_HOME is not set}"/build-tools/*/ | sort -V | tail -1)"
  # Some build tools print the certificate of one signer once per signature scheme.
  certs="$("${tools}apksigner" verify --print-certs "$FILE" | sed -n 's/.*certificate SHA-256 digest: *//p' | sort -u)" || fail "the APK signature is not valid"
  [ "$certs" = "$CERT" ] || fail "the APK is not signed with the Fylvo release key only"
  code="$("${tools}aapt2" dump badging "$FILE" | sed -n "1s/.* versionCode='\([0-9]*\)'.*/\1/p")"
  [ "$code" = "$(field android version_code)" ] || fail "the APK has another version than its release.json"
}

# The message of sign_linux in publish-desktop.sh.
check_linux() {
  local dir="desktop/$1" four
  check "$dir" pkg
  four="$(field "$dir" version | awk -F. '{ printf "%d.%d.%d.%d", $1, $2, $3, $4 }')"
  printf 'fylvo-desktop-release\n%s\n%s\n%s\n%s\n' "$1" "$four" "$(field "$dir" sha256)" "$(field "$dir" size)" > "$NEW/message"
  field "$dir" signature | base64 -d > "$NEW/signature"
  openssl pkeyutl -verify -pubin -keyform DER -inkey "$NEW/key" -rawin -in "$NEW/message" -sigfile "$NEW/signature" > /dev/null ||
    fail "$dir is not signed with the Fylvo key"
  rm "$NEW/message" "$NEW/signature"
}

# An ed25519 public key in DER is this header and the 32 bytes of the key.
for entry in "$NEW"/* "$NEW"/desktop/*; do
  case "${entry#"$NEW/"}" in
    android) check_android ;;
    desktop) ;;
    desktop/windows-x64|desktop/windows-arm64) check "${entry#"$NEW/"}" pkg ;;
    desktop/linux-x64-appimage|desktop/linux-x64-rpm|desktop/linux-x64-deb|desktop/linux-arm64-appimage|desktop/linux-arm64-rpm|desktop/linux-arm64-deb)
      printf "$(sed 's/../\\x&/g' <<< "302a300506032b6570032100$LINUX_PUBLIC")" > "$NEW/key"
      check_linux "${entry##*/}"
      rm "$NEW/key" ;;
    'desktop/*') ;; # no desktop app
    *) fail "unexpected ${entry#"$NEW/"}" ;;
  esac
done

mkdir -p "$TARGET"
rm -rf "$TARGET/android" "$TARGET/desktop"
for app in android desktop; do
  [ ! -d "$NEW/$app" ] || cp -r "$NEW/$app" "$TARGET/$app"
done
chmod -R u=rwX,go=rX "$TARGET"
find "$TARGET" -name release.json | sort | while read -r release; do
  echo "${release#"$TARGET/"}: $(jq -r '.version_name // .version' "$release")"
done
