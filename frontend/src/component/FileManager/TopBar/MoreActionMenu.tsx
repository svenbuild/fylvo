import { ListItemIcon, ListItemText, MenuProps, Typography, useMediaQuery, useTheme } from "@mui/material";
import { usePopupState } from "material-ui-popup-state/hooks";
import { useSnackbar } from "notistack";
import { useCallback, useContext } from "react";
import { useTranslation } from "react-i18next";
import { sendConnectedMoveIn } from "../../../api/api.ts";
import { ConnectedProvider } from "../../../api/connected.ts";
import { clearSelected } from "../../../redux/fileManagerSlice.ts";
import { setShortcutsDialog } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { confirmOperation } from "../../../redux/thunks/dialog.ts";
import { createShareShortcut, isMacbook } from "../../../redux/thunks/file.ts";
import { inverseSelection, pinCurrentView, refreshFileList, selectAll } from "../../../redux/thunks/filemanager.ts";
import SessionManager from "../../../session";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import { ViewTaskAction } from "../../Common/Snackbar/snackbar.tsx";
import { useConnectedStorage } from "../Connected/useConnectedStorages.ts";
import CloudDownloadOutlined from "../../Icons/CloudDownloadOutlined.tsx";
import { KeyIndicator } from "../../Frame/NavBar/SearchBar.tsx";
import ArrowSync from "../../Icons/ArrowSync.tsx";
import Border from "../../Icons/Border.tsx";
import BorderAll from "../../Icons/BorderAll.tsx";
import BorderInside from "../../Icons/BorderInside.tsx";
import FolderLink from "../../Icons/FolderLink.tsx";
import Keyboard from "../../Icons/Keyboard.tsx";
import PinOutlined from "../../Icons/PinOutlined.tsx";
import { DenseDivider, SquareMenu, SquareMenuItem } from "../ContextMenu/ContextMenu.tsx";
import { FmIndexContext } from "../FmIndexContext.tsx";
import { SMALL_OR_TOUCH } from "../../../fylvoTheme.ts";

