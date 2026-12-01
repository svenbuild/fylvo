import i18next from "i18next";
import { enqueueSnackbar } from "notistack";
import {
  getFileEntityUrl,
  getFileInfo,
  sendCreateUploadSession,
  sendCreateViewerSession,
  sendDeleteUploadSession,
  sendUpdateFile,
  sendUploadChunk,
} from "../../api/api.ts";
import { newBusyState, ProviderGaveUp, retryBusy } from "../../component/FileManager/Connected/providerRetry.ts";
import {
  FileResponse,
  FileType,
  Metadata,
  UploadCredential,
  Viewer,
  ViewerAction,
  ViewerType,
} from "../../api/explorer.ts";
import { AppError, Code } from "../../api/request.ts";
import { DefaultCloseAction } from "../../component/Common/Snackbar/snackbar.tsx";
import { canUpdate, getActionOpt } from "../../component/FileManager/ContextMenu/useActionDisplayOpt.ts";
import { FileManagerIndex } from "../../component/FileManager/FileManager.tsx";
import { getPaginationState } from "../../component/FileManager/Pagination/PaginationFooter.tsx";
import SessionManager, { UserSettings } from "../../session";
import { isTrueVal } from "../../session/utils.ts";
import { usableViewers } from "../../component/FileManager/Connected/usableViewers.ts";
import { ConnectedCode, getConnectedUploadState, inConnectedStorage, uniquePath } from "../../api/connected.ts";
import { dataUrlToBytes, fileExtension, fileNameNoExt, getFileLinkedUri, sizeToString } from "../../util";
import { base64Encode } from "../../util/base64.ts";
import CrUri, { CrUriPrefix } from "../../util/uri.ts";
import { closeContextMenu, ContextMenuTypes, fileUpdated, setPage } from "../fileManagerSlice.ts";
import {
  closeImageEditor,
  setArchiveViewer,
  setCodeViewer,
  setCraftViewer,
  setCustomViewer,
  setDrawIOViewer,
  setEpubViewer,
  setExcalidrawViewer,
  setImageEditor,
  setImageViewer,
  setMarkdownViewer,
  setMusicPlayer,
  setPdfViewer,
  setPhotopeaViewer,
  setSearchPopup,
  setSidebar,
  setVideoViewer,
  setViewerSelector,
  setWopiViewer,
} from "../globalStateSlice.ts";
import { Viewers, ViewersByID } from "../siteConfigSlice.ts";
import { AppThunk } from "../store.ts";
import { askSaveAs, askStaleVersionAction } from "./dialog.ts";
import { longRunningTaskWithSnackbar, refreshSingleFileSymbolicLinks, uploadTargetAt } from "./file.ts";
import { navigateReconcile, refreshFileList, uploadRawFile } from "./filemanager.ts";

export interface ExpandedViewerSetting {
  [key: string]: Viewer[];
}

export const builtInViewers = {
  image: "image",
  photopea: "photopea",
  monaco: "monaco",
  drawio: "drawio",
  markdown: "markdown",
  video: "video",
  pdf: "pdf",
  epub: "epub",
  music: "music",
  excalidraw: "excalidraw",
  archive: "archive",
};

export function openViewers(
  index: number,
  file: FileResponse,
  size?: number,
  preferredVersion?: string,
  ignorePreference?: boolean,
): AppThunk {
  return async (dispatch, getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    const {
      siteConfig: { explorer },
    } = getState();

    const ext = fileExtension(file.name) ?? "";
    const entitySize = size ?? file.size;

    // Try user preference
    const userPreference = SessionManager.get(UserSettings.OpenWithPrefix + ext);
    const usable = (id?: string) => !!id && !!ViewersByID[id] && usableViewers(file, [ViewersByID[id]]).length > 0;
    if (!ignorePreference && usable(userPreference)) {
      dispatch(openViewer(file, ViewersByID[userPreference], entitySize, preferredVersion));
      return;
    }

    const viewerOptions = usableViewers(file, Viewers[ext]);

    if (!ignorePreference && viewerOptions.length == 1) {
      dispatch(openViewer(file, viewerOptions[0], entitySize, preferredVersion));
      return;
    }

    const globalDefaultViewer = explorer?.config?.default_viewer_mapping?.[ext];
    if (!ignorePreference && globalDefaultViewer && usable(globalDefaultViewer)) {
      dispatch(openViewer(file, ViewersByID[globalDefaultViewer], entitySize, preferredVersion));
      return;
    }

    // open viewer selection dialog
    dispatch(
      setViewerSelector({
        open: true,
        file,
        entitySize,
        viewers: viewerOptions,
        version: preferredVersion,
      }),
    );
  };
}

