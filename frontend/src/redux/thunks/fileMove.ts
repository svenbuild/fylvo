import i18next from "i18next";
import { enqueueSnackbar } from "notistack";
import { sendDeleteFiles, sendEmptyTrash, sendConnectedCopy, sendMoveFile, sendRestoreFile } from "../../api/api.ts";
import { ConflictChoice, FileResponse, Metadata, MoveConflict, MoveFileService } from "../../api/explorer.ts";
import { AppError, Code } from "../../api/request.ts";
import {
  DefaultCloseAction,
  UndoAction,
  ViewDstAction,
  ViewTaskAction,
} from "../../component/Common/Snackbar/snackbar.tsx";
import { DeleteOption } from "../../component/FileManager/Dialogs/DeleteConfirmation.tsx";
import { PathSelectionVariantOptions } from "../../component/FileManager/Dialogs/PathSelection.tsx";
import { DragItem, DropEffect, DropResult } from "../../component/FileManager/Dnd/DndWrappedFile.tsx";
import { FileManagerIndex } from "../../component/FileManager/FileManager.tsx";
import SessionManager from "../../session";
import { addRecentTarget } from "../../session/utils.ts";
import { getFileLinkedUri } from "../../util";
import { canCopyMoveTo } from "../../util/permission.ts";
import { rememberUndo, UndoEntry } from "./undo.ts";
import CrUri, { Filesystem } from "../../util/uri.ts";
import {
  closeContextMenu,
  removeTreeCache,
  setFileDeleteModal,
  setFileDeleteModalLoading,
  setFileList,
  setSelected,
  SingleManager,
} from "../fileManagerSlice.ts";
import { AppThunk } from "../store.ts";
import { askConflict, confirmOperation, deleteConfirmation, selectPath } from "./dialog.ts";
import { navigateToPath, refreshFileList, updateUserCapacity } from "./filemanager.ts";
import { connectedBatchSize, inConnectedStorage, inGroups, rowIds } from "../../api/connected.ts";
import { longRunningTaskWithSnackbar } from "./longTask.ts";
import { showCurrent } from "./showCurrent.ts";

// Fylvo: own files that a delete only moves to the trash, so it can be taken back. Not for the files
// of another account (as an administrator), and not when the trash keeps nothing.
export const goesToOwnTrash = (files: FileResponse[]) => {
  const user = SessionManager.currentLoginOrNull()?.user;
  return (
    files.length > 0 &&
    !!user &&
    (user.group?.trash_retention ?? 0) > 0 &&
    files.every((f) => {
      const uri = new CrUri(f.path);
      return uri.fs() == Filesystem.my && (!uri.id() || uri.id() == user.id) && !f.metadata?.[Metadata.restore_uri];
    })
  );
};

// permanent: the question starts with "permanently" ticked (only where that can be chosen).
export function deleteFile(index: number, files: FileResponse[], permanent?: boolean): AppThunk<Promise<void>> {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));

    // Fylvo: no question for own files that only go to the trash; the message has an "Undo".
    const ownTrash = goesToOwnTrash(files);
    let opt: DeleteOption = {};
    if (!ownTrash || permanent) {
      // Ask for confirmation and advanced delete options
      try {
        opt = await dispatch(deleteConfirmation(index, files, permanent && ownTrash));
      } catch (e) {
        // operation canceled
        return;
      }
      dispatch(setFileDeleteModalLoading({ index, value: true }));
    }

    let deleted = files;
    // Fylvo: a connected storage takes at most 100 entries per request, each with its row id.
    const connected = files.some((f) => inConnectedStorage(f.path));
    const groups = connected ? inGroups(files, connectedBatchSize) : [files];
    let failed = false;
    let refusal: unknown;
    for (const [i, group] of groups.entries()) {
      try {
        const request = dispatch(
          sendDeleteFiles({
            uris: group.map((f) => f.path),
            unlink: opt.unlink,
            skip_soft_delete: opt.skip_soft_delete,
            ids: rowIds(group),
          }),
        );
        await (ownTrash && !permanent
          ? longRunningTaskWithSnackbar(request, "application:modals.processingDeletion")
          : request);
      } catch (e) {
        failed = true;
        refusal = e;
        const partialSuccess = e instanceof AppError && e.aggregatedError;
        if (!partialSuccess) {
          if (!connected) {
            dispatch(setFileDeleteModal({ index, value: [false, files, undefined, true] }));
            rememberUndo({ kind: "none" });
            dispatch(showCurrent(index, files, e));
            return;
          }
          // This group and the ones after it were not deleted.
          const notSent = groups.slice(i).flat();
          deleted = deleted.filter((f) => !notSent.includes(f));
          break;
        }

        // remove failed files from list
        if (e instanceof AppError) {
          const err = e.aggregatedError;
          deleted = deleted.filter((f) => !group.includes(f) || !err || !err[f.path]);
        }
      }
    }

    dispatch(setFileDeleteModal({ index, value: [false, files, undefined, true] }));

    // Fylvo: only own files that went to the trash can come back with Ctrl+Z.
    const toTrash =
      !opt.unlink &&
      !opt.skip_soft_delete &&
      deleted.every((f) => new CrUri(f.path).fs() == Filesystem.my && !f.metadata?.[Metadata.restore_uri]);
    const undo: UndoEntry = toTrash && deleted.length > 0 ? { kind: "trash", files: deleted } : { kind: "none" };
    rememberUndo(undo);
    if (ownTrash && undo.kind == "trash") {
      enqueueSnackbar({
        message: i18next.t("application:modals.movedToTrash", { num: deleted.length }),
        variant: "success",
        autoHideDuration: 10000,
        action: UndoAction(undo),
      });
    }

    await dispatch(processFileListDiff(FileManagerIndex.main, deleted));
    await dispatch(processFileListDiff(FileManagerIndex.selector, deleted, false));
    // Fylvo: after a refusal in a connected storage the list shows the state at the provider.
    if (connected && failed) {
      dispatch(refreshFileList(index));
    }
    dispatch(showCurrent(index, files, refusal));

    dispatch(updateUserCapacity(index));
  };
}

