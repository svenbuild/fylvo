import {
  Alert,
  AlertTitle,
  Box,
  Button,
  ListItemIcon,
  ListItemText,
  MenuList,
  Paper,
  Stack,
  Tooltip,
  Typography,
} from "@mui/material";
import { hoverSurface, selectedSurface } from "../../../fylvoTheme.ts";
import React, { memo, useContext, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { NavigatorCapability } from "../../../api/explorer.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { navigateToPath, uploadClicked } from "../../../redux/thunks/filemanager.ts";
import SessionManager from "../../../session";
import Boolset from "../../../util/boolset.ts";
import { isUploadOnly } from "../../../util/permission.ts";
import { defaultPath } from "../../../hooks/useNavigation.tsx";
import { SelectType } from "../../Uploader/core";
import Upload from "../../Icons/Upload.tsx";
import { FileManagerIndex } from "../FileManager.tsx";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import Nothing from "../../Common/Nothing.tsx";
import ArrowSync from "../../Icons/ArrowSync.tsx";
import FolderLink from "../../Icons/FolderLink.tsx";
import MoreHorizontal from "../../Icons/MoreHorizontal.tsx";
import PinOutlined from "../../Icons/PinOutlined.tsx";
import { SquareMenuItem } from "../ContextMenu/ContextMenu.tsx";
import { FmIndexContext } from "../FmIndexContext.tsx";
import { ActionButton, ActionButtonGroup } from "../TopBar/TopActions.tsx";
import { ConnectedOmitted } from "../Connected/ConnectedMark.tsx";

interface EmptyFileListProps {
  [key: string]: any;
}

export const SearchLimitReached = () => {
  const { t } = useTranslation("application");
  // Fylvo: a connected storage tells this with its own note (ConnectedIncomplete).
  const fmIndex = useContext(FmIndexContext);
  const connected = useAppSelector((state) => !!state.fileManager[fmIndex].list?.connected);
  if (connected) {
    return null;
  }
  return (
    <Alert severity="warning">
      <AlertTitle> {t("fileManager.recursiveLimitReached")}</AlertTitle>
      {t("fileManager.recursiveLimitReachedDes")}
    </Alert>
  );
};

export const SharedWithMeEmpty = () => {
  const { t } = useTranslation("application");

  return (
    <Stack spacing={1.5} sx={{ width: 300, maxWidth: "100%" }}>
      <Box
        sx={{
          overflow: "hidden",
          bgcolor: hoverSurface,
          border: 1,
          borderColor: "divider",
          borderRadius: (t) => `${t.shape.borderRadius}px`,
          p: 1,
        }}
      >
        <Box
          sx={{
            display: "flex",
            pointerEvents: "none",

            flexDirection: "column",
            justifyContent: "flex-end",
          }}
        >
          <Box sx={{ display: "flex", gap: 1 }}>
            <Box
              sx={{
                flexGrow: 1,
                border: (t) => `1px solid ${t.palette.divider}`,
                backgroundColor: (t) => t.palette.background.paper,
                height: 30,
                borderRadius: (t) => `${t.shape.borderRadius}px`,
              }}
            />
            <ActionButtonGroup
              variant="outlined"
              sx={{
                backgroundColor: (t) => t.palette.background.paper,
                height: 30,
              }}
            >
              <Tooltip enterDelay={200} title={t("application:fileManager.refresh")}>
                <ActionButton>
                  <ArrowSync fontSize={"small"} />
                </ActionButton>
              </Tooltip>
              <ActionButton
                sx={{
                  border: (t) => `1px solid ${t.palette.primary.main}`,
                }}
              >
                <MoreHorizontal fontSize={"small"} />
              </ActionButton>
            </ActionButtonGroup>
          </Box>
          <Box sx={{ display: "flex", justifyContent: "flex-end" }}>
            <Paper variant="outlined" sx={{ borderRadius: "8px", mt: "4px" }}>
              <MenuList dense sx={{ padding: "4px 0", minWidth: "200px" }}>
                <SquareMenuItem>
                  <ListItemIcon>
                    <PinOutlined fontSize="small" />
                  </ListItemIcon>
                  <ListItemText slotProps={{ primary: { variant: "body2" } }}>
                    {t("application:fileManager.pin")}
                  </ListItemText>
                </SquareMenuItem>
                <SquareMenuItem selected sx={{ "&.Mui-selected": { bgcolor: selectedSurface } }}>
                  <ListItemIcon>
                    <FolderLink fontSize="small" />
                  </ListItemIcon>
                  <ListItemText slotProps={{ primary: { variant: "body2" } }}>
                    {t("application:fileManager.saveShortcut")}
                  </ListItemText>
                </SquareMenuItem>
              </MenuList>
            </Paper>
          </Box>
        </Box>
      </Box>
      <Stack spacing={1} sx={{ maxWidth: "400px" }}>
        <Typography variant="h6" fontWeight={600}>
          {t("application:fileManager.shareWithMeEmpty")}
        </Typography>
        <Typography variant="body2" color="text.secondary">
          {t("application:fileManager.shareWithMeEmptyDes")}
        </Typography>
      </Stack>
    </Stack>
  );
};

// Fylvo: the same search one level wider: everything in the same place, then the own files.
const widerSearch = (path?: string): string | undefined => {
  try {
    const uri = new CrUri(path ?? "");
    if (!uri.is_search()) {
      return undefined;
    }
    if (!uri.is_root()) {
      return uri.base(false);
    }
    const params = uri.searchParams();
    // In the trash a name is kept in another field; that search does not carry over.
    return params && uri.fs() != Filesystem.my && uri.fs() != Filesystem.trash && SessionManager.currentLoginOrNull()
      ? new CrUri(defaultPath).setSearchParam(params).toString()
      : undefined;
  } catch (e) {
    return undefined;
  }
};

const EmptyFileList = memo(
  React.forwardRef(({ ...rest }: EmptyFileListProps, ref) => {
    const { t } = useTranslation("application");
    const fmIndex = useContext(FmIndexContext);
    const currentFs = useAppSelector((state) => state.fileManager[fmIndex]?.current_fs);
    const search_params = useAppSelector((state) => state.fileManager[fmIndex]?.search_params);
    const recursion_limit_reached = useAppSelector((state) => state.fileManager[fmIndex].list?.recursion_limit_reached);
    const capability = useAppSelector((state) => state.fileManager[fmIndex].list?.props.capability);

    const parent = useAppSelector((state) => state.fileManager[fmIndex].list?.parent);
    const path = useAppSelector((state) => state.fileManager[fmIndex].path);
    const wider = useMemo(() => widerSearch(path), [path]);
    const dispatch = useAppDispatch();
    // Fylvo: the list of an "upload only" link is always empty for visitors, explain why.
    const uploadOnly = fmIndex == FileManagerIndex.main && !search_params && isUploadOnly(parent);

    const canCreate = useMemo(() => {
      const bs = new Boolset(capability);
      return bs.enabled(NavigatorCapability.create_file);
    }, [capability]);

    return (
      <Box
        ref={ref}
        {...rest}
        sx={{
          p: 2,
          height: "100%",
          display: "flex",
          justifyContent: "center",
          alignItems: "center",
          flexDirection: "column",
          ...rest.sx,
        }}
      >
        {currentFs == Filesystem.shared_with_me && (
          <>
            <SharedWithMeEmpty />
            {recursion_limit_reached && <SearchLimitReached />}
          </>
        )}
        {uploadOnly && (
          <Stack spacing={1.5} sx={{ alignItems: "center", maxWidth: 400 }}>
            <Nothing size={0.36} top={0} primary={t("share.dropBoxTitle")} secondary={t("share.dropBoxDes")} />
            <Button
              variant="contained"
              size="small"
              startIcon={<Upload />}
              onClick={() => dispatch(uploadClicked(fmIndex, SelectType.File))}
            >
              {t("fileManager.uploadFiles")}
            </Button>
          </Stack>
        )}
        {currentFs != Filesystem.shared_with_me && !uploadOnly && (
          <>
            <Box
              sx={{
                "& .MuiTypography-root": { color: "text.secondary" },
                "& .MuiTypography-h5": { fontSize: 15, fontWeight: 600 },
                "& .MuiSvgIcon-root": { color: "text.secondary", mb: "4px", fontSize: 18 },
              }}
            >
              <Nothing
                size={0.36}
                top={0}
                primary={search_params || !canCreate ? t("fileManager.nothingFound") : t("fileManager.dropFileHere")}
                secondary={search_params || !canCreate ? undefined : t("fileManager.orClickUploadButton")}
              />
            </Box>
            {wider && (
              <Button
                variant="outlined"
                size="small"
                sx={{ mt: 1 }}
                onClick={() => dispatch(navigateToPath(fmIndex, wider))}
              >
                {t("fileManager.searchEverywhere")}
              </Button>
            )}
            <ConnectedOmitted />
            {recursion_limit_reached && <SearchLimitReached />}
          </>
        )}
      </Box>
    );
  }),
);

export default EmptyFileList;