export function openViewer(
  file: FileResponse,
  viewer: Viewer,
  size: number,
  preferredVersion?: string,
  forceNotOpenInNew?: boolean,
): AppThunk {
  return async (dispatch, getState) => {
    // Fylvo: also for a viewer named in the address (?viewer=).
    if (usableViewers(file, [viewer]).length == 0) {
      enqueueSnackbar({ message: i18next.t("common:errors.40920"), variant: "warning", action: DefaultCloseAction });
      return;
    }
    // Fylvo: the new window finds the file only in the folder that is open here; another one (start page,
    // favorites, search) opens in place.
    const listed = getState().fileManager[FileManagerIndex.main].list?.files.some((f) => f.id == file.id);
    if (listed && !forceNotOpenInNew && viewer.type != ViewerType.custom && isTrueVal(viewer.props?.openInNew ?? "")) {
      const currentUrl = new URL(window.location.href);
      currentUrl.searchParams.set("viewer", viewer.id ?? "");
      currentUrl.searchParams.set("version", preferredVersion ?? "");
      currentUrl.searchParams.set("open", file.id ?? "");
      currentUrl.searchParams.set("size", size.toString());
      window.open(currentUrl.toString(), "_blank");
      return;
    }

    // Warning for large file
    if (viewer.max_size && size > viewer.max_size) {
      enqueueSnackbar({
        message: i18next.t("fileManager.viewerFileSizeWarning", {
          file_size: sizeToString(size),
          max: sizeToString(viewer.max_size),
          app: i18next.t(viewer.display_name),
        }),
        variant: "warning",
        action: DefaultCloseAction,
      });
    }

    const isSharedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    const originalFileId = file.id;

    if (isSharedFile) {
      file = await dispatch(refreshSingleFileSymbolicLinks(file));
    }

    if (viewer.type == ViewerType.builtin) {
      let primaryEntity = file.primary_entity;
      if (isSharedFile) {
        const fileInfo = await dispatch(getFileInfo({ uri: getFileLinkedUri(file) }));
        primaryEntity = fileInfo.primary_entity;
      }
      switch (viewer.id) {
        case builtInViewers.image: {
          // open image viewer
          const fm = getState().fileManager[FileManagerIndex.main];
          // Fylvo: alone when it is not in the shown folder (start page, search).
          const fileIndex = fm.list?.files?.findIndex((f) => f.id == originalFileId) ?? -1;
          dispatch(setSearchPopup(false));
          dispatch(
            setImageViewer({
              open: true,
              index: fileIndex,
              file,
              exts: viewer.exts,
              version: preferredVersion,
            }),
          );
          break;
        }
        case builtInViewers.photopea:
          dispatch(
            setPhotopeaViewer({
              open: true,
              file,
              version: preferredVersion ?? primaryEntity,
            }),
          );
          break;
        case builtInViewers.monaco:
          dispatch(
            setCodeViewer({
              open: true,
              file,
              version: preferredVersion ?? primaryEntity,
            }),
          );
          break;
        case builtInViewers.drawio:
          dispatch(
            setDrawIOViewer({
              open: true,
              file,
              version: preferredVersion,
              host: viewer.props?.host,
            }),
          );
          break;
        case builtInViewers.markdown:
          dispatch(
            setMarkdownViewer({
              open: true,
              file,
              version: preferredVersion ?? primaryEntity,
            }),
          );
          break;
        case builtInViewers.excalidraw:
          dispatch(
            setExcalidrawViewer({
              open: true,
              file,
              version: preferredVersion ?? primaryEntity,
            }),
          );
          break;
        case builtInViewers.video:
          dispatch(
            setVideoViewer({
              open: true,
              file,
              version: preferredVersion,
            }),
          );
          break;
        case builtInViewers.pdf:
          dispatch(
            setPdfViewer({
              open: true,
              file,
              version: preferredVersion,
            }),
          );
          break;
        case builtInViewers.epub:
          dispatch(
            setEpubViewer({
              open: true,
              file,
              version: preferredVersion,
            }),
          );
          break;
        case builtInViewers.archive:
          dispatch(
            setArchiveViewer({
              open: true,
              file,
              version: preferredVersion,
            }),
          );
          break;
        case builtInViewers.music: {
          // open image viewer
          const fm = getState().fileManager[FileManagerIndex.main];
          let fileIndex = -1;
          let files: FileResponse[] = [];
          const listed = fm.list?.files?.some((f) => f.id == originalFileId);
          if (preferredVersion || !listed) {
            fileIndex = 0;
            files = [file];
          } else {
            fm.list?.files?.forEach((f) => {
              if (f.id == originalFileId) {
                fileIndex = files.length;
                f = { ...file };
              }

              if (viewer.exts.indexOf(fileExtension(f.name) ?? "") > -1) {
                files.push(f);
              }
            });
          }
          if (fileIndex >= 0) {
            dispatch(
              setMusicPlayer({
                files: files,
                startIndex: fileIndex,
                version: preferredVersion,
              }),
            );
          }
          break;
        }
      }
    } else if (viewer.type == ViewerType.wopi) {
      return dispatch(openWopiViewer(file, viewer, preferredVersion));
    } else if (viewer.type == ViewerType.custom) {
      return dispatch(openCustomViewer(file, viewer, preferredVersion));
    }
  };
}

