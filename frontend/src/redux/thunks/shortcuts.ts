import i18next from "i18next";
import { enqueueSnackbar } from "notistack";
import { getFileInfo, getFileList } from "../../api/api.ts";
import { FileResponse, ListResponse, Metadata } from "../../api/explorer.ts";
import { DefaultCloseAction } from "../../component/Common/Snackbar/snackbar.tsx";
import { getActionOpt } from "../../component/FileManager/ContextMenu/useActionDisplayOpt.ts";
import { FileManagerIndex } from "../../component/FileManager/FileManager.tsx";
import { inlineRenameDrawn } from "../../component/FileManager/Explorer/useInlineRename.ts";
import { getPaginationState } from "../../component/FileManager/Pagination/PaginationFooter.tsx";
import CrUri, { CrUriPrefix, Filesystem } from "../../util/uri.ts";
import { getAllFileEntries } from "../../component/Uploader/core/utils";
import SessionManager from "../../session";
import { writeClipboard } from "../../util";
import { ContextMenuTypes, Layouts, SingleManager } from "../fileManagerSlice.ts";
import { setFileClipboard, setUploadRawFiles } from "../globalStateSlice.ts";
import { Viewers } from "../siteConfigSlice.ts";
import { AppThunk } from "../store.ts";
import {
  deleteFile,
  fileDoubleClicked,
  isMacbook,
  moveFiles,
  renameFile,
  restoreFile,
  submitRenameFile,
} from "./file.ts";
import { navigateToPath, refreshFileList, uploadTarget } from "./filemanager.ts";
import { forgetUndo, takeUndo, UndoEntry, withoutRecording } from "./undo.ts";

// Fylvo: the keyboard shortcuts of the file manager (see useFileShortcuts). They use the same
// actions and the same rules as the menus: what the menu does not offer, a key does not do either.

// A function: read at module load, isMacbook may not be set yet (the modules import each other).
export const modKey = () => (isMacbook ? "⌘" : "Ctrl");

function hint(key: string, variant: "warning" | "info" = "warning") {
  enqueueSnackbar({
    message: i18next.t(`application:shortcuts.${key}`, { key: modKey() }),
    variant,
    action: DefaultCloseAction,
  });
}

const selectedFiles = (state: { fileManager: { selected: { [key: string]: FileResponse } }[] }, index: number) =>
  Object.values(state.fileManager[index].selected);

// Ctrl+C and Ctrl+X: remember the selection for Ctrl+V.
export function clipSelection(index: number, cut: boolean): AppThunk {
  return async (dispatch, getState) => {
    const files = selectedFiles(getState(), index);
    if (files.length == 0) {
      return;
    }
    const opt = getActionOpt(files, Viewers);
    if (!(cut ? opt.showMove : opt.showCopy)) {
      hint(cut ? "cannotCut" : "cannotCopy");
      return;
    }
    dispatch(setFileClipboard({ files, cut, account: SessionManager.accountId() }));
    // The names go to the clipboard of the system, so a screenshot or file copied there before does
    // not win over these files (see pasteFiles).
    writeClipboard(files.map((f) => f.name).join("\n"));
    hint(cut ? "cut" : "copied", "info");
  };
}

const openFolderTakes = (fm: SingleManager, index: number, what: "showCreateFolder" | "showUpload") =>
  !!fm.pure_path &&
  !!fm.path &&
  !new CrUri(fm.path).is_search() &&
  !!getActionOpt([], undefined, ContextMenuTypes.empty, fm.list?.parent, index)[what];

// Ctrl+V with a screenshot or files of the system in the clipboard: upload them into the open folder.
// They were copied after the remembered files (see clipSelection), which are forgotten.
export function pasteFiles(index: number, data: DataTransfer): AppThunk {
  return async (dispatch, getState) => {
    // Read at once: the data is only there during the event.
    const reading = getAllFileEntries(data.items);
    dispatch(setFileClipboard(undefined));
    if (!openFolderTakes(getState().fileManager[index], index, "showUpload")) {
      hint("cannotPaste");
      return;
    }
    // Into this folder, also when another one is open once they are read.
    const target = uploadTarget(getState().fileManager[index]);
    dispatch(setUploadRawFiles({ files: await reading, promiseId: [], target }));
  };
}

// Ctrl+V: copy or move the remembered files into the open folder, with the actions of
// "Copy to" and "Move to".
export function pasteClipboard(index: number): AppThunk {
  return async (dispatch, getState) => {
    const clipboard = getState().globalState.fileClipboard;
    if (!clipboard || clipboard.account !== SessionManager.accountId()) {
      return;
    }
    const fm = getState().fileManager[index];
    const dst = fm.pure_path;
    if (!dst || !openFolderTakes(fm, index, "showCreateFolder")) {
      hint("cannotPaste");
      return;
    }
    if (!clipboard.cut) {
      // A copy refreshes the open folder itself.
      dispatch(moveFiles(index, clipboard.files, dst, true));
      return;
    }
    dispatch(setFileClipboard(undefined));
    if (!(await dispatch(moveFiles(index, clipboard.files, dst, false)))) {
      // Nothing was moved: they can be pasted again.
      if (clipboard.account === SessionManager.accountId() && !getState().globalState.fileClipboard) {
        dispatch(setFileClipboard(clipboard));
      }
      return;
    }
    // A move only takes the files out of the folder they came from; here they come in.
    dispatch(refreshFileList(index));
  };
}

// Esc: forget files taken with Ctrl+X (files taken with Ctrl+C stay, they show nothing).
export function cancelCut(): AppThunk {
  return async (dispatch, getState) => {
    if (getState().globalState.fileClipboard?.cut) {
      dispatch(setFileClipboard(undefined));
    }
  };
}

