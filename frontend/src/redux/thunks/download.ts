import i18next from "i18next";
import { closeSnackbar, enqueueSnackbar } from "notistack";
import streamSaver from "streamsaver";
import { getFileEntityUrl } from "../../api/api.ts";
import { FileResponse, FileType, Metadata } from "../../api/explorer.ts";
import { AppError, Code } from "../../api/request.ts";
import { GroupPermission } from "../../api/user.ts";
import { DefaultCloseAction } from "../../component/Common/Snackbar/snackbar.tsx";
import SessionManager from "../../session";
import { whileDownloading } from "../../session/reload.ts";
import { getFileLinkedUri } from "../../util";
import Boolset from "../../util/boolset.ts";
import "../../util/zip.js";
import CrUri, { Filesystem } from "../../util/uri.ts";
import { closeContextMenu } from "../fileManagerSlice.ts";
import { AppThunk } from "../store.ts";
import { confirmOperation, selectOption } from "./dialog.ts";
import {
  FileResponseWalked,
  longRunningTaskWithSnackbar,
  refreshSingleFileSymbolicLinks,
  walkAll,
  WalkSkipped,
} from "./file.ts";
import { downloadFileName, uniquePath, exportFormats, getConnectedFileUrl, inConnectedStorage } from "../../api/connected.ts";
import {
  askAboveFiles,
  fetchContent,
  newBusyState,
  ProviderGaveUp,
  retryBusy,
} from "../../component/FileManager/Connected/providerRetry.ts";

// Fylvo: the helper page of StreamSaver from this server, not from its author's site (vite.config.ts).
streamSaver.mitm = "/static/streamsaver/mitm.html?version=2.0.0";

// Fylvo: StreamSaver needs a service worker, which a page over plain http has not. There the
// content is collected in memory, as in Safari.
const createWriteStream = (name: string): WritableStream<Uint8Array> => {
  if (window.isSecureContext) {
    return streamSaver.createWriteStream(name);
  }
  const chunks: Uint8Array[] = [];
  return new WritableStream({
    write: (chunk) => void chunks.push(chunk),
    close: () => {
      const link = document.createElement("a");
      link.href = URL.createObjectURL(new Blob(chunks));
      link.download = name;
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 60000);
    },
  });
};

export function downloadFiles(index: number, files: FileResponse[]): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    if (files.length == 1 && files[0].type == FileType.file) {
      await dispatch(downloadSingleFile(files[0]));
    } else {
      await dispatch(downloadMultipleFiles(files));
    }
  };
}

// Fylvo: nobody is asked how to pack. The server does it where it may: that needs no memory on the
// device. Everything else is packed here in the browser.
export function downloadMultipleFiles(files: FileResponse[]): AppThunk {
  return async (dispatch, _getState) => {
    const uris = files.map((f) => new CrUri(getFileLinkedUri(f)));
    const shared = uris.every((u) => u.fs() == Filesystem.share && u.id() == uris[0].id());
    // Links to shares are packed here: the server would leave them out.
    const noLinks = !files.some((f) => f.metadata?.[Metadata.share_redirect]);
    const own = uris.every((u) => u.fs() == Filesystem.my);

    const groupPermission = new Boolset(SessionManager.currentUser()?.group?.permission);
    const byServer = noLinks && (shared || (own && groupPermission.enabled(GroupPermission.archive_download)));

    if (byServer) {
      try {
        await dispatch(backendBatchDownload(files, own));
        return;
      } catch (e) {
        if (shared || !serverCannotPack(e)) {
          throw e;
        }
      }
    }
    await dispatch(streamSaverDownload(files));
  };
}

// Too many files for the server, or something it leaves out of a ZIP (links to shares).
const serverCannotPack = (e: unknown) =>
  e instanceof AppError && [Code.TooManyUris, Code.FileCountLimitedReached, Code.ArchiveIncomplete].includes(e.code);

export function backendBatchDownload(files: FileResponse[], hasFallback = false): AppThunk {
  return async (dispatch, _getState) => {
    const downloadUrl = await longRunningTaskWithSnackbar(
      dispatch(
        getFileEntityUrl(
          {
            uris: files.map((f) => getFileLinkedUri(f)),
            archive: true,
            complete: hasFallback,
          },
          (e) => hasFallback && serverCannotPack(e),
        ),
      ),
      "application:fileManager.preparingBathDownload",
    );

    openDownload(downloadUrl.urls[0].url);
  };
}

// Fylvo: as a download link, a failure stays a failed download and does not replace the page.
const openDownload = (url: string) => {
  const link = document.createElement("a");
  link.href = url;
  link.download = "";
  link.rel = "noopener";
  document.body.appendChild(link);
  link.click();
  link.remove();
};

// Fylvo: at most ten names, then how many more.
const shortList = (names: string[]) =>
  names.length <= 10
    ? names.join(", ")
    : names.slice(0, 10).join(", ") + " " + i18next.t("application:connected.andMore", { count: names.length - 10 });