function processFileListDiff(index: number, deleted: FileResponse[], refreshIfNeeded: boolean = true): AppThunk {
  return async (dispatch, getState) => {
    const fm = getState().fileManager[index];
    let potentialParents: string[] = [];
    dispatch(removeTreeCache({ index, value: deleted.map((f) => f.path) }));
    if (!fm.path) {
      return;
    }
    let newNavigatePath = fm.path;

    // Find all parent paths of current
    const currentUri = new CrUri(fm.path);
    const elements = currentUri.elements();
    const base = currentUri.base();
    potentialParents.push(base);

    elements.forEach((_p, index) => {
      potentialParents.push(new CrUri(base).join(...elements.slice(0, index + 1)).toString());
    });

    deleted.forEach((f) => {
      // Filter out potential parents
      const index = potentialParents.findIndex((p) => f.path == p);
      if (index > 0) {
        potentialParents.splice(index);
      }
    });
    if (potentialParents.length > 0) {
      newNavigatePath = potentialParents[potentialParents.length - 1];
    }

    const newNavigateUri = new CrUri(newNavigatePath);
    // remove deleted files from selected (Fylvo: for both kinds of pagination, so "1 selected"
    // does not stay after the file is gone)
    const newSelected = { ...fm.selected };
    Object.keys(newSelected).forEach((p) => {
      if (deleted.find((f) => f.path === p)) {
        delete newSelected[p];
      }
    });
    dispatch(setSelected({ index, value: Object.values(newSelected) }));

    const isCursorPagination = fm.list?.pagination.is_cursor;
    if (isCursorPagination) {
      // For cursor pagination, Remove file from file list
      const newList = fm.list?.files.filter((f) => !deleted.find((d) => d.path === f.path));
      if (newList) {
        dispatch(setFileList({ index, value: newList }));
      }
    } else {
      // For offset pagination, refresh file list
      if (refreshIfNeeded && newNavigateUri.pure_uri().toString() == currentUri.pure_uri().toString()) {
        dispatch(refreshFileList(index));
      }
    }

    // Retreat to parent if current path is deleted
    if (
      refreshIfNeeded &&
      newNavigateUri.pure_uri().toString() != currentUri.pure_uri().toString() &&
      newNavigatePath
    ) {
      dispatch(navigateToPath(index, newNavigatePath));
    }
  };
}

export function processDnd(index: number, src: DragItem, dst: DropResult): AppThunk {
  return async (dispatch, getState) => {
    if (!dst.uri) return;

    const fm = getState().fileManager[index];
    const srcFiles = [
      src.target,
      ...(src.includeSelected ? Object.values(fm.selected).filter((f) => f.path != src.target.path) : []),
    ];

    const isCopy = dst.dropEffect == DropEffect.copy;
    return dispatch(moveFiles(index, srcFiles, dst.uri, isCopy));
  };
}

// ignore if exist src file that is equal to dst file, or the parent of dst file
// TODO: validate bypass by share
// Fylvo: files that are in the destination already are handled by moveFiles.
function checkMovePrecondition(srcFiles: FileResponse[], dst: string) {
  return srcFiles.some((src) => {
    if (src.path === dst || getFileLinkedUri(src) == dst) return true;
    if (dst.startsWith(src.path + "/")) {
      enqueueSnackbar({
        message: i18next.t("application:modals.cannotMoveCopyToChild"),
        variant: "warning",
        action: DefaultCloseAction,
      });
      return true;
    }
  });
}

