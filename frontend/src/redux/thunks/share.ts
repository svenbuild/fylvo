import i18next from "i18next";
import { closeSnackbar, enqueueSnackbar, SnackbarKey } from "notistack";
import { getFileInfo, getFileList, getShareInfo, sendCreateShare, sendUpdateShare } from "../../api/api.ts";
import { FileResponse, FileType, Metadata, Share, ShareCreateService } from "../../api/explorer.ts";
import { sendLeaveShare } from "../../api/fylvo.ts";
import { DefaultCloseAction, OpenReadMeAction, RunAction } from "../../component/Common/Snackbar/snackbar.tsx";
import { ShareSetting } from "../../component/FileManager/Dialogs/Share/ShareSetting.tsx";
import { getPaginationState } from "../../component/FileManager/Pagination/PaginationFooter.tsx";
import { copyToClipboard, sizeToString, writeClipboardLater } from "../../util";
import CrUri, { Filesystem } from "../../util/uri.ts";
import { closeContextMenu, fileUpdated, removeTreeCache } from "../fileManagerSlice.ts";
import {
  addShareInfo,
  closeShareReadme,
  setManageShareDialog,
  setShareLinkDialog,
  setShareReadmeOpen,
} from "../globalStateSlice.ts";
import { AppThunk } from "../store.ts";
import { confirmOperation } from "./dialog.ts";
import { longRunningTaskWithSnackbar } from "./file.ts";
import { refreshFileList } from "./filemanager.ts";

// Fylvo: only a whole number above zero is a value; anything else means "no limit".
const positive = (value: number) => (Number.isInteger(value) && value > 0 ? value : undefined);

export function createOrUpdateShareLink(
  index: number,
  file: FileResponse,
  setting: ShareSetting,
  existed?: string,
): AppThunk<Promise<string>> {
  return async (dispatch, getState) => {
    const req: ShareCreateService = {
      uri: file.path,
      share_view: setting.share_view,
      show_readme: setting.show_readme,
      expire: setting.expires ? positive(setting.expires_val) : undefined,
      // Fylvo: a member share has no password and no download limit.
      ...(setting.member_only
        ? { member_only: true, members: setting.members ?? [] }
        : {
            is_private: setting.is_private,
            password: setting.is_private ? setting.password : undefined,
            downloads: setting.downloads ? positive(setting.downloads_val) : undefined,
          }),
      // Fylvo: uploads exist only for links of folders. allow_upload is always sent so an edit can turn it off.
      ...(!setting.member_only &&
        file.type == FileType.folder && {
          allow_upload: !!setting.allow_upload,
          ...(setting.allow_upload && {
            hide_content: !!setting.hide_content,
            upload_limit: setting.upload_limit ? positive(setting.upload_limit_val) : undefined,
          }),
        }),
    };

    const res = await dispatch(existed ? sendUpdateShare(req, existed) : sendCreateShare(req));
    dispatch(
      fileUpdated({
        index,
        value: [
          {
            file: { ...file, shared: true },
            oldPath: file.path,
          },
        ],
      }),
    );

    if (existed) {
      const {
        globalState: { manageShareDialogOpen, manageShareDialogFile },
      } = getState();
      if (manageShareDialogOpen && manageShareDialogFile?.path === file.path) {
        dispatch(
          setManageShareDialog({
            open: true,
            file: {
              ...manageShareDialogFile,
              extended_info: undefined,
            },
          }),
        );
      }
    }

    return res;
  };
}

// Fylvo: the links and people shares of a file or folder of one's own.
export function loadShares(file: FileResponse): AppThunk<Promise<Share[]>> {
  return async (dispatch) =>
    (await dispatch(getFileInfo({ uri: file.path, extended: true }))).extended_info?.shares ?? [];
}

const requestFilesLimit = 20 * 1024 * 1024 * 1024;

// Fylvo: a link others upload into this folder with, without seeing what is in it. One of this kind that is
// there already is used again, as long as there is room left.
export function requestFiles(index: number, folder: FileResponse): AppThunk<Promise<void>> {
  return async (dispatch) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    let room = requestFilesLimit;
    const getLink = async () => {
      const shares = folder.shared ? await dispatch(loadShares(folder)) : [];
      const existing = shares.find(
        (s) =>
          s.allow_upload &&
          s.hide_content &&
          !s.expired &&
          !s.is_private &&
          s.upload_limit == requestFilesLimit &&
          (s.uploaded ?? 0) < requestFilesLimit,
      );
      room -= existing?.uploaded ?? 0;
      return (
        existing?.url ??
        (await dispatch(
          createOrUpdateShareLink(index, folder, {
            allow_upload: true,
            hide_content: true,
            upload_limit: true,
            upload_limit_val: requestFilesLimit,
            expires_val: 0,
            downloads_val: 0,
          }),
        ))
      );
    };
    const link = getLink();
    try {
      const copied = await writeClipboardLater(link);
      const url = await link;
      enqueueSnackbar({
        message: i18next.t(`application:modals.${copied ? "requestFilesCopied" : "requestFilesCreated"}`, {
          size: sizeToString(room),
        }),
        variant: "success",
        autoHideDuration: copied ? 8000 : null,
        action: copied
          ? DefaultCloseAction
          : RunAction(i18next.t("common:copyToClipboard"), () => copyToClipboard(url)),
      });
    } catch (e) {
      // Told by the request.
    }
  };
}