// Fylvo: lines that name what a walk left out (see WalkSkipped).
const skippedNotes = (skipped: WalkSkipped): string[] => {
  const notes: string[] = [];
  if (skipped.unreadable.length > 0) {
    notes.push(
      i18next.t("application:connected.downloadUnreadable", {
        count: skipped.unreadable.length,
        names: shortList(skipped.unreadable),
      }),
    );
  }
  if (skipped.names.length > 0) {
    notes.push(
      i18next.t("application:connected.downloadSkipped", {
        count: skipped.names.length,
        names: shortList(skipped.names),
      }),
    );
  }
  if (skipped.providerOnly.length > 0) {
    notes.push(
      i18next.t("application:connected.downloadProviderOnly", {
        count: skipped.providerOnly.length,
        names: shortList(skipped.providerOnly),
      }),
    );
  }
  if (skipped.omitted > 0) {
    notes.push(i18next.t("application:connected.downloadOmitted", { count: skipped.omitted }));
  }
  return notes;
};

export function streamSaverDownload(files: FileResponse[]): AppThunk {
  return async (dispatch, getState) => {
    const skipped: WalkSkipped = { names: [], omitted: 0, unreadable: [], providerOnly: [] };
    // Fylvo: busy answers of a connected storage's provider, counted over the whole download.
    const connected = files.some((f) => inConnectedStorage(f.path));
    // Ends waiting and retrying when the archive is no longer written (for example a cancel).
    const stopped = new AbortController();
    const busy = connected ? newBusyState(stopped.signal) : undefined;
    let stopReason = "";
    // The file whose content is being written into the archive.
    let activeName = "";
    // Files and folders: an exported name must not take the path of a folder either.
    let allWalked: FileResponseWalked[];
    try {
      allWalked = await longRunningTaskWithSnackbar(
        dispatch(walkAll(files, skipped, busy)),
        "application:fileManager.preparingBathDownload",
      );
    } catch (e) {
      if (e instanceof ProviderGaveUp) {
        enqueueSnackbar({
          message: [i18next.t(e.message), ...skippedNotes(skipped)].join(" "),
          variant: "error",
          persist: true,
          action: DefaultCloseAction,
        });
        return;
      }
      throw e;
    }
    const allFiles = allWalked.filter((f) => f.type == FileType.file);
    // Files of one name from several folders (search results) all stay in the archive.
    const paths = new Set<string>();
    allFiles.forEach((f) => (f.relativePath = uniquePath(f.relativePath, paths)));
    // Fylvo: many files from a connected storage take a while; ask first.
    if (connected && allFiles.length >= askAboveFiles) {
      try {
        await dispatch(confirmOperation(i18next.t("application:connected.manyFiles", { count: allFiles.length })));
      } catch (e) {
        return;
      }
    }

    const fileStream = createWriteStream((files.length == 1 ? files[0].name : "Download") + ".zip");
    const {
      siteConfig: {
        explorer: {
          config: { max_batch_size },
        },
      },
    } = getState();
    // Fylvo: in a connected storage one address at a time, right before its file.
    const maxBatch = connected ? 1 : Math.min(10, max_batch_size ?? 1);

    let current = 0;
    // Paths in the archive, so an exported document does not take the path of another file.
    const takenNames = new Set(allWalked.map((f) => f.relativePath.toLowerCase()));
    const pending: { file: FileResponseWalked; url: string }[] = [];
    const failedNames: string[] = [];

    const readableZipStream = new (window as any).ZIP({
      start(_ctrl: any) {
        // ctrl.close()
      },
      async pull(ctrl: any) {
        // Fylvo: one entry per call, fetched when the archive is ready for it: open responses
        // wait while earlier entries are written, and a provider allows only a few at once.
        // A file that fails is left out and named at the end.
        activeName = "";
        while (true) {
          if (stopped.signal.aborted) {
            ctrl.close();
            return;
          }
          if (pending.length == 0) {
            const batch = allFiles.slice(current, current + maxBatch);
            current += batch.length;
            if (batch.length == 0) {
              ctrl.close();
              return;
            }
            try {
              if (connected) {
                const url = await retryBusy(busy!, () => dispatch(getConnectedFileUrl(getFileLinkedUri(batch[0]))));
                if (url) {
                  pending.push({ file: batch[0], url });
                } else {
                  failedNames.push(batch[0].relativePath);
                }
              } else {
                const entityUrls = await dispatch(
                  getFileEntityUrl({
                    uris: batch.map((f) => getFileLinkedUri(f)),
                    skip_error: true,
                    download: true,
                  }),
                );
                batch.forEach((file, i) => {
                  const url = entityUrls.urls[i]?.url;
                  if (url) {
                    pending.push({ file, url });
                  } else {
                    failedNames.push(file.relativePath);
                  }
                });
              }
            } catch (e) {
              if (e instanceof Error && e.name == "AbortError") {
                ctrl.close();
                return;
              }
              console.warn("Failed to get entity urls", e);
              if (e instanceof ProviderGaveUp) {
                // The provider stayed busy: the archive ends here, the rest is named as missing.
                stopReason = e.message;
                failedNames.push(...allFiles.slice(current - batch.length).map((f) => f.relativePath));
                ctrl.close();
                return;
              }
              failedNames.push(...batch.map((f) => f.relativePath));
            }
            continue;
          }

          const next = pending.shift()!;
          try {
            // An error answer must not become a file in the archive; a busy provider is waited for.
            const fetchOne = () => fetchContent(next.url, stopped.signal);
            const res = busy ? await retryBusy(busy, fetchOne) : await fetchOne();
            const stream = () => res.body;
            try {
              ctrl.enqueue({ name: downloadFileName(next.file, next.file.relativePath, takenNames), stream });
            } catch (e) {
              res.body?.cancel().catch(() => {});
              throw e;
            }
            activeName = next.file.relativePath;
            return;
          } catch (e) {
            if (e instanceof Error && e.name == "AbortError") {
              ctrl.close();
              return;
            }
            console.warn("Failed to download", next.file.relativePath, e);
            failedNames.push(next.file.relativePath);
            if (e instanceof ProviderGaveUp) {
              stopReason = e.message;
              failedNames.push(...pending.map((p) => p.file.relativePath));
              failedNames.push(...allFiles.slice(current).map((f) => f.relativePath));
              ctrl.close();
              return;
            }
          }
        }
      },
    });

    if (window.WritableStream && readableZipStream.pipeTo) {
      try {
        await longRunningTaskWithSnackbar(
          whileDownloading(readableZipStream.pipeTo(fileStream)),
          "fileManager.batchDownloadStarted",
        );
      } catch (e) {
        console.log(e);
        // Ends the transfer that is running and every wait (Fylvo).
        stopped.abort();
        // A cancel by the user says nothing more.
        if (e instanceof Error && e.name == "AbortError") {
          return;
        }
        // Fylvo: a transfer broken off midway leaves an archive that cannot be opened; name the
        // file it broke on and what was left out before.
        enqueueSnackbar({
          message: [
            i18next.t("application:connected.archiveBroken"),
            activeName ? i18next.t("application:connected.archiveBrokenAt", { name: activeName }) : "",
            ...skippedNotes(skipped),
            failedNames.length > 0
              ? i18next.t("application:connected.downloadFailed", {
                  count: failedNames.length,
                  names: shortList(failedNames),
                })
              : "",
          ]
            .filter(Boolean)
            .join(" "),
          variant: "error",
          persist: true,
          action: DefaultCloseAction,
        });
        return;
      }
      // Fylvo: name what is missing from the archive.
      const notes = skippedNotes(skipped);
      if (stopReason) {
        notes.unshift(i18next.t(stopReason));
      }
      if (failedNames.length > 0) {
        notes.push(
          i18next.t("application:connected.downloadFailed", {
            count: failedNames.length,
            names: shortList(failedNames),
          }),
        );
      }
      if (notes.length > 0) {
        enqueueSnackbar({ message: notes.join(" "), variant: "warning", persist: true, action: DefaultCloseAction });
      }
    }
  };
}