export function openCustomViewer(file: FileResponse, viewer: Viewer, preferredVersion?: string): AppThunk {
  return async (dispatch, getState) => {
    const entityUrl = await longRunningTaskWithSnackbar(
      dispatch(
        getFileEntityUrl({
          uris: [getFileLinkedUri(file)],
          entity: preferredVersion,
          use_primary_site_url: true,
        }),
      ),
      "fileManager.preparingOpenFile",
    );

    const currentUser = SessionManager.currentUser();

    // Mirrors the fallback in useGeneratedTheme (App.tsx): explicit user
    // preference wins, otherwise fall back to the OS/browser preference.
    const darkModePreference = getState().globalState.darkMode;
    const isDarkMode =
      darkModePreference === undefined
        ? window.matchMedia?.("(prefers-color-scheme: dark)").matches
        : darkModePreference;

    const vars: { [key: string]: string } = {
      src: encodeURIComponent(entityUrl.urls[0].url),
      src_raw: entityUrl.urls[0].url,
      src_raw_base64: base64Encode(entityUrl.urls[0].url),
      name: encodeURIComponent(file.name),
      version: preferredVersion ? preferredVersion : "",
      id: file.id,
      user_id: currentUser?.id ?? "",
      user_display_name: encodeURIComponent(currentUser?.nickname ?? ""),
      theme: isDarkMode ? "dark" : "light",
      dark: isDarkMode ? "1" : "0",
    };

    // replace variables in viewer.url
    let url = viewer.url;
    if (!url) {
      console.error("Viewer URL not set");
      return;
    }
    for (const key in vars) {
      url = url.replace(`{$${key}}`, vars[key]);
    }

    // if url matches custom scheme pattern like nplayer://xxx, use window.location.assign
    if (/^(?!https?:\/\/)[a-zA-Z0-9]+:\/\//.test(url)) {
      window.location.assign(url);
      return;
    }

    if (isTrueVal(viewer.props?.openInNew ?? "")) {
      window.window.open(url);
      return;
    }

    // open viewer
    dispatch(setCustomViewer({ open: true, url, file, version: preferredVersion }));
  };
}

export function openWopiViewer(file: FileResponse, viewer: Viewer, preferredVersion?: string): AppThunk {
  return async (dispatch, _getState) => {
    const displayOpt = getActionOpt([file], Viewers, ContextMenuTypes.file);
    const action = !preferredVersion && canUpdate(displayOpt) ? ViewerAction.edit : ViewerAction.view;

    const viewerSession = await longRunningTaskWithSnackbar(
      dispatch(
        sendCreateViewerSession({
          uri: getFileLinkedUri(file),
          viewer_id: viewer.id,
          preferred_action: action,
          version: preferredVersion,
        }),
      ),
      "fileManager.preparingOpenFile",
    );

    if (!viewerSession.wopi_src) {
      return;
    }
    // Fylvo: a Craft editor runs in a page of this server, which makes the WOPI calls itself.
    dispatch(
      (viewer.props?.craft ? setCraftViewer : setWopiViewer)({
        open: true,
        src: viewerSession.wopi_src,
        session: viewerSession.session,
        edit: viewerSession.edit,
        viewer,
        file: file,
        version: preferredVersion,
      }),
    );
  };
}

