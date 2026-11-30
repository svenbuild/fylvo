import { Checkbox, DialogContent, Grid2, InputAdornment, TextField, useMediaQuery, useTheme } from "@mui/material";
import { useSnackbar } from "notistack";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getArchiveListFiles, sendExtractArchive } from "../../../api/api.ts";
import { closeExtractArchiveDialog } from "../../../redux/globalStateSlice.ts";
import { defaultPath } from "../../../hooks/useNavigation.tsx";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { refreshFileList } from "../../../redux/thunks/filemanager.ts";
import { createNumberedFolder } from "../../../redux/thunks/file.ts";
import { fileExtension, getFileLinkedUri } from "../../../util";
import EncodingSelector, { defaultEncodingValue } from "../../Common/Form/EncodingSelector.tsx";
import { FileDisplayForm } from "../../Common/Form/FileDisplayForm.tsx";
import { PathSelectorForm } from "../../Common/Form/PathSelectorForm.tsx";
import { SmallFormControlLabel } from "../../Common/StyledComponents.tsx";
import { ViewTaskAction } from "../../Common/Snackbar/snackbar.tsx";
import DraggableDialog from "../../Dialogs/DraggableDialog.tsx";
import Password from "../../Icons/Password.tsx";
import { FileManagerIndex } from "../FileManager.tsx";

// Fylvo: the folder an archive is extracted into ("photos.tar.gz" gives "photos").
const folderNameOf = (name: string) =>
  name.replace(/(\.tar)?\.[^.]+$/i, "").replace(/[. ]+$/, "") || name.replace(/\./g, "_");