// Fylvo: a folder somebody shared with this account, in "Shared with me" (not a shortcut saved there).
export const memberShareId = (file: FileResponse): string | undefined => {
  const redirect = file.metadata?.[Metadata.share_redirect];
  if (file.type != FileType.folder || file.owned || !redirect) {
    return undefined;
  }
  try {
    return new CrUri(file.path).fs() == Filesystem.shared_with_me ? new CrUri(redirect).id() : undefined;
  } catch (e) {
    return undefined;
  }
};

export function leaveSharedFolder(index: number, folder: FileResponse): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    const id = memberShareId(folder);
    if (!id) {
      return;
    }
    try {
      await dispatch(confirmOperation(i18next.t("application:modals.leaveShareConfirm", { name: folder.name })));
      await dispatch(sendLeaveShare(id));
    } catch (e) {
      // Not confirmed, or told by the request.
      return;
    }
    enqueueSnackbar({
      message: i18next.t("application:modals.shareLeft", { name: folder.name }),
      variant: "success",
      action: DefaultCloseAction,
    });
    dispatch(removeTreeCache({ index, value: [folder.path] }));
    if (getState().fileManager[index].current_fs == Filesystem.shared_with_me) {
      dispatch(refreshFileList(index));
    }
  };
}

interface shareInfoQueueItem {
  resolve: (value: Share | PromiseLike<Share>) => void;
  reject: (reason?: any) => void;
}

const shareInfoLoadQueue: {
  [key: string]: shareInfoQueueItem[];
} = {};

export function queueLoadShareInfo(uri: CrUri, countViews: boolean = false): AppThunk<Promise<Share>> {
  return async (dispatch, getState) => {
    const id = `${uri.id()}/${uri.password()}/${countViews}`;
    const cached = getState().globalState.shareInfo[id];
    if (cached) {
      return cached;
    }
    if (!shareInfoLoadQueue[id]) {
      shareInfoLoadQueue[id] = [];
    }

    const p = new Promise<Share>((resolve, reject) => {
      shareInfoLoadQueue[id].push({ resolve, reject });
    });

    if (shareInfoLoadQueue[id].length === 1) {
      dispatch(getShareInfo(uri.id(), uri.password(), countViews))
        .then((res) => {
          shareInfoLoadQueue[id].forEach((item) => {
            item.resolve(res);
          });
          dispatch(addShareInfo({ id, info: res }));
        })
        .catch((e) => {
          shareInfoLoadQueue[id].forEach((item) => {
            item.reject(e);
          });
        })
        .finally(() => {
          delete shareInfoLoadQueue[id];
        });
    }

    return p;
  };
}

export function openShareEditByID(shareId: string, password?: string, singleFile?: boolean): AppThunk {
  return async (dispatch) => {
    try {
      const { share, file } = await longRunningTaskWithSnackbar(
        dispatch(getFileAndShareById(shareId, password, singleFile)),
        "application:uploader.processing",
      );
      dispatch(
        setShareLinkDialog({
          open: true,
          file: file,
          share: share,
        }),
      );
    } catch (e) {
      console.log(e);
      return;
    }
  };
}

// Priority from high to low
const supportedReadMeFiles = ["README.md", "README.txt"];

export function detectReadMe(index: number, isTablet: boolean): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    const { files: list, pagination } = getState().fileManager[index]?.list ?? {};
    if (list) {
      // Find readme file from highest to lowest priority
      for (const readmeFile of supportedReadMeFiles) {
        const found = list.find((file) => file.name === readmeFile);
        if (found) {
          dispatch(tryOpenReadMe(found, isTablet));
          return;
        }
      }
    }

    // Not found in current file list, try to get file directly
    const path = getState().fileManager[index]?.pure_path;
    const hasMorePages = getPaginationState(pagination).moreItems;
    if (path && hasMorePages) {
      const uri = new CrUri(path);
      for (const readmeFile of supportedReadMeFiles) {
        try {
          const file = await dispatch(getFileInfo({ uri: uri.join(readmeFile).toString() }, true));
          if (file) {
            dispatch(tryOpenReadMe(file, isTablet));
            return;
          }
        } catch (e) {}
      }
    }
    dispatch(closeShareReadme());
  };
}

let snackbarId: SnackbarKey | undefined = undefined;

function tryOpenReadMe(file: FileResponse, askForConfirmation?: boolean): AppThunk<Promise<void>> {
  return async (dispatch) => {
    if (askForConfirmation) {
      dispatch(setShareReadmeOpen({ open: false, target: file }));
      if (snackbarId) {
        closeSnackbar(snackbarId);
      }
      snackbarId = enqueueSnackbar({
        message: "README.md",
        variant: "file",
        file,
        action: OpenReadMeAction(file),
      });
    } else {
      dispatch(setShareReadmeOpen({ open: true, target: file }));
    }
  };
}

function getFileAndShareById(
  shareId: string,
  password?: string,
  singleFile?: boolean,
): AppThunk<
  Promise<{
    share: Share;
    file: FileResponse;
  }>
> {
  return async (dispatch) => {
    let share: Share | undefined;
    try {
      share = await dispatch(getShareInfo(shareId, password, false, true));
    } catch (e) {
      enqueueSnackbar({
        message: i18next.t("application:share.shareNotExist"),
        variant: "error",
        action: DefaultCloseAction,
      });
      throw e;
    }

    let file: FileResponse | undefined = undefined;
    if (singleFile) {
      const root = new CrUri(share.source_uri ?? "");
      file = await dispatch(getFileInfo({ uri: root.join(share.name ?? "").toString() }));
    } else {
      file = await dispatch(getFileInfo({ uri: share.source_uri ?? "" }));
    }
    return { share, file };
  };
}