export function onImageViewerIndexChange(file: FileResponse): AppThunk {
  return async (dispatch, getState) => {
    const {
      globalState: { sidebarOpen },
    } = getState();
    if (sidebarOpen) {
      dispatch(
        setSidebar({
          open: true,
          target: file,
        }),
      );
    }
  };
}

export function switchToImageEditor(file: FileResponse, version?: string): AppThunk {
  return async (dispatch, getState) => {
    const {
      globalState: { imageViewer },
    } = getState();
    if (!imageViewer) {
      return;
    }

    const isSharedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    if (isSharedFile) {
      const fileInfo = await dispatch(getFileInfo({ uri: getFileLinkedUri(file) }));
      version = fileInfo.primary_entity;
    }

    dispatch(
      setImageViewer({
        ...imageViewer,
        open: false,
      }),
    );

    dispatch(
      setImageEditor({
        open: true,
        file,
        version: version ?? file.primary_entity,
      }),
    );
  };
}

export function switchToImageViewer(): AppThunk {
  return async (dispatch, getState) => {
    const {
      globalState: { imageViewer },
    } = getState();
    dispatch(closeImageEditor());
    if (imageViewer) {
      dispatch(setImageViewer({ ...imageViewer, open: true }));
    }
  };
}

export function saveImage(
  name: string,
  data: string,
  file: FileResponse,
  version?: string,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState) => {
    if (!version) {
      version = file.primary_entity;
    }

    const isSharedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    let originFileUri = new CrUri(getFileLinkedUri(file));
    if (name != file.name) {
      if (isSharedFile) {
        // For symbolic link, we need to save to the same folder as the link
        originFileUri = new CrUri(file.path);
      }

      originFileUri = originFileUri.parent().join(name);
    }

    // Fylvo: a copy under a new name in a connected storage replaces nothing.
    const uri = originFileUri.toString();
    const savedImageFile = await dispatch(
      saveFile(uri, await dataUrlToBytes(data), version, false, false, name != file.name, idOf(file)),
    );
    if (savedImageFile) {
      const {
        globalState: { imageViewer },
      } = getState();
      if (imageViewer) {
        dispatch(
          setImageViewer({
            ...imageViewer,
            file: name != file.name ? file : savedImageFile,
          }),
        );
      }
    }
    return savedImageFile;
  };
}

// Fylvo: a new file in a connected storage from an editor, through an upload session: it only
// creates, so a taken name is refused (40004, at OneDrive also 40905 for another case), never
// replaced, also when the name is taken while the parts go. Parts go one after another, busy
// answers wait (as for downloads); an unknown outcome reloads the list and keeps the editor's
// content. Errors are told here; undefined when nothing was saved.
function connectedSaveNew(
  uri: string,
  data: any,
  // A taken name is thrown instead of told.
  throwTaken = false,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch) => {
    const blob = data instanceof Blob ? data : new Blob([data]);
    let session: UploadCredential | undefined;
    try {
      session = await dispatch(sendCreateUploadSession({ uri, size: blob.size, policy_id: "" }));
      const id = session.session_id;
      const partSize = session.chunk_size > 0 ? session.chunk_size : Math.max(blob.size, 1);
      const parts = Math.max(1, Math.ceil(blob.size / partSize));
      const busy = newBusyState();
      let file: unknown;
      for (let i = 0; i < parts; i++) {
        const part = blob.slice(i * partSize, (i + 1) * partSize);
        file = await retryBusy(busy, () => dispatch(sendUploadChunk(id, part, i)));
      }
      if (!file) {
        // The last part was answered without the file: where it stands is not known.
        throw new AppError({ code: ConnectedCode.OutcomeUnknown, msg: "", data: undefined });
      }
      return file as FileResponse;
    } catch (e) {
      let code = e instanceof AppError ? e.code : undefined;
      let message = e instanceof Error ? e.message : String(e);
      if (e instanceof ProviderGaveUp) {
        // Busy too often, or the storage needs a reconnect.
        message = i18next.t(e.message == new ProviderGaveUp().message ? "common:errors.40923" : e.message);
      } else if (session && code === undefined) {
        // An answer lost on the way: the server says where the upload stands.
        try {
          const state = await dispatch(getConnectedUploadState(session.session_id));
          if (state.state == "done" && state.file) {
            return state.file;
          }
          if (state.state == "failed" && state.code) {
            code = state.code;
          } else if (!(state.state == "receiving" && state.received < blob.size)) {
            code = ConnectedCode.OutcomeUnknown;
          }
        } catch (_) {
          code = ConnectedCode.OutcomeUnknown;
        }
        if (code !== undefined) {
          message = i18next.t(`common:errors.${code}`);
        }
      }
      if (code == ConnectedCode.OutcomeUnknown) {
        // It may be there: the list shows it; the editor keeps its content, nothing is sent again.
        dispatch(refreshFileList(FileManagerIndex.main));
      } else if (session) {
        // Nothing stays open at the server (also when it is busy at first).
        const id = session.session_id;
        retryBusy(newBusyState(), () => dispatch(sendDeleteUploadSession({ id, uri }))).catch(() => undefined);
      }
      if (!message && code !== undefined) {
        message = i18next.t(`common:errors.${code}`);
      }
      const taken = code == ConnectedCode.ObjectExists || code == connectedCaseTaken;
      if (taken && throwTaken) {
        throw new AppError({ code, msg: message, data: undefined });
      }
      enqueueSnackbar({
        message: taken ? i18next.t("application:connected.nameTaken") : message,
        variant: "warning",
        action: DefaultCloseAction,
      });
      return undefined;
    }
  };
}