const ExtractArchive = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const { enqueueSnackbar } = useSnackbar();

  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));
  const [loading, setLoading] = useState(false);
  const [encoding, setEncoding] = useState(defaultEncodingValue);
  const [password, setPassword] = useState("");
  // Fylvo: into a folder of its own. Left open, it depends on whether the archive brings one folder itself.
  const [ownFolder, setOwnFolder] = useState<boolean | undefined>(undefined);
  const [hasOneFolder, setHasOneFolder] = useState(false);
  // The folder already created, when starting the task failed after it.
  const [created, setCreated] = useState<{ in: string; path: string } | undefined>(undefined);

  const open = useAppSelector((state) => state.globalState.extractArchiveDialogOpen);
  const target = useAppSelector((state) => state.globalState.extractArchiveDialogFile);
  const current = useAppSelector((state) => state.fileManager[FileManagerIndex.main].pure_path);
  const [path, setPath] = useState(current ?? defaultPath);
  const mask = useAppSelector((state) => state.globalState.extractArchiveDialogMask);
  const predefinedEncoding = useAppSelector((state) => state.globalState.extractArchiveDialogEncoding);

  useEffect(() => {
    setEncoding(predefinedEncoding ?? defaultEncodingValue);
  }, [predefinedEncoding]);

  const showEncodingOption = useMemo(() => {
    const ext = fileExtension(target?.name ?? "");
    return ext === "zip";
  }, [target?.name]);

  const showPasswordOption = useMemo(() => {
    const ext = fileExtension(target?.name ?? "");
    // Fylvo: the server can open encrypted RAR and 7z archives, no encrypted ZIP.
    return ext === "rar" || ext === "7z";
  }, [target?.name]);

  useEffect(() => {
    if (!open || !target) {
      return undefined;
    }
    setPath(current ?? defaultPath);
    setPassword("");
    setOwnFolder(undefined);
    setHasOneFolder(false);
    setCreated(undefined);

    // Fylvo: an archive with one folder at its top needs no second one around it. When the list is
    // not available (encrypted, too large) the archive gets its folder.
    let cancelled = false;
    dispatch(getArchiveListFiles({ uri: getFileLinkedUri(target) }))
      .then((res) => {
        const parts = (res.files ?? [])
          .map((f) => ({ path: f.name.split("/").filter(Boolean), folder: f.is_directory }))
          .filter((p) => !mask || mask.some((m) => (p.path.join("/") + "/").startsWith(m + "/")));
        const tops = new Set(parts.map((p) => p.path[0]));
        if (!cancelled && tops.size == 1 && parts.every((p) => p.folder || p.path.length > 1)) {
          setHasOneFolder(true);
        }
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [open, target]);

  const intoOwnFolder = ownFolder ?? !hasOneFolder;
  const folderName = folderNameOf(target?.name ?? "");

  const onClose = useCallback(() => {
    dispatch(closeExtractArchiveDialog());
  }, [dispatch]);

  const onAccept = useCallback(() => {
    if (!target) {
      return;
    }

    const destination = async () => {
      if (!intoOwnFolder) {
        return path;
      }
      if (created?.in == path) {
        return created.path;
      }
      const folder = await dispatch(createNumberedFolder(path, folderName));
      setCreated({ in: path, path: folder.path });
      return folder.path;
    };

    setLoading(true);
    destination()
      .then((dst) =>
        dispatch(
          sendExtractArchive({
            src: [getFileLinkedUri(target)],
            dst,
            encoding: showEncodingOption && encoding != defaultEncodingValue ? encoding : undefined,
            password: showPasswordOption && password ? password : undefined,
            file_mask: mask ?? undefined,
          }),
        ),
      )
      .then(() => {
        if (intoOwnFolder && path == current) {
          dispatch(refreshFileList(FileManagerIndex.main));
        }
        dispatch(closeExtractArchiveDialog());
        enqueueSnackbar({
          message: t("modals.taskCreated"),
          variant: "success",
          action: ViewTaskAction(),
        });
      })
      .catch(() => undefined) // Shown by the request.
      .finally(() => {
        setLoading(false);
      });
  }, [
    target,
    encoding,
    path,
    showPasswordOption,
    showEncodingOption,
    password,
    mask,
    intoOwnFolder,
    folderName,
    created,
    current,
  ]);

  return (
    <DraggableDialog
      title={t("application:fileManager.extractArchive")}
      showActions
      loading={loading}
      showCancel
      onAccept={onAccept}
      dialogProps={{
        open: open ?? false,
        onClose: onClose,
        fullWidth: true,
        maxWidth: "sm",
        disableRestoreFocus: true,
      }}
    >
      <DialogContent sx={{ pt: 1 }}>
        <Grid2 container spacing={3}>
          {target && (
            <Grid2
              size={{
                xs: 12,
                md: showEncodingOption ? 6 : 12,
              }}
            >
              <FileDisplayForm file={target} label={t("modals.archiveFile")} />
            </Grid2>
          )}
          {showEncodingOption && (
            <Grid2
              size={{
                xs: 12,
                md: 6,
              }}
            >
              <EncodingSelector
                value={encoding}
                onChange={setEncoding}
                variant="outlined"
                fullWidth
                showIcon={!isMobile}
              />
            </Grid2>
          )}
          <Grid2
            size={{
              xs: 12,
            }}
          >
            <PathSelectorForm onChange={setPath} path={path} variant={"extractTo"} label={t("modals.decompressTo")} />
            <SmallFormControlLabel
              sx={{ mt: 1 }}
              control={
                <Checkbox size="small" checked={intoOwnFolder} onChange={(e) => setOwnFolder(e.target.checked)} />
              }
              label={t("application:modals.extractIntoFolder", { name: folderName })}
            />
          </Grid2>
          {showPasswordOption && (
            <Grid2
              size={{
                xs: 12,
              }}
            >
              <TextField
                slotProps={{
                  input: {
                    startAdornment: !isMobile && (
                      <InputAdornment position="start">
                        <Password />
                      </InputAdornment>
                    ),
                  },
                }}
                fullWidth
                type="password"
                autoComplete="new-password"
                placeholder={t("application:modals.passwordDescription")}
                label={t("modals.password")}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
              />
            </Grid2>
          )}
        </Grid2>
      </DialogContent>
    </DraggableDialog>
  );
};
export default ExtractArchive;
