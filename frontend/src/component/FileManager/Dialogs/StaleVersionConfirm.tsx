import { useTranslation } from "react-i18next";
import { Button, DialogContent } from "@mui/material";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { useCallback } from "react";
import DraggableDialog, { StyledDialogContentText } from "../../Dialogs/DraggableDialog.tsx";
import { uniquePath } from "../../../api/connected.ts";
import { staleVersionDialogPromisePool } from "../../../redux/thunks/dialog.ts";
import { closeStaleVersionDialog } from "../../../redux/globalStateSlice.ts";
import CrUri from "../../../util/uri.ts";
import { FileManagerIndex } from "../FileManager.tsx";

const StaleVersionConfirm = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const open = useAppSelector((state) => state.globalState.staleVersionDialogOpen);
  const uri = useAppSelector((state) => state.globalState.staleVersionUri);
  const promiseId = useAppSelector((state) => state.globalState.staleVersionPromiseId);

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

  // Fylvo: saved next to the file, with a number behind the name.
  const listed = useAppSelector((state) => state.fileManager[FileManagerIndex.main].list?.files);
  const onSaveCopy = useCallback(() => {
    const name = uri ? new CrUri(uri).elements().pop() : undefined;
    if (!uri || !name || !promiseId) {
      return;
    }
    const taken = new Set([name, ...(listed ?? []).map((f) => f.name)].map((n) => n.toLowerCase()));
    staleVersionDialogPromisePool[promiseId]?.resolve({
      overwrite: false,
      saveAs: new CrUri(uri).parent().join(uniquePath(name, taken)).toString(),
    });
    dispatch(closeStaleVersionDialog());
  }, [dispatch, promiseId, uri, listed]);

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