// A name that differs only in case from one that is there (OneDrive).
const connectedCaseTaken = 40905;

// Fylvo: names no version, so the server replaces nothing: it only creates, and refuses a name that is
// there (40001), also one the list does not show.
const createOnly = "-";
const maxCopyNames = 100;

// Fylvo: saves as a new file into the folder. A name that is taken gets a number behind it. Where nothing
// may be created, another place is asked for.
function saveCopy(
  folder: string,
  name: string,
  data: any,
  taken: Set<string>,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch) => {
    const nameTaken = async (uri: string, code: number) => {
      if (code != Code.ParamErr) {
        return [Code.ObjectExists, Code.NameCaseTaken, Code.StaleVersion].includes(code);
      }
      try {
        await dispatch(getFileInfo({ uri }, true));
        return true;
      } catch (e) {
        return false;
      }
    };
    for (let n = 0; n < maxCopyNames; n++) {
      const uri = new CrUri(folder).join(uniquePath(name, taken)).toString();
      try {
        return await dispatch(
          inConnectedStorage(uri)
            ? connectedSaveNew(uri, data, true)
            : sendUpdateFile({ uri, previous: createOnly }, data, { bypassSnackbar: () => true }),
        );
      } catch (e) {
        const code = e instanceof AppError ? e.code : undefined;
        if (code !== undefined && (await nameTaken(uri, code))) {
          continue;
        }
        enqueueSnackbar({
          message: e instanceof Error ? e.message : String(e),
          variant: "error",
          action: DefaultCloseAction,
        });
        // What says that nothing may be created there.
        if (![Code.PermissionDenied, Code.NodeFound, Code.ParentNotExist, Code.OwnerOnly].includes(code ?? 0)) {
          return undefined;
        }
        const dst = await dispatch(askSaveAs(name));
        return await dispatch(saveCopy(dst.uri, dst.name, data, new Set()));
      }
    }
    enqueueSnackbar({
      message: i18next.t("application:modals.nameTaken"),
      variant: "warning",
      action: DefaultCloseAction,
    });
    return undefined;
  };
}

// idOf is the id of the file a save of file goes into, unknown for a shortcut.
const idOf = (file: FileResponse) => (getFileLinkedUri(file) == file.path ? file.id : undefined);