const liesIn = (file: FileResponse, folder: string) => new CrUri(file.path).parent().toString() == folder;

// Fylvo: moves or copies in one request. When names are there already at the destination, nothing
// has happened yet: the user is asked once for all of them. Gives what was chosen and for how many
// files, or nothing when there was no question. Rejects with "cancel" when the question was closed.
// own: how many are copied into the folder they are in; those need no question, they get a number.
function sendMove(
  req: MoveFileService,
  own: number,
): AppThunk<Promise<{ choice: ConflictChoice; total: number } | undefined>> {
  return async (dispatch) => {
    const run = (r: MoveFileService) =>
      longRunningTaskWithSnackbar(
        dispatch(sendMoveFile(r)),
        r.copy ? "application:modals.processingCopying" : "application:modals.processingMoving",
      );
    let conflict: { choice: ConflictChoice; total: number } | undefined;
    const numbered: MoveFileService = { ...req, on_conflict: "keep_both" };
    for (let next = own == req.uris.length ? numbered : { ...req, report_conflicts: true }; ; ) {
      try {
        await run(next);
        return conflict;
      } catch (e) {
        if (!(e instanceof AppError && e.code == Code.NameTakenBatch)) {
          throw e;
        }
        const { names, total } = e.response.data as MoveConflict;
        if (total == own) {
          next = numbered;
          continue;
        }
        // Replaced is only what was asked about; a name taken since then is asked about again.
        const choice = await dispatch(askConflict(names, total, total <= names.length));
        conflict = { choice, total };
        next = { ...req, on_conflict: choice, replace_names: choice == "replace" ? names : undefined };
      }
    }
  };
}

// Fylvo: the row of a folder the file manager has listed (the open folder or one in its tree),
// for the id of a move's destination.
const listedFolder = (fm: SingleManager, path: string): FileResponse | undefined => {
  const parent = fm.list?.parent;
  if (parent && (parent.path == path || fm.pure_path == path)) {
    return parent;
  }
  return fm.tree[path]?.file;
};

