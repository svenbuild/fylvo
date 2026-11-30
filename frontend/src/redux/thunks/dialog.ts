import i18next from "i18next";
import { ConflictChoice, ConflictDetail, FileResponse } from "../../api/explorer.ts";
import { Response } from "../../api/request.ts";
import { DeleteOption } from "../../component/FileManager/Dialogs/DeleteConfirmation.tsx";
import { setFileDeleteModal, setRenameFileModal } from "../fileManagerSlice.ts";
import {
  DialogSelectOption,
  setAggregatedErrorDialog,
  setConfirmDialog,
  setCreateNewDialog,
  setLockConflictDialog,
  setPathSelectionDialog,
  setSaveAsDialog,
  setSelectOptionDialog,
  setStaleVersionDialog,
} from "../globalStateSlice.ts";
import SessionManager from "../../session";
import { sleep } from "../../util";
import { AppThunk } from "../store.ts";

export const promiseId = () => new Date().getTime().toString();
export const deleteDialogPromisePool: {
  [key: string]: {
    resolve: (value: DeleteOption | PromiseLike<DeleteOption>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export const generalDialogPromisePool: {
  [key: string]: {
    resolve: (value: void | PromiseLike<void>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export const renameDialogPromisePool: {
  [key: string]: {
    resolve: (value: string | PromiseLike<string>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export const pathSelectionDialogPromisePool: {
  [key: string]: {
    resolve: (value: string | PromiseLike<string>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export const createNewDialogPromisePool: {
  [key: string]: {
    resolve: (value: FileResponse | PromiseLike<FileResponse>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export const selectOptionDialogPromisePool: {
  [key: string]: {
    resolve: (value: any | PromiseLike<any>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export interface StaleVersionAction {
  overwrite?: boolean;
  // Fylvo: next to the file, under a name with a number.
  saveCopy?: boolean;
}

export const staleVersionDialogPromisePool: {
  [key: string]: {
    resolve: (value: StaleVersionAction | PromiseLike<StaleVersionAction>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export interface SaveAsAction {
  uri: string;
  name: string;
}

export const saveAsDialogPromisePool: {
  [key: string]: {
    resolve: (value: SaveAsAction | PromiseLike<SaveAsAction>) => void;
    reject: (reason?: any) => void;
  };
} = {};

export function deleteConfirmation(
  index: number,
  files: FileResponse[],
  permanent?: boolean,
): AppThunk<Promise<DeleteOption>> {
  return async (dispatch, _getState) => {
    const id = promiseId();
    return new Promise<DeleteOption>((resolve, reject) => {
      deleteDialogPromisePool[id] = { resolve, reject };
      dispatch(setFileDeleteModal({ index, value: [true, files, id, false, permanent] }));
    });
  };
}

export function renameForm(index: number, file: FileResponse): AppThunk<Promise<string>> {
  return async (dispatch, _getState) => {
    const id = promiseId();
    return new Promise<string>((resolve, reject) => {
      renameDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setRenameFileModal({
          index,
          value: {
            open: true,
            selected: file,
            promiseId: id,
            loading: false,
          },
        }),
      );
    });
  };
}

export function showAggregatedErrorDialog(error: Response<any>): AppThunk {
  return (dispatch, getState) => {
    const tree = getState().fileManager[0].tree;
    const files: {
      [key: string]: FileResponse;
    } = {};
    Object.keys(error.aggregated_error ?? {}).forEach((path) => {
      const cached = tree[path]?.file;
      if (cached) {
        files[path] = cached;
      }
    });
    dispatch(
      setAggregatedErrorDialog({
        open: true,
        error: error,
        files: files,
      }),
    );
  };
}

export function openLockConflictDialog(error: Response<ConflictDetail[]>): AppThunk<Promise<void>> {
  return (dispatch, getState) => {
    const tree = getState().fileManager[0].tree;
    const files: {
      [key: string]: FileResponse;
    } = {};
    error.data.forEach((conflict) => {
      if (!conflict.path) {
        return;
      }

      const cached = tree[conflict.path]?.file;
      if (cached) {
        files[conflict.path] = cached;
      }
    });

    const id = promiseId();
    return new Promise<void>((resolve, reject) => {
      generalDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setLockConflictDialog({
          open: true,
          error: error,
          files: files,
          promiseId: id,
        }),
      );
    });
  };
}

export function confirmOperation(message: string): AppThunk<Promise<void>> {
  return (dispatch) => {
    const id = promiseId();
    return new Promise<void>((resolve, reject) => {
      generalDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setConfirmDialog({
          open: true,
          message: message,
          promiseId: id,
        }),
      );
    });
  };
}

export function selectPath(variant: string, initialPath?: string): AppThunk<Promise<string>> {
  return (dispatch) => {
    const id = promiseId();
    return new Promise<string>((resolve, reject) => {
      pathSelectionDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setPathSelectionDialog({
          open: true,
          variant: variant,
          promiseId: id,
          initialPath: initialPath,
        }),
      );
    });
  };
}

// Fylvo: an answer counts only for the account that was asked.
const sameAccount = async <T>(answer: Promise<T>): Promise<T> => {
  const account = SessionManager.accountId();
  const res = await answer;
  if (account !== SessionManager.accountId()) {
    throw "cancel";
  }
  return res;
};

export function askStaleVersionAction(uri: string): AppThunk<Promise<StaleVersionAction>> {
  return async (dispatch, _getState) => {
    const id = promiseId();
    return sameAccount(
      new Promise<StaleVersionAction>((resolve, reject) => {
        staleVersionDialogPromisePool[id] = { resolve, reject };
        dispatch(
          setStaleVersionDialog({
            open: true,
            uri,
            promiseId: id,
          }),
        );
      }),
    );
  };
}

export function askSaveAs(name: string): AppThunk<Promise<SaveAsAction>> {
  return async (dispatch, _getState) => {
    const id = promiseId();
    return sameAccount(
      new Promise<SaveAsAction>((resolve, reject) => {
        saveAsDialogPromisePool[id] = { resolve, reject };
        dispatch(
          setSaveAsDialog({
            open: true,
            name,
            promiseId: id,
          }),
        );
      }),
    );
  };
}

export function requestCreateNew(fmIndex: number, type: string, defaultName?: string): AppThunk<Promise<FileResponse>> {
  return async (dispatch, _getState) => {
    const id = promiseId();
    return new Promise<FileResponse>((resolve, reject) => {
      createNewDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setCreateNewDialog({
          open: true,
          type,
          default: defaultName,
          promiseId: id,
          fmIndex,
        }),
      );
    });
  };
}

const maxNames = 20;

// Fylvo: one question for all files whose name is there already at the destination.
export function askConflict(names: string[], total: number, canReplace: boolean): AppThunk<Promise<ConflictChoice>> {
  return async (dispatch, getState) => {
    const account = SessionManager.accountId();
    // Another question is open: it is answered first.
    while (getState().globalState.selectOptionDialogOpen) {
      await sleep(300);
    }
    if (account !== SessionManager.accountId()) {
      throw "cancel";
    }
    const option = (key: string, value: ConflictChoice) => ({
      name: i18next.t(`application:modals.${key}`),
      description: i18next.t(`application:modals.${key}Des`),
      value,
    });
    const choice = dispatch(
      selectOption(
        [
          option("keepBoth", "keep_both"),
          option("skipTaken", "skip"),
          ...(canReplace ? [option("replace", "replace")] : []),
        ],
        "application:modals.conflictTitle",
        names.slice(0, maxNames).join(", ") + (total > maxNames ? ` (+${total - maxNames})` : ""),
      ),
    );
    return sameAccount(choice);
  };
}

export function selectOption(
  options: DialogSelectOption[],
  title: string,
  message?: string,
): AppThunk<Promise<any> | Promise<void>> {
  return async (dispatch) => {
    const id = promiseId();
    return new Promise<any>((resolve, reject) => {
      selectOptionDialogPromisePool[id] = { resolve, reject };
      dispatch(
        setSelectOptionDialog({
          open: true,
          title,
          message,
          options,
          promiseId: id,
        }),
      );
    });
  };
}