export function saveFile(
  uri: string,
  data: any,
  version?: string,
  saveAsNew?: boolean,
  ignoreSnackbar?: boolean,
  // Fylvo: saved under a name the user chose (as saveAsNew, without asking for it here); in a
  // connected storage that name must be free.
  asNew?: boolean,
  // Fylvo: the file at uri that is saved. Another one there is not overwritten without asking.
  fileID?: string,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState): Promise<FileResponse | undefined> => {
    let savedFile: FileResponse | undefined;
    if (saveAsNew) {
      try {
        const fileName = new CrUri(uri).elements().pop();
        if (fileName) {
          const saveAsDst = await dispatch(askSaveAs(fileName));
          const dst = new CrUri(saveAsDst.uri).join(saveAsDst.name);
          uri = dst.toString();
        }
      } catch (e) {
        return;
      }
    }
    // Fylvo: under a chosen name in a connected storage the file goes through an upload
    // session, which only creates: a taken name is refused there, never replaced.
    if (inConnectedStorage(uri) && (saveAsNew || asNew)) {
      savedFile = await dispatch(connectedSaveNew(uri, data));
    } else {
      // Fylvo: a connected storage keeps no empty replacement of a file; say so instead of
      // sending it (the server would refuse it).
      const size = data instanceof Blob ? data.size : typeof data == "string" ? data.length : data?.byteLength;
      if (inConnectedStorage(uri) && size === 0) {
        enqueueSnackbar({
          message: i18next.t("application:connected.emptySave"),
          variant: "warning",
          action: DefaultCloseAction,
        });
        return;
      }
      try {
        savedFile = await dispatch(
          sendUpdateFile(
            {
              uri: uri,
              previous: version,
              file_id: saveAsNew || asNew ? undefined : fileID,
              // Fylvo: saving a file of a connected storage never brings back a deleted one
              // (also when "overwrite" sends no version).
              previous_required: inConnectedStorage(uri) ? true : undefined,
            },
            data,
          ),
        );
      } catch (e) {
        if (e instanceof AppError && e.code == Code.StaleVersion) {
          // Handle version conflict
          try {
            const opt = await dispatch(askStaleVersionAction());
            if (opt.overwrite) {
              return await dispatch(saveFile(uri, data));
            } else if (opt.saveCopy) {
              const name = new CrUri(uri).elements().pop() ?? "";
              const listed = getState().fileManager[FileManagerIndex.main].list?.files ?? [];
              savedFile = await dispatch(
                saveCopy(
                  new CrUri(uri).parent().toString(),
                  name,
                  data,
                  new Set([name, ...listed.map((f) => f.name)].map((n) => n.toLowerCase())),
                ),
              );
              uri = savedFile?.path ?? uri;
            }
          } catch (e) {
            // Cancel save action
            throw e;
          }
        }
        // Fylvo: the save may have happened at the provider; the list shows what is there.
        if (e instanceof AppError && e.code == ConnectedCode.OutcomeUnknown && inConnectedStorage(uri)) {
          dispatch(refreshFileList(FileManagerIndex.main));
        }
      }
    }

    if (!savedFile) {
      return;
    }

    if (!ignoreSnackbar) {
      enqueueSnackbar({
        message: i18next.t("fileManager.fileSaved"),
        variant: "success",
        action: DefaultCloseAction,
      });
    }

    dispatch(
      fileUpdated({
        index: FileManagerIndex.main,
        value: [
          {
            oldPath: uri,
            file: savedFile,
          },
        ],
      }),
    );

    return savedFile;
  };
}

export function savePhotopea(data: ArrayBuffer, file: FileResponse, version?: string, saveAsNew?: boolean): AppThunk {
  return async (dispatch, getState) => {
    if (!version) {
      version = file.primary_entity;
    }
    const savedFile = await dispatch(saveFile(getFileLinkedUri(file), data, version, saveAsNew, false, false, idOf(file)));

    if (savedFile) {
      const {
        globalState: { photopeaViewer },
      } = getState();
      // Fylvo: only while the same opening of the editor still holds the file this save
      // started from (a late answer does not change a file opened since).
      if (photopeaViewer && photopeaViewer.file === file) {
        dispatch(
          setPhotopeaViewer({
            ...photopeaViewer,
            file: savedFile,
            version: savedFile.primary_entity,
          }),
        );
      }
    }
  };
}

export function saveCode(
  data: string,
  file: FileResponse,
  version?: string,
  saveAsNew?: boolean,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState) => {
    const isLinkedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    if (!version && !isLinkedFile) {
      version = file.primary_entity;
    }
    const savedFile = await dispatch(saveFile(getFileLinkedUri(file), data, version, saveAsNew, false, false, idOf(file)));

    if (savedFile) {
      const {
        globalState: { codeViewer },
      } = getState();
      // Fylvo: only while the editor still holds the file this save started from.
      if (codeViewer && codeViewer.file === file) {
        dispatch(
          setCodeViewer({
            ...codeViewer,
            file: savedFile,
            version: savedFile.primary_entity,
          }),
        );
      }
    }
    return savedFile;
  };
}

