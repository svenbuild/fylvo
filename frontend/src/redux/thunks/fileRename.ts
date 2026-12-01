import i18next from "i18next";
import { sendRenameFile } from "../../api/api.ts";
import { FileResponse } from "../../api/explorer.ts";
import { rememberUndo } from "./undo.ts";
import {
  closeContextMenu,
  closeRenameFileModal,
  fileUpdated,
  setRenameFileModalError,
  setRenameFileModalLoading,
} from "../fileManagerSlice.ts";
import { AppThunk } from "../store.ts";
import { renameForm } from "./dialog.ts";
import { navigateToPath, refreshFileList } from "./filemanager.ts";
import { inConnectedStorage, rowIds } from "../../api/connected.ts";
import { showCurrent } from "./showCurrent.ts";

export function submitRenameFile(index: number, file: FileResponse, newName: string): AppThunk<Promise<boolean>> {
  return async (dispatch, getState) => {
    let newFile: FileResponse | undefined = undefined;
    try {
      newFile = await dispatch(
        sendRenameFile({
          uri: file.path,
          new_name: newName,
          ids: rowIds([file]),
        }),
      );
    } catch (e) {
      rememberUndo({ kind: "none" });
      // Fylvo: in a connected storage the row may have changed at the provider; show its state.
      if (inConnectedStorage(file.path)) {
        dispatch(refreshFileList(index));
      }
      dispatch(showCurrent(index, [file], e));
      return false;
    }

    if (newFile) {
      // Fylvo: Ctrl+Z renames it back; not in a connected storage.
      rememberUndo(
        inConnectedStorage(file.path) ? { kind: "none" } : { kind: "rename", file: newFile, oldName: file.name },
      );
      dispatch(
        fileUpdated({
          index,
          value: [
            {
              file: newFile,
              oldPath: file.path,
            },
          ],
        }),
      );

      const currentPath = getState().fileManager[index].path;
      if (currentPath) {
        if (
          currentPath.startsWith(file.path + "/") ||
          currentPath.startsWith(file.path + "?") ||
          currentPath == file.path
        ) {
          dispatch(navigateToPath(index, currentPath.replace(file.path, newFile.path)));
        }
      }
    }
    return !!newFile;
  };
}

export function inlineRenameSubmit(
  index: number,
  file: FileResponse,
  newName: string,
): AppThunk<Promise<string | undefined>> {
  return async (dispatch, getState) => {
    const current = getState().fileManager[index].list?.files;
    const existingNames = current?.filter((f) => f.name !== file.name).map((f) => f.name) ?? [];
    const error = validateFileNamePure(newName, existingNames);
    if (error) return error;

    await dispatch(submitRenameFile(index, file, newName));
    return undefined;
  };
}

export function renameFile(index: number, file: FileResponse): AppThunk<Promise<void>> {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    let newName = "";
    try {
      newName = await dispatch(renameForm(index, file));
    } catch (e) {
      // operation canceled
      return;
    }

    dispatch(setRenameFileModalLoading({ index, value: true }));

    try {
      await dispatch(submitRenameFile(index, file, newName));
    } finally {
      dispatch(closeRenameFileModal({ index, value: undefined }));
    }
  };
}

const special = '\\/:*?"<>|';

export function validateFileNamePure(newName: string, existingNames: string[]): string | undefined {
  if (newName.length === 0 || newName.length > 255) {
    return i18next.t("application:modals.newNameLengthError");
  }

  if (newName.split("").some((c) => special.includes(c))) {
    return i18next.t("application:modals.newNameCharacterError");
  }

  if (newName == "." || newName == "..") {
    return i18next.t("application:modals.newNameDotError");
  }

  if (existingNames.includes(newName)) {
    return i18next.t("application:modals.duplicatedObjectName");
  }

  return undefined;
}

export function validateFileName(
  index: number,
  resolve: (value: string | PromiseLike<string>) => void,
  newName: string,
): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    const current = getState().fileManager[index].list?.files;
    const existingNames = current?.map((f) => f.name) ?? [];
    const error = validateFileNamePure(newName, existingNames);

    if (error) {
      dispatch(setRenameFileModalError({ index, value: error }));
      return;
    }

    dispatch(setRenameFileModalError({ index, value: undefined }));
    resolve(newName);
  };
}
