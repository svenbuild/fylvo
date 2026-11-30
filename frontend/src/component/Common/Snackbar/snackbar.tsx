import { Button } from "@mui/material";
import i18next from "i18next";
import { closeSnackbar, SnackbarKey } from "notistack";
import { useCallback } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";
import { FileResponse } from "../../../api/explorer.ts";
import { Response } from "../../../api/request.ts";
import { setShareReadmeOpen } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { AppDispatch } from "../../../redux/store.ts";
import { showAggregatedErrorDialog } from "../../../redux/thunks/dialog.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import { undoFromMessage } from "../../../redux/thunks/shortcuts.ts";
import { currentUser, UndoEntry } from "../../../redux/thunks/undo.ts";
import { FileManagerIndex } from "../../FileManager/FileManager.tsx";

export const DefaultCloseAction = (snackbarId: SnackbarKey | undefined) => {
  const { t } = useTranslation();
  return (
    <>
      <Button onClick={() => closeSnackbar(snackbarId)} color="inherit" size="small">
        {t("dismiss", { ns: "common" })}
      </Button>
    </>
  );
};

export const ErrorListDetailAction = (error: Response<any>) => (snackbarId: SnackbarKey | undefined) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const Close = DefaultCloseAction(snackbarId);

  const showDetails = useCallback(() => {
    dispatch(showAggregatedErrorDialog(error));
    closeSnackbar(snackbarId);
  }, [dispatch, error, snackbarId]);

  return (
    <>
      <Button onClick={showDetails} color="inherit" size="small">
        {t("common:errorDetails")}
      </Button>
      {Close}
    </>
  );
};

export const OpenReadMeAction = (file: FileResponse) => (snackbarId: SnackbarKey | undefined) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const navigate = useNavigate();

  const Close = DefaultCloseAction(snackbarId);

  const openReadMe = useCallback(() => {
    dispatch(setShareReadmeOpen({ open: true, target: file }));
    closeSnackbar(snackbarId);
  }, [dispatch, file, snackbarId]);

  return (
    <>
      <Button onClick={openReadMe} color="inherit" size="small">
        {t("application:modals.view")}
      </Button>
      {Close}
    </>
  );
};

export const ViewDstAction = (dst: string) => (snackbarId: SnackbarKey | undefined) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const Close = DefaultCloseAction(snackbarId);

  const viewDst = useCallback(() => {
    dispatch(navigateToPath(FileManagerIndex.main, dst));
    closeSnackbar(snackbarId);
  }, [dispatch, snackbarId]);

  return (
    <>
      <Button onClick={viewDst} color="inherit" size="small">
        {t("application:modals.view")}
      </Button>
      {Close}
    </>
  );
};

// Fylvo: a button of a message that runs something once, and the message goes.
export const RunAction =
  (label: string, run: (dispatch: AppDispatch) => void) => (snackbarId: SnackbarKey | undefined) => {
    const dispatch = useAppDispatch();
    const Close = DefaultCloseAction(snackbarId);
    return (
      <>
        <Button
          onClick={() => {
            closeSnackbar(snackbarId);
            run(dispatch);
          }}
          color="inherit"
          size="small"
        >
          {label}
        </Button>
        {Close}
      </>
    );
  };

// Fylvo: takes back what the message tells, only for the account that did it.
export const UndoAction = (entry: UndoEntry) => {
  const user = currentUser();
  return RunAction(i18next.t("application:modals.undo"), (dispatch) => {
    if (user == currentUser()) {
      dispatch(undoFromMessage(entry));
    }
  });
};

export const ViewTaskAction =
  (path: string = "/tasks") =>
  (snackbarId: SnackbarKey | undefined) => {
    const { t } = useTranslation();
    const navigate = useNavigate();

    const Close = DefaultCloseAction(snackbarId);

    const viewDst = useCallback(() => {
      navigate(path);
      closeSnackbar(snackbarId);
    }, [navigate, snackbarId]);

    return (
      <>
        <Button onClick={viewDst} color="inherit" size="small">
          {t("application:modals.view")}
        </Button>
        {Close}
      </>
    );
  };

export const ServiceWorkerUpdateAction = (updateServiceWorker: () => void) => (snackbarId: SnackbarKey | undefined) => {
  const { t } = useTranslation();

  const Close = DefaultCloseAction(snackbarId);

  const handleUpdate = useCallback(() => {
    // Update service worker and reload
    updateServiceWorker();
    closeSnackbar(snackbarId);
  }, [updateServiceWorker, snackbarId]);

  return (
    <>
      <Button onClick={handleUpdate} color="inherit" size="small">
        {t("common:update")}
      </Button>
      {Close}
    </>
  );
};