// Fylvo: downloads a provider's document of a connected storage in a format the user picks; the
// usual one is offered first.
export function downloadInFormat(index: number, file: FileResponse): AppThunk {
  return async (dispatch) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    const formats = exportFormats(file);
    let format: string;
    try {
      format = await dispatch(
        selectOption(
          formats.map((f, i) => ({
            value: f,
            name: f.toUpperCase(),
            description: i == 0 ? i18next.t("application:connected.usualFormat") : "",
          })),
          "application:connected.downloadAs",
        ),
      );
    } catch (e) {
      // Cancelled.
      return;
    }
    await dispatch(downloadSingleFile(file, undefined, format));
  };
}

export function downloadSingleFile(file: FileResponse, preferredEntity?: string, exportFormat?: string): AppThunk {
  return async (dispatch, _getState) => {
    const isSharedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    if (isSharedFile) {
      file = await dispatch(refreshSingleFileSymbolicLinks(file));
    }

    const urlRes = await longRunningTaskWithSnackbar(
      dispatch(
        getFileEntityUrl({
          uris: [getFileLinkedUri(file)],
          entity: preferredEntity,
          download: true,
          export: exportFormat,
        }),
      ),
      "application:fileManager.preparingDownload",
    );

    const streamSaverName = urlRes.urls[0].stream_saver_display_name;
    if (streamSaverName) {
      // remove streamSaverParam from query
      const fileStream = createWriteStream(streamSaverName);
      const res = await fetch(urlRes.urls[0].url);
      const readableStream = res.body;
      if (!readableStream) {
        return;
      }

      // more optimized
      if (window.WritableStream && readableStream.pipeTo) {
        const downloadingSnackbar = enqueueSnackbar({
          message: i18next.t("fileManager.downloadingFile", {
            name: streamSaverName,
          }),
          variant: "loading",
          persist: true,
        });
        return whileDownloading(readableStream.pipeTo(fileStream)).finally(() => closeSnackbar(downloadingSnackbar));
      }
    } else if (inConnectedStorage(file.path)) {
      // Fylvo: the content of a connected storage can still fail at the provider after the
      // address was given.
      openDownload(urlRes.urls[0].url);
    } else {
      window.location.assign(urlRes.urls[0].url);
    }
  };
}