// Delete (or Cmd+Backspace on a Mac): to the trash. With Shift: permanently, with its question.
export function deleteSelected(index: number, permanent?: boolean): AppThunk {
  return async (dispatch, getState) => {
    const files = selectedFiles(getState(), index);
    if (files.length == 0) {
      return;
    }
    if (!getActionOpt(files, Viewers).showDelete) {
      hint("cannotDelete");
      return;
    }
    dispatch(deleteFile(index, files, permanent));
  };
}

// Enter: open the one selected file or folder, as a double click does.
export function openSelected(index: number): AppThunk {
  return async (dispatch, getState) => {
    const files = selectedFiles(getState(), index);
    if (files.length == 1) {
      dispatch(fileDoubleClicked(index, files[0]));
    }
  };
}

// F2: rename the one selected file. inline: the focused row renames itself (useInlineRename), so
// here only a hint when it cannot. Otherwise (gallery view, or the focus is not in the file view)
// the rename dialog opens.
export function renameSelected(index: number, inline: boolean): AppThunk {
  return async (dispatch, getState) => {
    const files = selectedFiles(getState(), index);
    if (files.length == 0) {
      return;
    }
    if (files.length > 1 || !getActionOpt(files, Viewers).showRename) {
      hint("cannotRename");
      return;
    }
    // Fylvo: a drawn card renames itself (useInlineRename); the grid and the list draw only the
    // rows near the visible part.
    if (
      !inline ||
      !inlineRenameDrawn(index, files[0].path) ||
      getState().fileManager[index].layout == Layouts.gallery
    ) {
      dispatch(renameFile(index, files[0]));
    }
  };
}

// Backspace or Alt+Up: one folder up.
export function goUp(index: number): AppThunk {
  return async (dispatch, getState) => {
    const path = getState().fileManager[index].path;
    if (!path) {
      return;
    }
    const uri = new CrUri(path);
    if (uri.is_search() || uri.elements().length == 0) {
      return;
    }
    dispatch(navigateToPath(index, uri.parent().toString()));
  };
}

// Ctrl+Z: undo the last own rename, move or delete to the trash. When in doubt it does nothing:
// each file must still be the same one (same id) where the action left it.
export function undoLast(index: number): AppThunk {
  return async (dispatch) => {
    const entry = takeUndo();
    if (!entry) {
      hint("nothingToUndo", "info");
      return;
    }
    if (entry.kind == "none") {
      hint("cannotUndo", "info");
      return;
    }
    await dispatch(undoEntry(index, entry));
  };
}

// The "Undo" button of a message.
export function undoFromMessage(entry: UndoEntry): AppThunk {
  return async (dispatch) => {
    forgetUndo(entry);
    await dispatch(undoEntry(FileManagerIndex.main, entry));
  };
}

function undoEntry(index: number, entry: UndoEntry): AppThunk<Promise<void>> {
  return async (dispatch) => {
    const files = entry.kind == "rename" ? [entry.file] : entry.kind == "move" ? entry.files.map((f) => f.file) : [];
    for (const file of files) {
      if (!(await dispatch(stillThere(file)))) {
        hint("changedSince");
        return;
      }
    }
    await withoutRecording(async () => {
      switch (entry.kind) {
        case "rename":
          await dispatch(submitRenameFile(index, entry.file, entry.oldName));
          break;
        case "move": {
          const from = [...new Set(entry.files.map((f) => f.from))];
          for (const folder of from) {
            const back = entry.files.filter((f) => f.from == folder).map((f) => f.file);
            await dispatch(moveFiles(index, back, folder, false));
          }
          // The open folder may be the one they come back to.
          dispatch(refreshFileList(index));
          break;
        }
        case "trash":
          await dispatch(restoreFromTrash(index, entry.files));
          break;
      }
    });
  };
}

// Whether the file at file.path is still the one with file.id.
function stillThere(file: FileResponse): AppThunk<Promise<boolean>> {
  return async (dispatch) => {
    try {
      const now = await dispatch(getFileInfo({ uri: file.path }, true));
      return now.id == file.id;
    } catch (e) {
      return false;
    }
  };
}

// The same place, also when one address names the owner and the other does not.
const samePlace = (a: string, b: string) => {
  const x = new CrUri(a);
  const y = new CrUri(b);
  return x.fs() == y.fs() && x.elements().join("/") == y.elements().join("/");
};

// A file keeps its id in the trash. Each deleted file must be found there by its id and the place
// it came from, or nothing is restored.
function restoreFromTrash(index: number, files: FileResponse[]): AppThunk<Promise<void>> {
  return async (dispatch) => {
    const trashed: { [id: string]: FileResponse } = {};
    const inTrash = (f: FileResponse) => {
      const from = trashed[f.id]?.metadata?.[Metadata.restore_uri];
      return from && samePlace(from, f.path) ? trashed[f.id] : undefined;
    };
    try {
      // Page by page: more files than one page holds can go to the trash at once.
      for (let page = 0, next: string | undefined = undefined; ; page++) {
        const res: ListResponse = await dispatch(
          getFileList({
            uri: CrUriPrefix + Filesystem.trash,
            page,
            next_page_token: next,
            page_size: 1000,
            order_by: "updated_at",
            order_direction: "desc",
          }),
        );
        res.files.forEach((f) => (trashed[f.id] = f));
        next = res.pagination.next_token;
        if (!getPaginationState(res.pagination).moreItems || files.every(inTrash)) {
          break;
        }
      }
    } catch (e) {
      hint("notInTrash");
      return;
    }
    const found = files.map(inTrash);
    if (found.some((f) => !f)) {
      hint("notInTrash");
      return;
    }
    await dispatch(restoreFile(index, found as FileResponse[]));
    dispatch(refreshFileList(index));
  };
}
