# The Fylvo image. The server binary is built outside (scripts/build.sh), one per architecture:
# release/fylvo-linux-amd64 and release/fylvo-linux-arm64.
# The apps of the release, which the server offers as updates, are optional: .build/apps is empty
# or filled by scripts/unpack-app-updates.sh.
# Raise the Alpine version on purpose and test the image after it, also with TestFirstPageLooksTheSame
# (pkg/thumb) for a new LibreOffice.

# The Craft editors (office in the browser), fetched and checked against scripts/craft/craft.lock.
FROM --platform=$BUILDPLATFORM alpine:3.24 AS craft
RUN apk add --no-cache curl gnupg unzip brotli gzip
COPY scripts/craft /craft-scripts
# Fetched and checked anew for every release (see "system"), also when they stay the same.
ARG RELEASE
RUN sh /craft-scripts/fetch.sh /craft

# The programs from Alpine. RELEASE is another one for every release, so that each gets the newest
# packages. The layers of the image are made of the result: one with the same content as in the last
# release is taken from there (release.yml, cache-from), and nobody loads it again.
FROM alpine:3.24 AS system
COPY .build/parts.py /
ARG RELEASE
# Thumbnails and media info for images, videos, RAW photos and office files; aria2 for remote downloads.
# Installations from before the rename stored absolute paths /cloudreve/data/... in the database
# (storage policy, files, thumbnails). The link keeps them working.
RUN apk add --no-cache tzdata vips-tools ffmpeg libreoffice qpdf poppler-utils aria2 supervisor font-noto font-noto-cjk libheif libraw-tools \
    && mkdir -p /fylvo/data/temp/aria2 \
    && chmod -R 766 /fylvo/data/temp/aria2 \
    && ln -s /fylvo /cloudreve \
    && python3 -B /parts.py \
    && rm /parts.py

FROM system AS rest
RUN rm -r /parts

FROM alpine:3.24

WORKDIR /fylvo

# --link: a layer stays the same when one below it changes. What changes most comes last.
COPY --link --from=system /parts/libreoffice /
COPY --link --from=system /parts/graphics /
COPY --link --from=system /parts/fonts /
COPY --link --from=system /parts/qt /
COPY --link --from=system /parts/gtk /
COPY --link --from=system /parts/python /
COPY --link --from=rest / /
COPY --link --from=craft /craft /fylvo/craft
COPY --link .build/apps /fylvo/apps

ENV TZ=UTC \
    CR_ENABLE_ARIA2=1 \
    FYLVO_HEALTH_FILE=/tmp/fylvo-health \
    CR_SETTING_DEFAULT_thumb_ffmpeg_enabled=1 \
    CR_SETTING_DEFAULT_thumb_vips_enabled=1 \
    CR_SETTING_DEFAULT_thumb_libreoffice_enabled=1 \
    CR_SETTING_DEFAULT_media_meta_ffprobe=1 \
    CR_SETTING_DEFAULT_thumb_libraw_enabled=1

COPY --link .build/aria2.supervisor.conf .build/healthcheck.sh /fylvo/
COPY --link --chmod=755 .build/entrypoint.sh /fylvo/
# Set by BuildKit for the platform being built (docker build and docker buildx).
ARG TARGETARCH
COPY --link --chmod=755 release/fylvo-linux-${TARGETARCH} /fylvo/fylvo

EXPOSE 5212 6888 6888/udp

VOLUME ["/fylvo/data"]

# No HEALTHCHECK here: with one, Traefik takes a container that starts or is unhealthy out of its
# routes and answers 404 in its place, which sync clients take for deleted. docker-compose.yml has it.

ENTRYPOINT ["sh", "./entrypoint.sh"]
