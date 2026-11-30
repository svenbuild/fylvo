import { useTranslation } from "react-i18next";
import { Button, DialogContent } from "@mui/material";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { useCallback, useEffect } from "react";
import DraggableDialog, { StyledDialogContentText } from "../../Dialogs/DraggableDialog.tsx";
import { staleVersionDialogPromisePool } from "../../../redux/thunks/dialog.ts";
import { closeStaleVersionDialog } from "../../../redux/globalStateSlice.ts";

const StaleVersionConfirm = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const open = useAppSelector((state) => state.globalState.staleVersionDialogOpen);
  const promiseId = useAppSelector((state) => state.globalState.staleVersionPromiseId);

  // Fylvo: whoever waits for the answer also learns that the dialog went away without one.
  useEffect(
    () => (open && promiseId ? () => staleVersionDialogPromisePool[promiseId]?.reject("cancel") : undefined),
    [open, promiseId],
  );

  const onClose = useCallback(() => {
    dispatch(closeStaleVersionDialog());
    if (promiseId) {
      staleVersionDialogPromisePool[promiseId]?.reject("cancel");
    }
  }, [dispatch, promiseId]);

  const onReplace = useCallback(() => {
    if (promiseId) {
      staleVersionDialogPromisePool[promiseId]?.resolve({ overwrite: true });
      dispatch(closeStaleVersionDialog());
    }
  }, [dispatch, promiseId]);

  const onSaveCopy = useCallback(() => {
    if (promiseId) {
      staleVersionDialogPromisePool[promiseId]?.resolve({ saveCopy: true });
      dispatch(closeStaleVersionDialog());
    }
  }, [dispatch, promiseId]);

  return (
    <DraggableDialog
      title={t("application:modals.changedElsewhere")}
      showActions
      okText={t("application:modals.saveCopy")}
      showCancel
      onAccept={onSaveCopy}
      secondaryAction={
        <Button onClick={onReplace} color="inherit">
          {t("application:modals.replace")}
        </Button>
      }
      dialogProps={{
        open: open ?? false,
        onClose: onClose,
        fullWidth: true,
        maxWidth: "sm",
      }}
    >
      <DialogContent>
        <StyledDialogContentText>{t("application:modals.changedElsewhereDes")}</StyledDialogContentText>
      </DialogContent>
    </DraggableDialog>
  );
};
export default StaleVersionConfirm;