// Fylvo: answers whether anything was sent.
export function moveFiles(
  index: number,
  src: FileResponse[],
  dst: string,
  isCopy: boolean,
): AppThunk<Promise<boolean>> {
  return async (dispatch, getState) => {
    const dstUri = new CrUri(dst);
    if (
      !src.find((f) => f.metadata && f.metadata[Metadata.restore_uri]) &&
      !src.some((f) => inConnectedStorage(f.path)) &&
      dstUri.fs() == Filesystem.trash &&
      dstUri.elements().length == 0
    ) {
      await dispatch(deleteFile(index, src));
      return true;
    }

    // Fylvo: a copy from or into a connected storage is a task on the server, which checks
    // where it goes (also into the folder it is in, where it makes "name (2)").
    if (isCopy && (inConnectedStorage(dst) || src.some((f) => inConnectedStorage(f.path)))) {
      if (!canCopyMoveTo(src, dst, isCopy)) {
        enqueueSnackbar({
          message: i18next.t("application:modals.cannotPerformAction"),
          variant: "warning",
          action: DefaultCloseAction,
        });
        return false;
      }
      // Fylvo: a copy cannot be undone with Ctrl+Z.
      rememberUndo({ kind: "none" });
      try {
        await dispatch(sendConnectedCopy({ src: src.map((f) => f.path), dst }));
        addRecentTarget(dst);
        enqueueSnackbar({
          message: i18next.t("application:modals.connectedCopyStarted"),
          variant: "success",
          action: ViewTaskAction(),
        });
      } catch (e) {
        // Shown by the request.
      }
      return true;
    }

    if (checkMovePrecondition(src, dst)) {
      return false;
    }

    if (!canCopyMoveTo(src, dst, isCopy)) {
      enqueueSnackbar({
        message: i18next.t("application:modals.cannotPerformAction"),
        variant: "warning",
        action: DefaultCloseAction,
      });
      return false;
    }

    const connected = inConnectedStorage(dst);
    // Fylvo: what is in the destination already stays there when moved, and gets another name when
    // copied ("Letter (2).docx").
    const there = src.filter((f) => liesIn(f, dst));
    if (!isCopy) {
      src = src.filter((f) => !there.includes(f));
      if (src.length == 0) {
        enqueueSnackbar({
          message: i18next.t("application:modals.alreadyThere"),
          variant: "info",
          preventDuplicate: true,
          action: DefaultCloseAction,
        });
        return false;
      }
    }

    let success = true;
    let refusal: unknown;
    let conflict: { choice: ConflictChoice; total: number } | undefined;
    // Fylvo: a connected storage takes at most 100 entries per request, each with its row id,
    // and the destination's id when the list knows it.
    const groups = connected ? inGroups(src, connectedBatchSize) : [src];
    const dstFile = connected ? listedFolder(getState().fileManager[index], dst) : undefined;
    const uris = (files: FileResponse[]) => files.map((f) => f.path);
    try {
      if (!connected) {
        // All in one request, so none of them replaces another one.
        conflict = await dispatch(
          sendMove({ uris: uris(src), dst, copy: isCopy, ids: rowIds(src) }, isCopy ? there.length : 0),
        );
      } else {
        await longRunningTaskWithSnackbar(
          (async () => {
            // A partial failure of one group (shown by the request) does not stop the next ones.
            let partial: unknown;
            for (const group of groups) {
              try {
                await dispatch(sendMoveFile({ uris: uris(group), dst, copy: isCopy, ids: rowIds(group, dstFile) }));
              } catch (e) {
                if (!(e instanceof AppError && e.aggregatedError)) {
                  throw e;
                }
                partial ??= e;
              }
            }
            if (partial) {
              throw partial;
            }
          })(),
          "application:modals.processingMoving",
        );
      }
    } catch (e) {
      // Fylvo: the question was closed: nothing has happened.
      if (e == "cancel") {
        return false;
      }
      success = false;
      refusal = e;
    }

    // Fylvo: a move of own or shared files can be undone with Ctrl+Z; a copy, a restore from the
    // trash, a failed move or one in a connected storage cannot, nor one where names were taken (the
    // files may have another name now, or replaced others).
    const undoable =
      success &&
      !conflict &&
      !isCopy &&
      !connected &&
      !src.some((f) => f.metadata?.[Metadata.restore_uri] || inConnectedStorage(f.path));
    rememberUndo(
      undoable
        ? {
            kind: "move",
            files: src.map((f) => ({
              file: { ...f, path: new CrUri(dst).join(f.name).toString() },
              from: new CrUri(f.path).parent().toString(),
            })),
          }
        : { kind: "none" },
    );

    const { path, pure_path } = getState().fileManager[index];
    if (isCopy) {
      if (dst == path || dst == pure_path) dispatch(refreshFileList(index));
    } else if (success && conflict?.choice == "skip") {
      // Some stayed where they were.
      dispatch(removeTreeCache({ index, value: uris(src) }));
      dispatch(refreshFileList(index));
    } else if (success) {
      dispatch(processFileListDiff(index, src));
    } else if (connected) {
      // Fylvo: part of a move may have happened; the list shows the state at the provider.
      dispatch(refreshFileList(index));
    }
    dispatch(showCurrent(index, src, refusal));

    if (success) {
      addRecentTarget(dst);
    }

    const done = src.length - (conflict?.choice == "skip" ? conflict.total : 0);
    if (success && done > 0) {
      enqueueSnackbar({
        message: i18next.t(isCopy ? "application:modals.copySuccess" : "application:modals.moveSuccess", {
          num: done,
        }),
        variant: "success",
        action: ViewDstAction(dst),
      });
    }
    return true;
  };
}

export function restoreFile(index: number, src: FileResponse[]): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    // Fylvo: changes the files, cannot be undone with Ctrl+Z (not recorded while an undo runs).
    rememberUndo({ kind: "none" });

    let success = true;
    try {
      await longRunningTaskWithSnackbar(
        dispatch(sendRestoreFile({ uris: src.map((f) => f.path), ids: rowIds(src) })),
        "application:modals.processingRestoring",
      );
    } catch (e) {
      success = false;
      dispatch(showCurrent(index, src, e));
    }

    if (success) {
      dispatch(processFileListDiff(index, src));
    }

    if (success) {
      enqueueSnackbar({
        message: i18next.t("application:modals.fileRestored", {
          num: src.length,
        }),
        variant: "success",
      });
    }
  };
}

export function emptyTrash(index: number): AppThunk {
  return async (dispatch, _getState) => {
    try {
      await dispatch(confirmOperation(i18next.t("application:fileManager.emptyTrashConfirm")));
    } catch (e) {
      // user canceled
      return;
    }

    // Fylvo: cannot be undone with Ctrl+Z.
    rememberUndo({ kind: "none" });
    let success = true;
    try {
      await longRunningTaskWithSnackbar(dispatch(sendEmptyTrash()), "application:modals.processingDeletion");
    } catch (e) {
      success = false;
    }

    if (success) {
      await dispatch(refreshFileList(index));
      dispatch(updateUserCapacity(index));
      enqueueSnackbar({
        message: i18next.t("application:fileManager.trashEmptied"),
        variant: "success",
      });
    }
  };
}

export function dialogBasedMoveCopy(index: number, files: FileResponse[], isCopy: boolean): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    const dst = await dispatch(
      selectPath(isCopy ? PathSelectionVariantOptions.copy : PathSelectionVariantOptions.move),
    );
    dispatch(moveFiles(index, files, dst, !!isCopy));
  };
}
