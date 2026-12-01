# Fylvo for Android

Native Android client for Fylvo (Kotlin, Jetpack Compose, Material 3).

## Origin and license

This app is a modified copy of the Android client of the community fork
[Dvorinka/cloudreve](https://github.com/Dvorinka/cloudreve), taken from its
`android/` folder at commit `86853e5103a3200635b14c7d3b72b11277e45e17`.
The original app was written by Tomas Dvorak and Dixit Sabharwal and is
licensed under the GNU General Public License v3.0. This copy stays under the
same license, see [LICENSE](LICENSE). The first commit of this folder is the
unchanged import; every Fylvo change is in the commits after it.

Fylvo itself is a fork of [Cloudreve](https://github.com/cloudreve/cloudreve).
Neither project is affiliated with or endorses Fylvo.

## What Fylvo changed

- Own name, application ID and package `io.github.svenbuild.fylvo.android`, Fylvo
  icon and colors, the Inter font of the web app (SIL Open Font License, see
  [FONT-LICENSE-Inter.txt](FONT-LICENSE-Inter.txt)), a floating bottom bar
  with Home, Files, Shared and Account (like Google Drive, OneDrive and
  Dropbox; no photo tab). Offline files sit under
  Account and carry a pin in the lists.
- Access and refresh tokens are encrypted with a key held in the Android
  Keystore. Backups and device transfers exclude all app data.
- No plain `http://`. Release builds only connect over https with the
  system certificate authorities. Debug builds allow plain http to two test
  addresses only, see `app/src/debug/res/xml/network_security_config.xml`.
- No photo backup and no photo or media permissions.
- No Google Play update check, no browser (OAuth) sign-in, no
  `cloudreve://` links from other apps. The app talks only to the server
  address the user enters.
- The bearer token goes only to that server's exact origin. No HTTP logging.
- Sign-out also stops background jobs and deletes offline copies, cached
  downloads and the folder-backup and notification settings. Edited files whose
  changes are not on the server yet are asked about first (upload or discard);
  running uploads can finish first.
- After an expired sign-in only the password is asked for. Waiting uploads, the
  folder backup, a file shared into the app meanwhile and the folders used last
  go on when the same account (by its id) signs in on the same server; for any
  other account or server they are removed before anything is shown
  (`FylvoApp.settleKept`).
- Files of offline folders can be edited on the phone ("Edit"): the app makes
  a working copy, hands it to an editor app, and uploads every quiet save as a
  new version of the file (only if the file still has the version the edit is
  based on, otherwise as a conflict copy `<name> (phone conflict <date>)`).
  Nothing written on the phone is lost. Note: a save that an editor leaves half
  written for two minutes can be uploaded as a version. Fylvo accounts keep 10
  versions, so the version before stays in the history; with version retention
  switched off such a save can replace the last version.
- Every request names the app as `Fylvo-Android/<version>` (User-Agent), so the
  server's activity log can tell it apart.
- In-app updates from the own Fylvo server instead of a store: the app asks
  `api/v4/fylvo/android/latest` once per start and on "App version" under
  Account, downloads the APK, checks size, SHA-256, package name, version and
  that it is signed with the same key, then opens the system installer after
  a tap. Needs the `REQUEST_INSTALL_PACKAGES` permission (Android asks the user
  once to allow installs from Fylvo).
- "Shared with me": folders other Fylvo users share with you. Inside a
  shared folder the app offers only what the server's capability set allows
  (mirrors `frontend/src/util/permission.ts`).
- Customisation from the account (`api/v4/fylvo/prefs`, the same settings as the web app, see
  `design/customize-plan.md`): light, dark or like the device, six accent colours, list density,
  bottom tabs to choose and order (Files and Account always stay), swipe actions for list rows,
  the home page from building blocks, the start page, the places of the web sidebar as chips above
  My files, favourites (star), folder colours and tags (shown and set), the default view of My
  files. Under Account › Customise. With an older server everything stays as before.
- Sharing into Fylvo asks for the target folder first (the one used last, favourite folders, My
  files, any other); the upload checks before every file that the folder is still the chosen one.
- Shortcuts on the app icon (search, upload, favourites), a folder as its own icon on the home
  screen, and a home screen widget (search, upload, up to four favourites). Sign-out empties the
  widget and switches pinned folders off; they only open for the account they were made for.

- App lock (Account, off by default, only on this phone, removed at sign-out): fingerprint, face or the
  phone's PIN at every start of the app and after it was left (at once, 1 or 5 minutes); no content in
  the app overview, no screenshots (`data/AppLock.kt`, `LockActivity.kt`). Switching it on or off asks
  too. Shares (up to 500 files, if Android ends the app meanwhile), shortcuts, the widget and the way
  back from a storage's sign-in go on after the unlock, and so do files on their way to another app. While
  locked, other apps and Android's file picker get no Fylvo files and offer to open Fylvo (with "at once"
  it is always locked for them, unless both are visible; the files can be shared from Fylvo instead). On
  Android 9 an open dialog can be seen for a moment when coming back. Uploads, offline files,
  folder backup, notifications and the widget stay as they are: notifications and the widget still
  show names of files. Files already handed to another app stay readable there. It protects from people
  who hold the unlocked phone; the files on the phone are not encrypted by it.

- Only on this phone and removed at sign-out: unsaved text of the text editor (kept as a draft per
  account, offered again after the app was closed or crashed; it stays after an expired sign-in),
  where each video was left, and the folders files were moved to last. Addresses with a share
  password are never among them.
- Own files go to the trash without a question, with Undo; in shares and connected storages, and
  when deleting for good, the app asks first.

- Folder backup (Account): new files of a phone folder go up by themselves. An edited file becomes a
  new version only of the file this phone uploaded before and only while nobody changed that one;
  otherwise both are kept. Files that fail are listed and never hold up the others
  (`data/FolderBackup.kt`).
- "+" takes a photo with the phone's camera app (no camera permission). It lies in the app until it is
  uploaded; one that does not arrive (also at sign-out and for another account) is kept in
  Download/Fylvo, and when the phone is full it stays in the app until that works.
- Files themselves can be sent to another app; they are fetched into the cache first.
- Shares and received files (`api/v4/fylvo/inbox`): a notification (can be switched off) and a mark in
  the app, asked for every 15 minutes and when the app is opened. A tap on it, or on the message of a
  finished archive, opens the folder; only for the account it was made for.

- 1.6 brings more of the web app's functions (see `design/android-parity-plan.md`), each offered
  only where the account's group and the file's rights allow it:
  - Shares: "Shared by me" (chip above "Shared with me" and under Account) with views and
    downloads; edit, copy, send, delete; all link options (end, download limit, uploads by
    visitors, keep my view, README); sharing folders with chosen people (read or edit).
  - Share links of the own server open in the app (shared into Fylvo or pasted into the search;
    links of other servers are refused without a request). A share password stays in memory: it
    is never stored, logged, kept offline or put into the upload queue.
  - Text and Markdown files are edited in the app (up to 256 KB, Markdown with a preview); the
    editor saves only over the version it loaded, otherwise it offers a copy. New text files and
    Markdown notes from "+".
  - Versions (download, make current, delete), details with camera data, place (a map app only
    when the server has a map provider), history; "Empty trash".
  - Account: profile (name, picture; no Gravatar request), security (password, two-factor
    sign-in, app access, recent sign-ins), tasks.
  - Search with filters (type, size, date, tags) and in contents when the server has full-text
    search; archives (look inside zip and 7z, extract, pack as ZIP; no archive passwords).
  - "Edit" in another app also for files not kept offline (a working copy from the server, every
    quiet save goes up as a version, a conflict as a copy; an idle copy is finished after a day).
  - Upload a whole folder of the phone; connected storages can be connected (in a Custom Tab, on
    the server's way for apps), connected again, renamed and disconnected.

## Build

Needs JDK 17 and an Android SDK with platform 36.

```bash
cd android
./gradlew :app:assembleDebug        # app/build/outputs/apk/debug/app-debug.apk
./gradlew :app:testDebugUnitTest
```

Release builds are signed with the Fylvo key when both inputs exist,
otherwise `assembleRelease` produces an unsigned APK (never the debug key):

- Gradle property `fylvoKeystore` with the path of the keystore, for example
  in `~/.gradle/gradle.properties` (outside the repo).
- Environment variable `FYLVO_KEYSTORE_PASSWORD` at build time.

```bash
FYLVO_KEYSTORE_PASSWORD=... ./gradlew :app:assembleRelease   # app/build/outputs/apk/release/app-release.apk
```

Never commit a keystore or its password. Losing either means updates no
longer install over the existing app.

## Installing and updating on a phone

The app is not in the Play Store, so the first version is installed by hand from
the APK file:

- Android asks once whether the browser (or file manager) may install apps:
  allow it.
- Google Play Protect may show "App blocked to protect your device ... Play
  Protect hasn't seen an app from this developer before". The small link
  **Install anyway** continues; the big **OK** button cancels the install.
- After that, new versions arrive inside the app (Account, "Update to ...").
  Android asks once whether Fylvo may install apps, then "Do you want to update
  this app?". Play Protect can show its warning again for a new version; the
  same "Install anyway" applies. If the install is cancelled or blocked, the app
  says so and keeps offering the update.

Publishing a new version for the in-app update: build a signed release with a
higher `versionCode`, then run `scripts/publish-android.sh path/to/app-release.apk`
(see the script for the one-time setup on the NAS).