const MoreActionMenu = ({ onClose, ...rest }: MenuProps) => {
  const { t } = useTranslation();
  const fmIndex = useContext(FmIndexContext);
  const fs = useAppSelector((state) => state.fileManager[fmIndex].current_fs);
  // Fylvo: the root of a connected storage has its own sidebar entry already.
  const atConnectedRoot = useAppSelector(
    (state) =>
      fs == Filesystem.connected && state.fileManager[fmIndex].pure_path == state.fileManager[fmIndex].path_root,
  );
  // Fylvo: "Move everything to Fylvo", for the storage that is open. Rarely needed, so only here.
  const path = useAppSelector((state) => state.fileManager[fmIndex].path);
  const storage = useConnectedStorage(fs == Filesystem.connected && path ? new CrUri(path).id() : undefined);
  const { enqueueSnackbar } = useSnackbar();
  const dispatch = useAppDispatch();
  const isLogin = !!SessionManager.currentLoginOrNull();
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));

  const mountPopupState = usePopupState({
    variant: "popover",
    popupId: "mount",
  });

  const onPinClicked = useCallback(() => {
    dispatch(pinCurrentView(fmIndex));
    onClose && onClose({}, "escapeKeyDown");
  }, [dispatch, onClose, fmIndex]);

  const onCreateShortcutClicked = useCallback(() => {
    dispatch(createShareShortcut(fmIndex));
    onClose && onClose({}, "escapeKeyDown");
  }, [dispatch, onClose, fmIndex]);

  const onSelectAllClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    dispatch(selectAll(fmIndex));
  }, [dispatch, onClose, fmIndex]);

  const onSelectNoneClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    dispatch(clearSelected({ index: fmIndex, value: undefined }));
  }, [dispatch, onClose, fmIndex]);

  const onInverseSelectionClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    dispatch(inverseSelection(fmIndex));
  }, [dispatch, onClose, fmIndex]);

  const onShortcutsClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    dispatch(setShortcutsDialog(true));
  }, [dispatch, onClose]);

  const onMoveInClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    if (!storage) {
      return;
    }
    const provider = storage.provider == ConnectedProvider.onedrive ? "Microsoft" : "Google";
    dispatch(confirmOperation(t("application:setting.connectedMoveInConfirm", { name: storage.name, provider })))
      .then(() => dispatch(sendConnectedMoveIn(storage.id)))
      .then(() =>
        enqueueSnackbar({
          message: t("application:modals.connectedCopyStarted"),
          variant: "success",
          action: ViewTaskAction(),
        }),
      )
      // Cancelled, or an error the request showed.
      .catch(() => {});
  }, [dispatch, onClose, storage, t, enqueueSnackbar]);

  const onRefreshClicked = useCallback(() => {
    onClose && onClose({}, "escapeKeyDown");
    dispatch(refreshFileList(fmIndex));
  }, [dispatch, onClose, fmIndex]);

  return (
    <SquareMenu
      sx={{ "& .MuiMenuItem-root": { [SMALL_OR_TOUCH]: { minHeight: 40 } } }}
      MenuListProps={{
        dense: true,
      }}
      anchorOrigin={{
        vertical: "bottom",
        horizontal: "right",
      }}
      transformOrigin={{
        vertical: "top",
        horizontal: "right",
      }}
      onClose={onClose}
      {...rest}
    >
      {isMobile && (
        <>
          <SquareMenuItem onClick={onRefreshClicked}>
            <ListItemIcon>
              <ArrowSync fontSize="small" />
            </ListItemIcon>
            <ListItemText>{t("application:fileManager.refresh")}</ListItemText>
          </SquareMenuItem>
        </>
      )}
      {isLogin && !atConnectedRoot && (
        <SquareMenuItem onClick={onPinClicked}>
          <ListItemIcon>
            <PinOutlined fontSize="small" />
          </ListItemIcon>
          <ListItemText>{t("application:fileManager.pin")}</ListItemText>
        </SquareMenuItem>
      )}
      {isLogin && fs == Filesystem.share && (
        <SquareMenuItem onClick={onCreateShortcutClicked}>
          <ListItemIcon>
            <FolderLink fontSize="small" />
          </ListItemIcon>
          <ListItemText>{t("application:fileManager.saveShortcut")}</ListItemText>
        </SquareMenuItem>
      )}
      {isLogin && <DenseDivider />}
      <SquareMenuItem onClick={onSelectAllClicked}>
        <ListItemIcon>
          <BorderAll fontSize="small" />
        </ListItemIcon>
        <ListItemText>{t("application:fileManager.selectAll")}</ListItemText>
        <Typography variant="body2" color="text.secondary">
          <KeyIndicator>{isMacbook ? "⌘" : "Ctrl"}</KeyIndicator>+<KeyIndicator>A</KeyIndicator>
        </Typography>
      </SquareMenuItem>
      <SquareMenuItem onClick={onSelectNoneClicked}>
        <ListItemIcon>
          <Border fontSize="small" />
        </ListItemIcon>
        <ListItemText>{t("application:fileManager.selectNone")}</ListItemText>
      </SquareMenuItem>
      <SquareMenuItem onClick={onInverseSelectionClicked}>
        <ListItemIcon>
          <BorderInside fontSize="small" />
        </ListItemIcon>
        <ListItemText>{t("application:fileManager.invertSelection")}</ListItemText>
      </SquareMenuItem>
      {storage && <DenseDivider />}
      {storage && (
        <SquareMenuItem onClick={onMoveInClicked}>
          <ListItemIcon>
            <CloudDownloadOutlined fontSize="small" />
          </ListItemIcon>
          <ListItemText>{t("application:fileManager.connectedMoveIn")}</ListItemText>
        </SquareMenuItem>
      )}
      {!isMobile && <DenseDivider />}
      {!isMobile && (
        <SquareMenuItem onClick={onShortcutsClicked}>
          <ListItemIcon>
            <Keyboard fontSize="small" />
          </ListItemIcon>
          <ListItemText>{t("application:shortcuts.title")}</ListItemText>
        </SquareMenuItem>
      )}
    </SquareMenu>
  );
};

export default MoreActionMenu;