export function saveDrawIO(
  data: string,
  file: FileResponse,
  saveAsNew?: boolean,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState): Promise<FileResponse | undefined> => {
    // Fylvo: the file the editor holds now: its messages may still name the file as it was
    // opened, before saves and saves under a new name. In a connected storage only over the
    // version saved last.
    const target = getState().globalState.drawIOViewer?.file ?? file;
    const version = inConnectedStorage(target.path) ? target.primary_entity : undefined;
    const savedFile = await dispatch(saveFile(getFileLinkedUri(target), data, version, saveAsNew, true, false, idOf(target)));

    if (savedFile) {
      const {
        globalState: { drawIOViewer },
      } = getState();
      // Fylvo: only while the editor still holds the file this save started from.
      if (drawIOViewer && drawIOViewer.file.path == target.path) {
        dispatch(
          setDrawIOViewer({
            ...drawIOViewer,
            file: savedFile,
          }),
        );
      }
    }

    return savedFile;
  };
}

export function saveExcalidraw(
  data: string,
  file: FileResponse,
  version?: string,
  saveAsNew?: boolean,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState) => {
    const isLinkedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    if (!version && !isLinkedFile) {
      version = file.primary_entity;
    }
    const savedFile = await dispatch(saveFile(getFileLinkedUri(file), data, version, saveAsNew, false, false, idOf(file)));

    if (savedFile) {
      const {
        globalState: { excalidrawViewer },
      } = getState();
      // Fylvo: only while the editor still holds the file this save started from.
      if (excalidrawViewer && excalidrawViewer.file === file) {
        dispatch(
          setExcalidrawViewer({
            ...excalidrawViewer,
            file: savedFile,
            version: savedFile.primary_entity,
          }),
        );
      }
    }
    return savedFile;
  };
}

export function saveMarkdown(
  data: string,
  file: FileResponse,
  version?: string,
  saveAsNew?: boolean,
): AppThunk<Promise<FileResponse | undefined>> {
  return async (dispatch, getState) => {
    const isLinkedFile = file.metadata?.[Metadata.share_redirect] ?? false;
    if (!version && !isLinkedFile) {
      version = file.primary_entity;
    }
    const savedFile = await dispatch(saveFile(getFileLinkedUri(file), data, version, saveAsNew, false, false, idOf(file)));

    if (savedFile) {
      const {
        globalState: { markdownViewer },
      } = getState();
      // Fylvo: only while the editor still holds the file this save started from.
      if (markdownViewer && markdownViewer.file === file) {
        dispatch(
          setMarkdownViewer({
            ...markdownViewer,
            file: savedFile,
            version: savedFile.primary_entity,
          }),
        );
      }
    }
    return savedFile;
  };
}

// Fylvo: the videos of the shown folder and the place of the open one among them (-1: not there).
export function siblingVideos(): AppThunk<{ videos: FileResponse[]; current: number }> {
  return (_dispatch, getState) => {
    const {
      globalState: { videoViewer },
      fileManager,
    } = getState();
    if (!videoViewer?.file || videoViewer.version) {
      return { videos: [], current: -1 };
    }
    const exts = ViewersByID[builtInViewers.video]?.exts ?? [];
    const videos = (fileManager[FileManagerIndex.main].list?.files ?? []).filter(
      (f) => f.type == FileType.file && exts.includes(fileExtension(f.name) ?? ""),
    );
    // A shortcut to a shared file is open as the file it leads to.
    const current = videos.findIndex(
      (f) => f.path == videoViewer.file.path || getFileLinkedUri(f) == videoViewer.file.path,
    );
    return { videos, current };
  };
}

// Fylvo: at the end of what is loaded, the next pages are loaded until a video is there. Numbered pages are
// shown one after the other, and the one before again when there is none.
export function openSiblingVideo(direction: 1 | -1): AppThunk<Promise<boolean>> {
  return async (dispatch, getState) => {
    const sibling = () => {
      const { videos, current } = dispatch(siblingVideos());
      return current < 0 ? undefined : videos[current + direction];
    };
    if (dispatch(siblingVideos()).current < 0) {
      return false;
    }
    let video = sibling();
    const open = getState().globalState.videoViewer?.file.path;
    const fm = () => getState().fileManager[FileManagerIndex.main];
    const token = () => fm().list?.pagination.next_token;
    while (!video && direction == 1 && token()) {
      const before = token();
      await dispatch(navigateReconcile(FileManagerIndex.main, { next_page: true }));
      if (token() == before) {
        break;
      }
      video = sibling();
    }
    const { usePagination, currentPage, totalPages } = getPaginationState(fm().list?.pagination);
    const { path } = fm();
    const shown = currentPage - 1;
    const showPage = async (page: number) => {
      dispatch(setPage({ index: FileManagerIndex.main, value: page }));
      const before = fm().list?.files;
      await dispatch(navigateReconcile(FileManagerIndex.main));
      return fm().path == path && !fm().showError && fm().list?.files !== before;
    };
    let page = shown;
    while (!video && usePagination && page + direction >= 0 && page + direction < totalPages) {
      page += direction;
      if (!(await showPage(page))) {
        return false;
      }
      const { videos } = dispatch(siblingVideos());
      video = direction == 1 ? videos[0] : videos[videos.length - 1];
    }
    // Closed or another one meanwhile.
    const viewer = getState().globalState.videoViewer;
    if (!video || !viewer?.open || viewer.file.path != open) {
      if (page != shown && fm().path == path) {
        await showPage(shown);
      }
      return false;
    }
    await dispatch(openViewer(video, ViewersByID[builtInViewers.video], video.size, undefined, true));
    return true;
  };
}

