import { Button, DialogContent, Stack, Typography, useMediaQuery, useTheme } from "@mui/material";
import { useCallback, useMemo, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import { FileResponse, FileType, NavigatorCapability } from "../../../api/explorer.ts";
import { inConnectedStorage } from "../../../api/connected.ts";
import Boolset from "../../../util/boolset.ts";
import { FileManagerIndex } from "../FileManager.tsx";
import { ContextMenuTypes } from "../../../redux/fileManagerSlice.ts";
import { closePathSelectionDialog, CreateNewDialogType } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { pathSelectionDialogPromisePool, requestCreateNew } from "../../../redux/thunks/dialog.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import DraggableDialog from "../../Dialogs/DraggableDialog.tsx";
import FolderAdd from "../../Icons/FolderAdd.tsx";
import useActionDisplayOpt from "../ContextMenu/useActionDisplayOpt.ts";
import FileBadge from "../FileBadge.tsx";
import FolderPicker, { useFolderSelector } from "../FolderPicker.tsx";
import RecentTargets from "./RecentTargets.tsx";

export const PathSelectionVariantOptions = {
  copy: "copy",
  move: "move",
  shortcut: "shortcut",
};

interface SelectedFolderIndicatorProps {
  selectedFile?: FileResponse;
  selectedPath?: string;
  variant: PathSelectionVariant;
}

interface PathSelectionVariant {
  indicator: string;
  title: string;
  disableSharedWithMe?: boolean;
  // Fylvo: show "Shared with me" so a folder shared with the user can be picked; the list itself is no folder.
  pickInsideSharedWithMe?: boolean;
  disableTrash?: boolean;
}

export const PathSelectionVariants: Record<string, PathSelectionVariant> = {
  copy: {
    indicator: "fileManager.copyToDst",
    title: "application:fileManager.copyTo",
    pickInsideSharedWithMe: true,
    disableTrash: true,
  },
  move: {
    indicator: "fileManager.moveToDst",
    title: "application:fileManager.moveTo",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  shortcut: {
    indicator: "application:modals.createShortcutTo",
    title: "application:modals.createShortcut",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  saveAs: {
    indicator: "application:modals.saveToTitleDescription",
    title: "application:modals.saveAs",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  saveTo: {
    indicator: "application:modals.saveToTitleDescription",
    title: "application:modals.saveToTitle",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  extractTo: {
    indicator: "application:modals.decompressToDst",
    title: "application:modals.decompressTo",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  downloadTo: {
    indicator: "application:modals.downloadToDst",
    title: "application:modals.downloadTo",
    disableSharedWithMe: true,
    disableTrash: true,
  },
  searchIn: {
    indicator: "application:navbar.searchInBase",
    title: "application:navbar.searchBase",
  },
  // Fylvo: a folder for a link in the sidebar.
  sidebarLink: {
    indicator: "application:setting.rootFolderIn",
    title: "application:customize.addFolder",
    pickInsideSharedWithMe: true,
    disableTrash: true,
  },
  davAccountRoot: {
    indicator: "application:setting.rootFolderIn",
    title: "application:setting.rootFolder",
    pickInsideSharedWithMe: true,
    disableTrash: true,
  },
};

export const SelectedFolderIndicator = ({ selectedFile, selectedPath, variant }: SelectedFolderIndicatorProps) => {
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));
  if (!selectedFile && !selectedPath) {
    return null;
  }

  const badge = (
    <FileBadge
      file={selectedFile}
      variant={"outlined"}
      sx={{ mx: 1, maxWidth: isMobile ? "150px" : "initial" }}
      simplifiedFile={
        selectedPath
          ? {
              path: selectedPath,
              type: FileType.folder,
            }
          : undefined
      }
    />
  );
  return (
    <Typography variant={"body2"} color={"text.secondary"}>
      {isMobile ? badge : <Trans i18nKey={variant.indicator} ns={"application"} components={[badge]} />}
    </Typography>
  );
};

const PathSelection = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const [loading, setLoading] = useState(false);

  const open = useAppSelector((state) => state.globalState.pathSelectDialogOpen);
  const variant = useAppSelector((state) => state.globalState.pathSelectDialogVariant);
  const promiseId = useAppSelector((state) => state.globalState.pathSelectPromiseId);
  const initialPath = useAppSelector((state) => state.globalState.pathSelectInitialPath);

  const variantProps = useMemo(
    () => (variant ? PathSelectionVariants[variant] : PathSelectionVariants["copy"]),
    [variant],
  );

  const [selectedFile, selectedPath] = useFolderSelector();
  // Fylvo: the folder whose files are moved or copied (the dialog is opened from the main list).
  const sourcePath = useAppSelector((state) => state.fileManager[FileManagerIndex.main].path);
  // The folder open in the picker, the destination when no row is selected.
  const openFolder = useAppSelector((state) => state.fileManager[FileManagerIndex.selector].list?.parent);
  // Fylvo: a new folder in the folder that is open here (on phones there is no other way to make one).
  const isMobile = useMediaQuery(useTheme().breakpoints.down("sm"));
  const canCreateFolder = useActionDisplayOpt(
    [],
    ContextMenuTypes.empty,
    openFolder,
    FileManagerIndex.selector,
  ).showCreateFolder;
  const onNewFolder = useCallback(() => {
    dispatch(
      requestCreateNew(
        FileManagerIndex.selector,
        CreateNewDialogType.folder,
        t("application:fileManager.newlyCreatedFolder"),
      ),
    ).then(
      // The phone shows only the tree, so the new folder is opened there.
      (folder) => isMobile && dispatch(navigateToPath(FileManagerIndex.selector, folder.path)),
      () => undefined,
    );
  }, [dispatch, t, isMobile]);
  // Its rights count only once its listing is there (not those of the folder before).
  const destinationRow =
    selectedFile ??
    (openFolder && selectedPath && new CrUri(openFolder.path).toString() == new CrUri(selectedPath).toString()
      ? openFolder
      : undefined);

  const onClose = useCallback(() => {
    dispatch(closePathSelectionDialog());
    if (promiseId) {
      pathSelectionDialogPromisePool[promiseId]?.reject("cancel");
    }
  }, [dispatch, promiseId]);

  const onAccept = useCallback(async () => {
    const dst = selectedPath;

    dispatch(closePathSelectionDialog());
    if (promiseId && dst) {
      pathSelectionDialogPromisePool[promiseId]?.resolve(dst);
    }
  }, [dispatch, selectedPath, promiseId]);

  const disabled = useMemo(() => {
    const dst = selectedPath;
    if (dst) {
      const crUri = new CrUri(dst);
      if (
        (variantProps.disableSharedWithMe || variantProps.pickInsideSharedWithMe) &&
        crUri.fs() == Filesystem.shared_with_me
      ) {
        return true;
      }
      if (variantProps.disableTrash && crUri.fs() == Filesystem.trash) {
        return true;
      }
      // Fylvo: a copy goes anywhere; into a connected storage only into a folder that takes new
      // entries.
      if (variant == PathSelectionVariantOptions.copy) {
        if (
          inConnectedStorage(dst) &&
          !new Boolset(destinationRow?.capability).enabled(NavigatorCapability.create_file)
        ) {
          return true;
        }
      }
      // Fylvo: files of a connected storage move only into a folder of the same storage that
      // takes new entries, and nothing goes from elsewhere into a connected storage.
      if (variant == PathSelectionVariantOptions.move) {
        if (inConnectedStorage(sourcePath)) {
          if (
            !inConnectedStorage(dst) ||
            crUri.id() != new CrUri(sourcePath!).id() ||
            !new Boolset(destinationRow?.capability).enabled(NavigatorCapability.create_file)
          ) {
            return true;
          }
        } else if (inConnectedStorage(dst)) {
          return true;
        }
      }
    }

    return !selectedPath;
  }, [selectedPath, destinationRow, sourcePath, variant, variantProps]);

  return (
    <DraggableDialog
      title={t(variantProps.title)}
      showActions
      loading={loading}
      disabled={disabled}
      secondaryAction={
        <Stack direction={"row"} spacing={1} sx={{ alignItems: "center", minWidth: 0 }}>
          <Button
            color="inherit"
            startIcon={<FolderAdd />}
            disabled={!canCreateFolder}
            onClick={onNewFolder}
            sx={{ flexShrink: 0 }}
          >
            {t("application:fileManager.newFolder")}
          </Button>
          <SelectedFolderIndicator variant={variantProps} selectedFile={selectedFile} selectedPath={selectedPath} />
        </Stack>
      }
      onAccept={onAccept}
      dialogProps={{
        open: open ?? false,
        onClose: onClose,
        fullWidth: true,
        maxWidth: "md",
        disableRestoreFocus: true,
        PaperProps: {
          sx: {
            height: { xs: "auto", sm: 500 },
          },
        },
      }}
    >
      <DialogContent
        sx={{
          display: "flex",
          flexDirection: "column",
          pb: 0,
          "& > .MuiBox-root:has(> .MuiGrid2-container)": { flexGrow: 1, minHeight: 0 },
          "& > .MuiBox-root > .MuiGrid2-container": { m: 0 },
          "& > .MuiBox-root > .MuiGrid2-container > .MuiGrid2-root:first-of-type": {
            width: { xs: "100%", md: 170 },
            height: { xs: "auto", md: "100%" },
            maxHeight: { sm: 140, md: "none" },
          },
          "& > .MuiBox-root > .MuiGrid2-container > .MuiGrid2-root:nth-of-type(2)": {
            width: { md: "calc(100% - 182px)" },
            height: { sm: "auto", md: "100%" },
            minHeight: { sm: 260, md: 0 },
            minWidth: 0,
          },
        }}
      >
        {(variant == PathSelectionVariantOptions.copy || variant == PathSelectionVariantOptions.move) && (
          <RecentTargets sourcePath={sourcePath} isCopy={variant == PathSelectionVariantOptions.copy} />
        )}
        <FolderPicker
          disableSharedWithMe={variantProps.disableSharedWithMe}
          disableTrash={variantProps.disableTrash}
          initialPath={initialPath}
          showConnected={variant == PathSelectionVariantOptions.copy || variant == PathSelectionVariantOptions.move}
        />
      </DialogContent>
    </DraggableDialog>
  );
};
export default PathSelection;
