# Self-hosting Fylvo

This guide starts where the [quick start](../README.md#quick-start) ends: Fylvo runs from a folder
(here `~/fylvo`) with `docker-compose.yml`, and you created the admin account. The examples use
`cloud.example.com` for Fylvo and `office.example.com` for office; use your own names.

Settings go into a file `.env` next to `docker-compose.yml`. Start from the template:

```bash
cd ~/fylvo
curl -fsSL -o .env https://raw.githubusercontent.com/svenbuild/fylvo/main/.env.example
```

The template has every setting commented out; the examples below are lines you add to `.env` (or
uncomment there). After changing `.env`, apply it with `docker compose up -d`. Fylvo listens only on the server itself
(`127.0.0.1:5212`) until you change `FYLVO_BIND`. The commands use `docker compose`; put `sudo` in
front if your user is not in the `docker` group.

## 1. https with a reverse proxy

Open Fylvo to the internet only through https. The simplest way is [Caddy](https://caddyserver.com/docs/install),
which gets and renews the certificate by itself. Point the DNS name to your server and open the
ports 80 and 443.

`/etc/caddy/Caddyfile`:

```caddy
cloud.example.com {
	reverse_proxy 127.0.0.1:5212
}
```

Add to `.env`:

```bash
FYLVO_URL=https://cloud.example.com
FYLVO_TRUSTED_PROXIES=172.16.0.0/12
```

```bash
docker compose up -d && sudo systemctl reload caddy
```

- Port 5212 stays closed to the outside, only the proxy on the server reaches it.
- `FYLVO_TRUSTED_PROXIES` lets Fylvo see the real address of each visitor (the proxy reaches the
  container from the Docker network). Without it every visitor looks like the proxy, and wrong
  passwords from a stranger also lock you out for a while. Set it **only** while port 5212 is
  closed to the outside (the default): anyone who reaches 5212 directly comes from the same
  Docker network and could then fake their address.
- With another proxy (nginx, Traefik): forward to `127.0.0.1:5212`, pass `Host`,
  `X-Forwarded-For` and `X-Forwarded-Proto`, allow WebSockets, and do not limit the size of
  request bodies (uploads come in chunks, but WebDAV clients send whole files).

**While Fylvo starts** (after an update the database may be migrated first) it already answers:
browsers get a page that reloads itself until the server is ready. Everything else (apps, WebDAV)
gets no answer, as while nothing listens (the container is being replaced): then the proxy answers.
It must do so with 502, 503 or 504, never with 200 or 404: the apps try again after a 5xx, while any other answer is taken as the
server's word. Caddy and nginx answer 502 by themselves. Traefik does when the address is written
down (file provider). When it finds the container by its labels, it answers 404 while the container
does not run, and also while Docker calls it starting or unhealthy: leave the `healthcheck` of
`docker-compose.yml` out there. To show people a page instead, keep the status and leave the API
and WebDAV alone, with Caddy:

```caddy
cloud.example.com {
	reverse_proxy 127.0.0.1:5212
	handle_errors 502 503 504 {
		@page header Accept *text/html*
		header Retry-After 5
		header @page Content-Type "text/html; charset=utf-8"
		respond @page `<!doctype html><meta http-equiv="refresh" content="5"><title>Fylvo is starting</title><p>Fylvo is starting.` {err.status_code}
		respond "" {err.status_code}
	}
}
```

Only what the proxy itself could not reach goes through `handle_errors`; Fylvo's own answers pass
unchanged.

## 2. Office in the browser

Fylvo has two office engines. Files open in the default one; the other is under "Open with".

- **Craft** is built in: WordCraft, GridCraft, DeckCraft and PdfCraft edit `.docx`, `.xlsx`,
  `.pptx` and `.pdf` in the browser itself (WebAssembly). The image carries fixed versions of
  them, checked against their signature and the sums in `scripts/craft/craft.lock` when the image
  is built. No extra container, no extra address, nothing to set up. The editors are young (alpha):
  Fylvo keeps the earlier versions of every file you save. They are offered on computers only,
  their interface does not fit a phone.
- **Collabora Online** is optional and described below. It handles many more formats, works on
  phones and lets several people edit a document at once, but runs as a second container with its
  own address.

The Craft editors run on Fylvo's own address under a strict Content-Security-Policy and contact no
other server. While one person edits a file, others open it read-only, in both engines.

`FYLVO_OFFICE_ENGINE` lists the engines in use, the default first: `craft,collabora`,
`collabora,craft`, or only one of them. Without it, Collabora is the default when
`FYLVO_OFFICE_URL` is set, otherwise Craft. Without Docker, run `scripts/craft/fetch.sh` once
next to the Fylvo binary (or set `FYLVO_CRAFT_DIR` to the folder it filled).

### Collabora Online

[Collabora Online](https://www.collabora.com/) opens Word, Excel and PowerPoint files
in the browser. It runs as a second container and needs its own address, which browsers reach
directly. It uses about 500 MB of memory once a document was opened.

Caddyfile, next to the block for Fylvo:

```caddy
office.example.com {
	# Collabora converts any file posted to these paths. Close them to the outside.
	@tools path_regexp (?i)/(cool|lool)/+(convert-to|extract-link-targets|extract-document-structure|transform-document-structure|get-thumbnail|render-search-result)
	respond @tools 403
	reverse_proxy 127.0.0.1:9980
}
```

Add to `.env`, next to the lines from step 1:

```bash
FYLVO_OFFICE_URL=https://office.example.com
OFFICE_BEHIND_HTTPS=true
```

```bash
docker compose --profile office up -d && sudo systemctl reload caddy
```

Open a `.docx` file in Fylvo: it opens in the editor. From now on, use `--profile office` with
every `docker compose` command that should include office (`up`, `pull`).

Collabora must reach `FYLVO_URL` from inside its container, so the address has to resolve and be
reachable from the server itself. Without a proxy, in a home network, use the address of the
server for both and open the ports to your network: `FYLVO_URL=http://192.168.1.10:5212`,
`FYLVO_OFFICE_URL=http://192.168.1.10:9980`, `FYLVO_BIND=5212`, `OFFICE_BIND=9980`,
`OFFICE_BEHIND_HTTPS=false`, and no `FYLVO_TRUSTED_PROXIES` (see step 1).

## 3. Backup and restore

Everything Fylvo keeps is in the folder `~/fylvo`: your files and the database in `data/`, the
settings in `.env`. Back up the whole folder. Stop Fylvo for the copy, so the database is
consistent; it takes as long as copying your files. Recent changes may also be in the `-wal`
and `-shm` files next to the database (`fylvo.db`, or `cloudreve.db` on older installs);
copying the whole folder includes them. Keep `data/` on a local disk, not on NFS or SMB.

```bash
bash -euc '
  cd ~/fylvo
  B=$HOME/fylvo-backup-$(date +%F-%H%M%S).tar.gz
  docker compose stop fylvo
  trap "docker compose start fylvo" EXIT
  sudo sh -c "umask 077 && tar -czf $B.part -C $HOME fylvo && mv $B.part $B"
  echo "Backup: $B"
'
```

Fylvo is started again in any case; the backup is only made when Fylvo stopped. Each run makes a
new file with date and time; a failed run leaves at most a `.part` file and reports an error. Run
one backup at a time. The archive
holds all your files and settings, so only root may read it (`umask 077`); copy it with `sudo`.

Keep the backup on another disk or machine. For large amounts of data, a tool that copies only
changes (`rsync`, `restic`, `borg`) is faster: stop Fylvo, copy the folder, start it again.

Restore a backup: the commands unpack it next to the current folder first and swap the two only
when that worked. They stop at the first error; until the swap your current Fylvo is untouched.
Unpacking needs free space for a second copy of your data.

```bash
B=$HOME/fylvo-backup-<date and time>.tar.gz
bash -euc '
  cd ~
  [ ! -e fylvo-old ] && [ ! -e fylvo-restore ] || { echo "Move ~/fylvo-old and ~/fylvo-restore away first."; exit 1; }
  mkdir fylvo-restore
  sudo tar -xzf "$1" -C fylvo-restore
  sudo test -d fylvo-restore/fylvo/data
  (cd fylvo && docker compose --profile office down)
  sudo mv fylvo fylvo-old
  sudo mv fylvo-restore/fylvo fylvo
  rmdir fylvo-restore
  cd fylvo && docker compose up -d
' restore "$B"
```

`--profile office` stops office too, if you use it; with office, start it again with
`docker compose --profile office up -d`. If your user is not in the `docker` group, write
`sudo docker compose` in the compose lines (also in the backup block).

On a new server, with Docker installed and no `~/fylvo` yet, unpacking is enough:
`B=~/fylvo-backup-<date and time>.tar.gz; sudo tar -xzf "$B" -C ~ && cd ~/fylvo && docker compose up -d`.
Set up the reverse proxy of step 1 again.

If an update is the problem, not the data: before `docker compose up -d`, set the image in
`docker-compose.yml` to the version that worked, for example `ghcr.io/svenbuild/fylvo:1.0.0`.

Sign in and open a few files. Delete `~/fylvo-old` when everything is there. A backup from an
older Fylvo version starts with the current image too; Fylvo updates the database by itself.

## 4. Update

Make a backup first (step 3), then:

```bash
cd ~/fylvo
docker compose pull
docker compose up -d
```

The image tag `1` in `docker-compose.yml` follows all 1.x releases. A new major version (2.x) is
announced in the [release notes](https://github.com/svenbuild/fylvo/releases) with the steps it
needs; you switch to it by changing the tag. With office, add `--profile office` to both commands.

If you are converting from Cloudreve 3, finish the conversion with 1.2.0 and check it before updating.

**Health.** `/healthz` answers without a login and without details: 200 (`ok`, or `starting` while
Fylvo starts) or 503 (`unhealthy`) when for longer than a minute the database does not answer, the
data folder cannot be written or its disk has no free block. A start that takes longer than an hour
also counts as unhealthy; nothing is ended because of it, a long migration goes on.
`docker-compose.yml` has it checked every 30 seconds with `healthcheck.sh` of the image (add the
lines to an older file of yours), `docker ps` shows the result. Docker alone restarts
nothing because of it.

**Messages to admins.** Fylvo tells its admins when the disk of the data folder is nearly full, when
background tasks keep failing, when the database reports errors and when mails cannot be sent: under
the bell of the web app for as long as it lasts (problems with mails until the next one was sent),
and when SMTP is set up a mail is tried too, which may get lost. Each problem is told once until it is solved, and once a
day at most when it comes and goes. The switch is in the settings under "Server".

## 5. Connect the apps

Download the apps from the [releases](https://github.com/svenbuild/fylvo/releases). When you sign
in, type the address of your server (`https://cloud.example.com`). The Android app only connects
over https.

| App | Install |
| --- | --- |
| Android | Open `Fylvo-Android-<version>.apk` on the phone and allow the installation. Android shows a warning because the app is not from the Play Store. |
| Windows | Unpack `Fylvo-Desktop-<version>-windows-x64.zip`, right-click `install.ps1`, "Run with PowerShell". The first time it asks for admin rights once, to trust the certificate the package is signed with. Then "Add drive" and sign in in the browser. |
| Linux (preview) | AppImage: make it executable and start it. `.deb`: `sudo apt install ./<file>.deb`. `.rpm`: `sudo dnf install ./<file>.rpm`. Then "Add drive". |

WebDAV works with any client: address `https://cloud.example.com/dav`, your email as user name and
a WebDAV account you create under "Connect & Mount" in the web app.

**App updates from your server.** The apps ask your server for new versions. The Docker image
carries the apps of its release, so an update of the server (step 4) is all it takes. Signed-in
apps find the new version within a few hours and install it after asking (Android) or when nothing
syncs (Windows, Linux). The apps only accept packages signed with the same key as the installed
app.

Packages in `data/android` and `data/desktop` count too: for each app the server offers the newer
of the two. Older ones there do no harm and can be deleted. To offer the apps of a release without
its image (a server started from the archive, or to hold the server back), unpack its
`fylvo-app-updates-<version>.tar.gz` there; if the download or the unpacking fails, the old ones
stay:

```bash
V=1.0.0   # the release
bash -euc '
  T=$(mktemp -d); trap "rm -rf $T" EXIT
  curl -fsSL -o $T/apps.tar.gz https://github.com/svenbuild/fylvo/releases/download/v$1/fylvo-app-updates-$1.tar.gz
  mkdir $T/new && tar --no-same-owner -xzf $T/apps.tar.gz -C $T/new
  cd ~/fylvo/data
  sudo rm -rf android.old desktop.old
  for d in android desktop; do
    [ -d $T/new/$d ] || continue
    [ ! -e $d ] || sudo mv $d $d.old
    sudo cp -r $T/new/$d $d
  done
  sudo rm -rf android.old desktop.old
' apps "$V"
```

## 6. Google Drive and OneDrive

Optional. Users can connect their own Google Drive or OneDrive and see it as a folder next to
their files in Fylvo. For this, you register Fylvo once at each provider and enter the ID and
secret in the admin panel: [Google Drive](connect-google-drive.md),
[OneDrive](connect-onedrive.md). Both need Fylvo with https under a domain name (step 1).

Fylvo only reads connected storages at first: users can browse, open and download. To let them
also upload, create, rename, move, delete and save there, add this to `.env` and start Fylvo
again:

```bash
FYLVO_CONNECTED_WRITE=1
```

Without the line nothing in a Google Drive or OneDrive is changed by Fylvo, and the apps offer
no such action there.

The phone app can connect a storage itself: it opens a page of your server in the phone's
browser, which names the Fylvo account and asks before the sign-in at the provider starts. This
works only where Fylvo runs with https. To turn it off, so that storages are connected in the
web app only, add this to `.env` and start Fylvo again:

```bash
FYLVO_CONNECTED_APP_SIGNIN=0
```

If a proxy in front of Fylvo writes its own log, keep the secrets of a sign-in out of it. For
addresses below `/api/v4/fylvo/connected/` do not log the path of `start/...`, `content/...`
and `thumb/...`, the query of `callback`, the headers `Cookie`, `Set-Cookie`, `Authorization`
and `Referer`, the `Location` of answers, or any request or answer body. Fylvo's own log leaves
headers and bodies out and replaces the secret parts of addresses.

Preview pictures of files in a connected storage are the provider's own. Fylvo fetches one
when somebody looks at the file, never ahead, and keeps it in `data/connected-thumbs` so the
provider is asked once per version of a file. The folder may grow to 256 MB; then the pictures
used longest ago go first. Disconnecting a storage removes its pictures. To set another size
in megabytes (`0` keeps none), add this to `.env` and start Fylvo again:

```bash
FYLVO_CONNECTED_THUMB_CACHE_MB=64
```

Fylvo checks every connection to a provider and refuses internal addresses. If the server goes
out through a proxy (`HTTPS_PROXY`), the proxy decides which targets are reachable: Fylvo can
only check the address and its own name lookup, so the proxy itself has to block internal
addresses.

## 7. Search in the content of files

An admin switches it on under File system, Full-text search. Fylvo then reads text files, web
pages, PDFs and documents of Office and LibreOffice on local storage in the background, one after
the other, and everybody finds their own files by what is in them. Encrypted files and scanned
pictures are left out, so are PDFs, web pages and office documents above 32 MB. Of a long text the
first 512 KB count. It needs a Linux server and SQLite as the database, which is the default;
elsewhere Meilisearch and Tika can be set up instead. Choose the search engine there, then switch
it on: nothing is chosen by itself. A PDF that takes too much work to read counts as one without
text until it changes.

Symbolic links are not followed: the folder of the storage (the part of its naming rule before the
first variable) may be one, the folders in it may not. Of files that were imported from elsewhere no
folder in the path may be one. Other files are stored and found by name as before. Fylvo needs the
right to list each of these folders.

The index is in `data/search-index`, apart from the database, and needs about four times as much space as
the text in the files. It holds that text, so protect it like the files. A hit is shown only while the size and the date of its file on the disk are those
that were read. A backup does not need it
(the folder is marked with `CACHEDIR.TAG`): if it is missing, Fylvo makes it again. Indexing stops while less than
1 GB of disk space is free or the index takes more than a quarter of the space that it and the free
space are together, and for 15 minutes at a time when a storage does not answer. Copies come
in and the text of deleted files leaves the index within a day, not while indexing is paused. Switching the
search off only ends its use: to delete the text in it, wait a minute and delete `data/search-index`
by hand. If the index is damaged, or something else is in its place, the search is off and the log
says so: switch it off, delete or move that folder and switch it on again.

## 8. Find damaged files

An admin switches it on in the settings under Server. Fylvo then reads the unencrypted files on local
storage policies slowly, keeps their checksums in `data/checksums.db` and reads them again every 90 days.
If the content of a file changed but not its size and date, admins get a message and the log names the
file. Nothing is changed or deleted. A file that was restored with other bytes but the same size and date
is reported once, too. Reading drops the checked file from the page cache of the system. Nothing is
written while less than 1 GB of disk space is free.