const subtitleSuffix = ["ass", "srt", "vrr"];
export function findSubtitleOptions(): AppThunk<FileResponse[]> {
  return (_dispatch, getState): FileResponse[] => {
    const {
      globalState: { videoViewer },
      fileManager,
    } = getState();
    if (!videoViewer || !videoViewer.file) {
      return [];
    }

    const fm = fileManager[FileManagerIndex.main];

    const fileNameMatch = fileNameNoExt(videoViewer.file.name) + ".";
    const options = fm.list?.files
      .filter((f) => {
        return subtitleSuffix.indexOf(fileExtension(f.name) ?? "") !== -1;
      })
      .sort((a, b) => {
        return a.name.startsWith(fileNameMatch) && !b.name.startsWith(fileNameMatch) ? -1 : 0;
      });

    return options ?? [];
  };
}

const BROKEN_IMG_URI =
  "data:image/svg+xml;charset=utf-8," +
  encodeURIComponent(/* xml */ `
    <svg id="imgLoadError" xmlns="http://www.w3.org/2000/svg" width="100" height="100">
      <rect x="0" y="0" width="100" height="100" fill="none" stroke="red" stroke-width="4" stroke-dasharray="4" />
      <text x="50" y="55" text-anchor="middle" font-size="20" fill="red">⚠️</text>
    </svg>
`);

// Fylvo: the folder a file lies in, also when a shortcut or a list of another folder led to it.
const folderOf = (file: FileResponse) => new CrUri(getFileLinkedUri(file)).parent().toString();

export function markdownImagePreviewHandler(imageSource: string, mdFile?: FileResponse): AppThunk<Promise<string>> {
  return async (dispatch, _getState) => {
    // For URl, return the image source
    if (imageSource.startsWith("http://") || imageSource.startsWith("https://")) {
      return imageSource;
    }

    let uri: CrUri;
    if (imageSource.startsWith(CrUriPrefix)) {
      uri = new CrUri(imageSource);
    } else if (mdFile) {
      uri = new CrUri(folderOf(mdFile)).join_raw(imageSource);
    } else {
      return imageSource;
    }

    try {
      const file = await dispatch(getFileInfo({ uri: uri.toString() }, true));
      const fileUrl = await dispatch(getFileEntityUrl({ uris: [getFileLinkedUri(file)] }));
      return fileUrl.urls[0].url;
    } catch (e) {
      return BROKEN_IMG_URI;
    }
  };
}

export function markdownImageAutocompleteSuggestions(mdFile: FileResponse): AppThunk<string[] | null> {
  return (_dispatch, getState) => {
    const files = getState().fileManager[FileManagerIndex.main]?.list?.files;
    if (!files) {
      return null;
    }

    const suggestions = files.filter((f) => {
      const ext = fileExtension(f.name);
      return ViewersByID[builtInViewers.image]?.exts.indexOf(ext ?? "") !== -1 && folderOf(f) == folderOf(mdFile);
    });

    return suggestions.map((f) => f.name);
  };
}

// Fylvo: next to the Markdown file, which need not lie in the open folder.
export function uploadMarkdownImage(file: File, mdFile?: FileResponse): AppThunk<Promise<string>> {
  return async (dispatch) => {
    const target = mdFile && (await dispatch(uploadTargetAt(folderOf(mdFile))));
    if (!target) {
      throw "cancel";
    }
    const task = await dispatch(uploadRawFile(file, target));
    return task.name;
  };
}
